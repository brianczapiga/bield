package api

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/manasseh-fikadu/bield/internal/agents"
	"github.com/manasseh-fikadu/bield/internal/inference"
)

// Bield's /v1 is an OpenAI-compatible address for the models on the
// tailnet's machines, for anyone who can view Bield, people and API tokens
// alike. A client picks a model by the name its runner gives it, or pins a
// machine with model@machine.

// A modelRoute is one place a model runs: the runner on Port of the device
// whose history is kept under Key, and the runner's own ID of the model.
type modelRoute struct {
	Device, Key, Machine string
	Port                 int
	Kind, Model, Type    string
	Loaded               bool
	Served               InferenceServed
	seenAt               time.Time
	// reason says why Bield can't serve it, for a place Served is no.
	reason string
}

// A modelTable is every model that Bield can send requests to, by name, with
// the places it runs in order of machine name and port, and the places of
// those it can't serve. It's built from the inference store and the tailnet
// as they were at changes and feed.
type modelTable struct {
	changes  uint64
	feed     *published
	byName   map[string][]modelRoute
	unserved map[string][]modelRoute
}

// models keeps the table of models, which it builds again when the store or
// the tailnet changed, and the requests in flight to each runner.
type models struct {
	mu     sync.Mutex // held while the table is built
	table  atomic.Pointer[modelTable]
	flight sync.Map // runnerKey → *atomic.Int64
	// total counts the requests in flight to every runner.
	total atomic.Int64
}

type runnerKey struct {
	key  string
	port int
}

// proxies name the proxies and chat apps that can forward to paid cloud APIs.
// The agent leaves them out, but the hub doesn't check, so the gateway never
// sends a request to a runner whose process, unit or container has one of
// these names, or whose kind the agent reported as one Bield doesn't know.
var proxies = []string{"litellm", "open-webui", "openwebui", "anythingllm", "anything-llm"}

func isProxy(run InferenceRunner) bool {
	if run.unknownKind {
		return true
	}
	for _, name := range []string{run.Process, run.Unit, run.Container} {
		name = strings.ToLower(name)
		if slices.ContainsFunc(proxies, func(p string) bool { return strings.Contains(name, p) }) {
			return true
		}
	}
	return false
}

// modelTable returns the table of models, building it again first if the
// store or the tailnet changed since. Readers share one table, and only the
// one that builds it waits for the store.
func (h *handler) modelTable(r *http.Request) *modelTable {
	changes, feed := h.opts.Inference.Changes(), h.opts.Feed.current()
	fresh := func(t *modelTable) bool { return t != nil && t.changes == changes && t.feed == feed && feed != nil }
	if t := h.models.table.Load(); fresh(t) {
		return t
	}
	h.models.mu.Lock()
	defer h.models.mu.Unlock()
	if t := h.models.table.Load(); fresh(t) {
		return t
	}
	// The snapshot the list is built from, which is newer than the one above
	// if the tailnet changed since it was published. Keyed by the older one,
	// the table would be built again by the next request.
	feed = h.opts.Feed.fresh(r.Context())
	t := &modelTable{changes: changes, feed: feed, byName: map[string][]modelRoute{}, unserved: map[string][]modelRoute{}}
	for _, run := range h.inferenceList(r, "").Runners {
		if run.Status != inference.Up || run.Stale || isProxy(run) {
			continue
		}
		into := t.byName
		if run.Served == InferenceServedNo {
			into = t.unserved
		}
		for _, m := range run.Models {
			into[m.ID] = append(into[m.ID], modelRoute{
				Device: run.Device, Key: h.historyKey(run.Device), Machine: run.DeviceName, Port: run.Port,
				Kind: run.Kind, Model: m.ID, Type: cmp.Or(m.Type, inference.TypeUnknown), Loaded: m.State == "loaded",
				Served: run.Served, seenAt: run.LastSeenAt, reason: run.ServedReason,
			})
		}
	}
	for _, byName := range []map[string][]modelRoute{t.byName, t.unserved} {
		for _, places := range byName {
			slices.SortStableFunc(places, func(a, b modelRoute) int {
				return cmp.Or(cmp.Compare(strings.ToLower(a.Machine), strings.ToLower(b.Machine)), cmp.Compare(a.Machine, b.Machine), cmp.Compare(a.Port, b.Port))
			})
		}
	}
	h.models.table.Store(t)
	return t
}

// historyKey returns the key the device with id keeps its history under.
func (h *handler) historyKey(id string) string {
	_, key, _ := h.deviceByID(id)
	return key
}

// places returns where the model called name runs at now, leaving out
// machines whose agents went quiet: anywhere for a plain name, and only on
// the machine for model@machine, whatever the machine name's case.
func (t *modelTable) places(name string, now time.Time) []modelRoute {
	return placesIn(t.byName, name, now)
}

// unservedPlaces returns where the model called name runs at now, as places
// does, on runners Bield can't serve.
func (t *modelTable) unservedPlaces(name string, now time.Time) []modelRoute {
	return placesIn(t.unserved, name, now)
}

func placesIn(byName map[string][]modelRoute, name string, now time.Time) []modelRoute {
	model, machine, pinned := name, "", false
	if _, ok := byName[name]; !ok {
		if i := strings.LastIndexByte(name, '@'); i > 0 {
			model, machine, pinned = name[:i], name[i+1:], true
		}
	}
	var out []modelRoute
	for _, p := range byName[model] {
		if (!pinned || strings.EqualFold(p.Machine, machine)) && now.Sub(p.seenAt) <= agents.StaleAfter {
			out = append(out, p)
		}
	}
	return out
}

// inFlight returns how many requests Bield is sending to a runner now.
func (m *models) inFlight(p modelRoute) int64 { return m.counter(p).Load() }

// begin counts a request to a runner as in flight until done is called.
func (m *models) begin(p modelRoute) (done func()) {
	n := m.counter(p)
	n.Add(1)
	m.total.Add(1)
	return func() {
		n.Add(-1)
		m.total.Add(-1)
	}
}

// counter is the count of a runner's requests in flight.
func (m *models) counter(p modelRoute) *atomic.Int64 {
	v, _ := m.flight.LoadOrStore(runnerKey{p.Key, p.Port}, new(atomic.Int64))
	n, _ := v.(*atomic.Int64)
	return n
}

// pick returns the place to send a request for a model to: one where it's
// loaded, then the runner with the fewest requests in flight, then the first
// by machine name.
func (m *models) pick(places []modelRoute) modelRoute {
	best, bestN := 0, m.inFlight(places[0])
	for i, p := range places[1:] {
		n := m.inFlight(p)
		if p.Loaded && !places[best].Loaded || p.Loaded == places[best].Loaded && n < bestN {
			best, bestN = i+1, n
		}
	}
	return places[best]
}

// route returns where to send a request for the model called name, or false
// if no machine Bield can see runs it. The forwarder calls it.
func (h *handler) route(r *http.Request, name string) (modelRoute, bool) {
	places := h.modelTable(r).places(name, time.Now())
	if len(places) == 0 {
		return modelRoute{}, false
	}
	return h.models.pick(places), true
}

// openAIModel is a model in GET /v1/models, in the shape OpenAI's API has,
// with where Bield sees it.
type openAIModel struct {
	ID      string      `json:"id"`
	Object  string      `json:"object"`
	Created int64       `json:"created"`
	OwnedBy string      `json:"owned_by"`
	Bield   modelPlaces `json:"bield"`
}

type modelPlaces struct {
	Machines []string `json:"machines"`
	Runner   string   `json:"runner"`
	State    string   `json:"state"`
	Type     string   `json:"type"`
}

func (h *handler) openAIModel(id string, places []modelRoute) openAIModel {
	best := h.models.pick(places)
	m := openAIModel{ID: id, Object: "model", OwnedBy: "bield", Bield: modelPlaces{Runner: best.Kind, State: "available", Type: best.Type}}
	for _, p := range places {
		if !slices.Contains(m.Bield.Machines, p.Machine) {
			m.Bield.Machines = append(m.Bield.Machines, p.Machine)
		}
	}
	if best.Loaded {
		m.Bield.State = "loaded"
	}
	return m
}

// listModels answers GET /v1/models with one entry for each model name that
// some machine Bield can see serves.
func (h *handler) listModels(w http.ResponseWriter, r *http.Request) {
	t, now := h.modelTable(r), time.Now()
	out := struct {
		Object string        `json:"object"`
		Data   []openAIModel `json:"data"`
	}{Object: "list", Data: []openAIModel{}}
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for name := range t.byName {
			if !yield(name) {
				return
			}
		}
	}) {
		if places := t.places(name, now); len(places) > 0 {
			out.Data = append(out.Data, h.openAIModel(name, places))
		}
	}
	h.writeJSON(w, r, http.StatusOK, out)
}

// getModel answers GET /v1/models/{model}, where the model can be pinned to a
// machine with model@machine.
func (h *handler) getModel(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("model")
	places := h.modelTable(r).places(name, time.Now())
	if len(places) == 0 {
		openAIError(w, http.StatusNotFound, "model_not_found", modelNotFound(name))
		return
	}
	h.writeJSON(w, r, http.StatusOK, h.openAIModel(name, places))
}

func modelNotFound(name string) string {
	return fmt.Sprintf("model %q isn't running on any machine Bield can see", name)
}

// openAIError answers with an error in the shape OpenAI's API has, which its
// clients show: {"error":{"message","type","code"}}. code is "" for one from
// the status.
func openAIError(w http.ResponseWriter, status int, code, msg string) {
	typ := "invalid_request_error"
	if status >= 500 {
		typ = "server_error"
	}
	if code == "" {
		code = strings.ToLower(strings.ReplaceAll(http.StatusText(status), " ", "_"))
	}
	body, err := json.Marshal(map[string]map[string]string{"error": {"message": msg, "type": typ, "code": code}})
	if err != nil {
		http.Error(w, msg, status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(append(body, '\n'))
}

// isOpenAIPath reports whether r is for Bield's /v1.
func isOpenAIPath(r *http.Request) bool { return strings.HasPrefix(r.URL.Path, "/v1/") }
