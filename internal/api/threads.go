package api

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"github.com/manasseh-fikadu/bield/internal/agents"
	"github.com/manasseh-fikadu/bield/internal/store"
	"github.com/manasseh-fikadu/bield/internal/threads"
)

// maxThreadsReport is the largest full report of threads Bield reads: 100
// threads of a few hundred bytes each, with room to spare.
const maxThreadsReport = 256 << 10

const notWatched = "an admin hasn't turned on watching AI tools for this device, so Bield ignores the report"

// threadsAnswer is what a heartbeat's reply tells an agent that sent a
// "threads" field (see threads.Beat): whether to post a full report to POST
// /api/agent/threads, because Bield has none or its hash differs.
type threadsAnswer struct {
	Report bool `json:"report"`
}

// takeThreads takes the "threads" field of a heartbeat from a device whose
// coding tools are watched, and returns what to answer about it: nothing if
// the heartbeat had none, as from an agent older than threads.
func (h *handler) takeThreads(historyID string, raw json.RawMessage) *threadsAnswer {
	if len(raw) == 0 {
		return nil
	}
	report, changed := h.opts.Threads.Beat(historyID, raw, time.Now())
	if changed {
		h.opts.Feed.Poke()
	}
	return &threadsAnswer{Report: report}
}

// agentThreads answers POST /api/agent/threads, the full report of a device's
// live threads (see threads.Report), which an agent sends when a heartbeat's
// reply asks for it. It's for the machine Bield runs on too, which its
// heartbeats are refused for.
func (h *handler) agentThreads(w http.ResponseWriter, r *http.Request) {
	_, historyID, ok := h.deviceByID(callerOf(r).node)
	if !ok {
		h.writeJSON(w, r, http.StatusNotFound, ErrorBody{Error: notOnTailnet + "; it tries again later"})
		return
	}
	if !h.codingEnabled(r, historyID) {
		h.writeJSON(w, r, http.StatusConflict, ErrorBody{Error: notWatched})
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxThreadsReport))
	if err != nil {
		h.writeJSON(w, r, http.StatusBadRequest, ErrorBody{Error: "can't read the report: " + err.Error()})
		return
	}
	// As with a heartbeat, a revoke that lands while the report is read must
	// not leave threads from an agent that has no enrollment.
	h.agentsMu.RLock()
	defer h.agentsMu.RUnlock()
	if !h.stillEnrolled(w, r) {
		return
	}
	// Watching may have been turned off while the report was read.
	if !h.codingEnabled(r, historyID) {
		h.writeJSON(w, r, http.StatusConflict, ErrorBody{Error: notWatched})
		return
	}
	changed, err := h.opts.Threads.Report(historyID, body, time.Now())
	if err != nil {
		h.writeJSON(w, r, http.StatusBadRequest, ErrorBody{Error: err.Error()})
		return
	}
	if changed {
		h.opts.Feed.Poke()
	}
	h.log.Debug("took a report of threads", "device", historyID)
	w.WriteHeader(http.StatusNoContent)
}

// stillEnrolled checks the agent's secret again, which h.agentsMu must be
// held for, and answers 401 if an admin revoked it.
func (h *handler) stillEnrolled(w http.ResponseWriter, r *http.Request) bool {
	switch _, err := h.opts.Store.EnrolledNode(r.Context(), bearer(r)); {
	case errors.Is(err, store.ErrUnknownSecret):
		w.Header().Set("WWW-Authenticate", "Bearer")
		h.writeJSON(w, r, http.StatusUnauthorized, ErrorBody{Error: unknownSecret})
		return false
	case err != nil:
		h.fail(w, r, "look up an agent's secret", err)
		return false
	}
	return true
}

// hubBeat answers the heartbeat of an agent on the machine Bield runs on,
// which is there to read the coding tools or find model runners: Bield
// measures the machine itself, so only the heartbeat's threads and runners
// count.
func (h *handler) hubBeat(w http.ResponseWriter, r *http.Request) {
	var reply heartbeatReply
	if h.codingEnabled(r, store.HubID) {
		reply.Coding = &codingFlag{Enabled: true}
	}
	var hb agents.Heartbeat
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, maxHeartbeat)).Decode(&hb) == nil {
		h.agentsMu.RLock()
		defer h.agentsMu.RUnlock()
		if !h.stillEnrolled(w, r) {
			return
		}
		h.opts.Agents.RecordHub(hb, time.Now())
		if len(hb.Threads) > 0 && h.codingEnabled(r, store.HubID) {
			reply.Threads = h.takeThreads(store.HubID, hb.Threads)
		}
	}
	reply.Inference = h.takeInference(r, store.HubID, hb.Inference)
	h.writeJSON(w, r, http.StatusOK, reply)
}

// The first agent versions that report threads on each platform.
const (
	threadsSince        = "v1.6.0"
	windowsThreadsSince = "v1.7.0"
)

// listThreads answers GET /api/threads with the threads of every machine. A
// viewer's titles are the tool and the start of the ID, and q only searches
// those, so it can't find out a title or project it isn't shown.
func (h *handler) listThreads(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	state, tool, device := q.Get("state"), q.Get("tool"), q.Get("device")
	search := strings.ToLower(q.Get("q"))
	if state != "" && state != threads.Working && state != threads.Waiting && state != threads.Idle {
		h.writeJSON(w, r, http.StatusBadRequest, ErrorBody{Error: "the state must be working, waiting or idle"})
		return
	}
	admin := callerOf(r).level >= admins
	out := ThreadList{Devices: []ThreadDevice{}, Threads: []Thread{}}
	p := h.opts.Feed.fresh(r.Context())
	if p == nil {
		h.writeJSON(w, r, http.StatusOK, out)
		return
	}
	watched, err := h.opts.Store.CodingDevices(r.Context())
	if err != nil {
		h.fail(w, r, "read the devices that coding tools are watched on", err)
		return
	}
	now := time.Now()
	seen := map[string]bool{}
	for _, d := range p.snap.Devices {
		_, key, ok := h.deviceByID(d.ID)
		if !ok || seen[key] {
			continue
		}
		v, reports := h.opts.Threads.Device(key, now)
		if d.Agent == nil && (!d.Self || !watched[key] && !reports) {
			continue
		}
		seen[key] = true
		td := ThreadDevice{ID: d.ID, Name: d.Name, OS: d.OS, Reporting: reports && !v.Stale, Stale: reports && v.Stale, LeftOut: v.LeftOut}
		if reports {
			td.LastReport = timePtr(v.SeenAt)
		}
		switch {
		case reports:
		case d.OS == "windows" && (d.Agent == nil || semver.Compare("v"+d.Agent.Version, windowsThreadsSince) < 0):
			td.Reason = NoThreadsWindows
		case !watched[key]:
			td.Reason = NoThreadsWatchOff
		case d.Agent != nil && d.Agent.Version != "" && semver.Compare("v"+d.Agent.Version, threadsSince) < 0:
			td.Reason = NoThreadsAgentTooOld
		}
		if td.Reporting {
			out.Counts.Machines++
		}
		out.Devices = append(out.Devices, td)
		for _, t := range v.Threads {
			if !v.Stale {
				switch t.State {
				case threads.Working:
					out.Counts.Working++
				case threads.Waiting:
					out.Counts.Waiting++
				case threads.Idle:
					out.Counts.Idle++
				}
			}
			title := threadTitle(t, admin)
			found := search == "" || strings.Contains(strings.ToLower(title), search) ||
				admin && strings.Contains(strings.ToLower(t.Project), search)
			if !found || state != "" && t.State != state || tool != "" && t.Tool != tool || device != "" && d.ID != device {
				continue
			}
			out.Threads = append(out.Threads, Thread{
				DeviceID: d.ID, ID: t.ID, Tool: t.Tool, State: t.State,
				StartedAt: timePtr(t.StartedAt), LastActivityAt: t.LastActivityAt, Stale: v.Stale,
				Title: title, Project: t.Project, Tmux: t.Tmux, PID: t.PID,
				Force: admin && h.terms.sent(termKey(key, t), now),
			})
		}
	}
	slices.SortFunc(out.Threads, func(a, b Thread) int {
		return cmp.Or(b.LastActivityAt.Compare(a.LastActivityAt), cmp.Compare(a.DeviceID, b.DeviceID),
			cmp.Compare(a.Tool, b.Tool), cmp.Compare(a.ID, b.ID))
	})
	h.writeJSON(w, r, http.StatusOK, out)
}

// threadTitle is the title of a thread that a caller sees: what the tool
// calls it, or else its project and the start of its ID, for an admin, and
// the tool and the start of its ID for a viewer, who doesn't see titles or
// projects.
func threadTitle(t threads.Thread, admin bool) string {
	id := t.ID[:min(8, len(t.ID))]
	switch {
	case !admin:
		return t.Tool + " · " + id
	case t.Title != "":
		return t.Title
	case t.Project != "":
		return t.Project + " · " + id
	}
	return t.Tool + " · " + id
}
