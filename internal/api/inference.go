package api

import (
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/manasseh-fikadu/bield/internal/inference"
	"github.com/manasseh-fikadu/bield/internal/ssh"
	"github.com/manasseh-fikadu/bield/internal/store"
)

const notFinding = "an admin hasn't turned on finding local model runners, so Bield ignores the report"

// inferenceAnswer is what Bield tells an agent about model runners, in the
// answer to every heartbeat and inference report: whether to look for them,
// and whether to post a full report to POST /api/agent/inference, because
// Bield has none or the hash in the heartbeat (see inference.Beat) differs.
type inferenceAnswer struct {
	Enabled bool `json:"enabled"`
	Report  bool `json:"report,omitempty"`
}

// inferenceReply is the answer to POST /api/agent/inference. Error is there
// when Bield refused the report.
type inferenceReply struct {
	Error     string          `json:"error,omitempty"`
	Inference inferenceAnswer `json:"inference"`
}

// findRunners reports whether an admin turned on finding model runners. While
// it's off, Bield keeps none, so the first heartbeat or report after it's
// turned off drops them all.
func (h *handler) findRunners(r *http.Request) bool {
	if h.opts.Settings.Get(r.Context()).Inference.Find {
		return true
	}
	h.opts.Inference.Clear()
	return false
}

// takeInference takes the "inference" field of a heartbeat, which h.agentsMu
// is held for, and returns what to answer about it.
func (h *handler) takeInference(r *http.Request, historyID string, raw json.RawMessage) inferenceAnswer {
	if !h.findRunners(r) {
		return inferenceAnswer{}
	}
	return inferenceAnswer{Enabled: true, Report: h.opts.Inference.Beat(historyID, raw, time.Now())}
}

// agentInference answers POST /api/agent/inference, the full report of a
// device's model runners (see inference.Report), which an agent sends when a
// heartbeat's answer asks for it. The answer says whether finding runners
// is on, as a heartbeat's does.
func (h *handler) agentInference(w http.ResponseWriter, r *http.Request) {
	_, historyID, ok := h.deviceByID(callerOf(r).node)
	if !ok {
		h.writeJSON(w, r, http.StatusNotFound, ErrorBody{Error: notOnTailnet + "; it tries again later"})
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, inference.MaxReport))
	if err != nil {
		h.writeJSON(w, r, http.StatusBadRequest, inferenceReply{Error: "can't read the report: " + err.Error(), Inference: inferenceAnswer{Enabled: h.findRunners(r)}})
		return
	}
	// As with a heartbeat, a revoke that lands while the report is read must
	// not leave runners from an agent that has no enrollment.
	h.agentsMu.RLock()
	defer h.agentsMu.RUnlock()
	if !h.stillEnrolled(w, r) {
		return
	}
	if !h.findRunners(r) {
		h.writeJSON(w, r, http.StatusConflict, inferenceReply{Error: notFinding})
		return
	}
	if err := h.opts.Inference.Report(historyID, body, time.Now()); err != nil {
		h.writeJSON(w, r, http.StatusBadRequest, inferenceReply{Error: err.Error(), Inference: inferenceAnswer{Enabled: true}})
		return
	}
	// A report comes only when the runners changed, so the page reads them
	// again at once.
	h.opts.Feed.Poke()
	h.log.Debug("took a report of model runners", "device", historyID)
	h.writeJSON(w, r, http.StatusOK, inferenceReply{Inference: inferenceAnswer{Enabled: true}})
}

// eventTexts say what happened to a runner last.
var eventTexts = map[string]string{
	inference.EventFound: "found", inference.EventNeedsKey: "needs its own key", inference.EventWentAway: "went away",
}

// listInference answers GET /api/inference with the runners of every machine.
// writeJSON leaves their ports, processes, units and containers out for
// viewers.
func (h *handler) listInference(w http.ResponseWriter, r *http.Request) {
	h.writeJSON(w, r, http.StatusOK, h.inferenceList(r, r.URL.Query().Get("device")))
}

// inferenceList returns the runners of every machine, or of the device with
// the ID device if it isn't "".
func (h *handler) inferenceList(r *http.Request, device string) InferenceList {
	out := InferenceList{Find: h.findRunners(r), BaseURL: h.appURL(r) + "/v1", LeftOut: []InferenceLeftOut{}, Runners: []InferenceRunner{}}
	p := h.opts.Feed.fresh(r.Context())
	if !out.Find || p == nil {
		return out
	}
	access, now := h.opts.SSH.Access(), time.Now()
	// The snapshot's order picks which device names a machine with two, such
	// as the hub's; the list is by name.
	type machine struct {
		d   Device
		key string
	}
	var machines []machine
	seen := map[string]bool{}
	for _, d := range p.snap.Devices {
		_, key, ok := h.deviceByID(d.ID)
		if !ok || seen[key] || device != "" && d.ID != device {
			continue
		}
		seen[key] = true
		machines = append(machines, machine{d, key})
	}
	slices.SortStableFunc(machines, func(a, b machine) int {
		return cmp.Or(cmp.Compare(strings.ToLower(a.d.Name), strings.ToLower(b.d.Name)), cmp.Compare(a.d.DNSName, b.d.DNSName))
	})
	for _, m := range machines {
		d, key := m.d, m.key
		v, ok := h.opts.Inference.Device(key, now)
		if !ok {
			continue
		}
		if v.LeftOut > 0 {
			out.LeftOut = append(out.LeftOut, InferenceLeftOut{Device: d.ID, Count: v.LeftOut})
		}
		runners := make([]InferenceRunner, 0, len(v.Runners)+len(v.Gone))
		for _, run := range v.Runners {
			ir := InferenceRunner{
				Kind: run.Kind, Version: run.Version, Status: run.Status, Error: run.Error, Models: []InferenceModel{},
				Port: run.Port, Bind: run.Bind, PID: run.PID, Process: run.Process, Unit: run.Unit, UnitUser: run.UnitUser, Container: run.Container,
				LastEvent: InferenceEvent{Text: eventTexts[run.Last.What], At: run.Last.At}, unknownKind: run.UnknownKind,
			}
			ir.Served, ir.ServedReason = served(run, key, access)
			for _, m := range run.Models {
				im := InferenceModel{ID: m.ID, State: m.State, Type: m.Type, Ctx: m.Ctx, Size: m.Size, Quant: m.Quant}
				im.Requests1h, im.Errors1h = h.opts.Inference.Requests(key, run.Port, m.ID, now)
				ir.Models = append(ir.Models, im)
			}
			runners = append(runners, ir)
		}
		for _, g := range v.Gone {
			runners = append(runners, InferenceRunner{
				Kind: g.Kind, Status: InferenceGone, Served: InferenceServedNo, ServedReason: notRunning,
				Models: []InferenceModel{}, Port: g.Port, LastEvent: InferenceEvent{Text: eventTexts[g.Last.What], At: g.Last.At},
			})
		}
		slices.SortFunc(runners, func(a, b InferenceRunner) int {
			return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Port, b.Port))
		})
		for i := range runners {
			ir := &runners[i]
			ir.Device, ir.DeviceName, ir.Stale, ir.LastSeenAt = d.ID, d.Name, v.Stale, v.SeenAt
			ir.Name = inference.Labels[ir.Kind]
			if n := 1 + slices.IndexFunc(runners, func(o InferenceRunner) bool { return o.Kind == ir.Kind }); i+1 > n {
				ir.Name += " " + strconv.Itoa(i+2-n)
			}
		}
		out.Runners = append(out.Runners, runners...)
	}
	return out
}

// notRunning is why Bield doesn't serve a runner that stopped or went away.
const notRunning = "it isn't running"

// served says how Bield reaches a runner of the device whose history is kept
// under key, by the plan's rule: on the machine it runs on, directly; else
// over SSH to 127.0.0.1, or at the machine's tailnet address if it has no
// working SSH login and the runner listens on all addresses. access is how
// Bield logs in to each machine.
func served(run inference.Runner, key string, access map[string]ssh.Access) (InferenceServed, string) {
	a, hasSSH := access[key]
	switch {
	case run.Status == inference.NeedsKey:
		return InferenceServedNo, "it needs its own key"
	case run.Status == inference.Stopped:
		return InferenceServedNo, notRunning
	case run.Status != inference.Up:
		return InferenceServedNo, "it answers with an error"
	case key == store.HubID:
		return InferenceServedLocal, ""
	case hasSSH && a.State != ssh.StateFailing && a.State != ssh.StateHostKeyChanged:
		return InferenceServedSSH, ""
	case run.Bind == "all":
		return InferenceServedTailnet, ""
	case hasSSH:
		return InferenceServedNo, "Bield's SSH login to this machine is failing"
	}
	return InferenceServedNo, "set up SSH for this machine"
}
