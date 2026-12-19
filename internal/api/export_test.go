package api

import (
	"context"
	"fmt"
	"net/http"
	"time"
)

// Hooks for the api_test package.

// A Route is a pattern New registers and the level a caller needs to use it:
// "anyone", "viewers" or "admins".
type Route struct {
	Pattern string
	Level   string
	// People says a caller with an API token can't use it.
	People bool
	// OpenAI says it's one of /v1's, which viewers can POST to.
	OpenAI bool
}

// StubRoutes returns the handler New would, except that each route answers
// 204 No Content when it lets a request through, and the routes New
// registers.
func StubRoutes(opts Options) (http.Handler, []Route) {
	h := newHandler(opts)
	rt := newRouter(h)
	h.routes(rt)
	stub := newRouter(h)
	routes := make([]Route, len(rt.routes))
	for i, r := range rt.routes {
		stub.add(r, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		routes[i] = Route{Pattern: r.pattern, Level: r.need.String(), People: r.people, OpenAI: r.openAI}
	}
	return h.guard(stub.mux), routes
}

// A Gateway is the handler New returns, with a way to see where /v1 sends
// a request.
type Gateway struct {
	http.Handler
	h *handler
}

// NewGateway returns New's handler, as a Gateway.
func NewGateway(opts Options) Gateway {
	h := newHandler(opts)
	rt := newRouter(h)
	h.routes(rt)
	return Gateway{securityHeaders(h.guard(rt.mux)), h}
}

// Route says where the gateway sends a request for the model called name:
// "machine:port model", or "" for nowhere.
func (g Gateway) Route(r *http.Request, name string) string {
	p, ok := g.h.route(r, name)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%s:%d %s", p.Machine, p.Port, p.Model)
}

// SetIdle sets how long a runner may send nothing before the gateway gives
// up on a request. Call it before the gateway serves one.
func (g Gateway) SetIdle(d time.Duration) { g.h.forwardIdle = d }

// Busy counts n requests to runners as in flight on the hub, until done is
// called.
func (g Gateway) Busy(n int) (done func()) {
	g.h.models.total.Add(int64(n))
	return func() { g.h.models.total.Add(-int64(n)) }
}

// Begin counts a request to where Route sends name as in flight, until done
// is called.
func (g Gateway) Begin(r *http.Request, name string) (done func()) {
	p, _ := g.h.route(r, name)
	return g.h.models.begin(p)
}

// ServeValue returns a handler with New's checks that answers GET /value
// with v, for viewers and admins, as any route's handler would.
func ServeValue(opts Options, v any) http.Handler {
	h := newHandler(opts)
	rt := newRouter(h)
	rt.read("GET /value", viewers, func(w http.ResponseWriter, r *http.Request) {
		h.writeJSON(w, r, http.StatusOK, v)
	})
	return h.guard(rt.mux)
}

// DemoRefusals returns the patterns of the routes a demo turns off.
func DemoRefusals() []string {
	var out []string
	for _, r := range demoRefusals {
		out = append(out, r.patterns...)
	}
	return out
}

// Redact is redact, for any value.
func Redact(v any) any { return redact(v) }

// Latest returns the feed's latest snapshot, as admins see it, building the
// first one if there's none yet.
func (f *Feed) Latest() Snapshot { return f.latest(context.Background()).snap }

const (
	FeedGap           = feedGap
	FeedHeartbeat     = feedHeartbeat
	RoleCheckInterval = roleCheckInterval
)

// RunRemote is the script that runs the install or uninstall script over SSH.
const RunRemote = runRemote

// RelayedCondition is relayedCondition, and RelayedAfter how many relayed
// replies in a row open its alert.
var RelayedCondition = relayedCondition

const RelayedAfter = relayedAfter

// NewRelay suggests a peer relay from a snapshot's devices and the control
// server's URL, "" for Tailscale's.
var NewRelay = newRelay

// ContainerProtected is containerProtected.
func ContainerProtected(name, image string) bool { return containerProtected(name, image) }
