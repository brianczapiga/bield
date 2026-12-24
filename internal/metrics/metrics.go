// Package metrics serves a private Prometheus registry from Bield's latest observations.
package metrics

import (
	"context"
	"crypto/subtle"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/time/rate"

	"github.com/manasseh-fikadu/bield/internal/checks"
	"github.com/manasseh-fikadu/bield/internal/config"
	"github.com/manasseh-fikadu/bield/internal/tailnet"
	"github.com/manasseh-fikadu/bield/internal/tsmetrics"
)

type Sources struct {
	Clients  func() map[string]tsmetrics.Reading
	Snapshot func() tailnet.Snapshot
	Checks   func() []checks.Status
	WhoIs    func(context.Context, string) (*tailnet.Identity, error)
}

// New returns the handler of GET /metrics. With OIDC it looks the issuer up in
// the background until ctx is done, and scrapes get a 503 until that works, so
// an issuer that is down doesn't stop Bield from starting. The verifier caches
// keys across scrapes.
func New(ctx context.Context, m config.Metrics, s Sources) (http.Handler, error) {
	reg := prometheus.NewRegistry()
	if err := reg.Register(s); err != nil {
		return nil, err
	}
	var verifier atomic.Pointer[oidc.IDTokenVerifier]
	if m.Auth == "oidc" {
		go discover(oidc.ClientContext(ctx, &http.Client{Timeout: 10 * time.Second}), m, &verifier)
	}
	export := s.views(reg, m.Passthrough)
	// Bound work across all views, including rejected credentials and WhoIs calls.
	slots := make(chan struct{}, 4)
	requests := rate.NewLimiter(10, 20)
	scrape := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" {
			http.Error(w, "browser request refused", http.StatusForbidden)
			return
		}
		// Only the socket peer counts, even when the dashboard trusts a proxy.
		if len(m.AllowCIDRs) > 0 {
			peer, err := netip.ParseAddrPort(r.RemoteAddr)
			if err != nil || !slices.ContainsFunc(m.AllowCIDRs, func(p netip.Prefix) bool { return p.Contains(peer.Addr().Unmap()) }) {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
		}
		if m.Auth == "oidc" && verifier.Load() == nil {
			w.Header().Set("Retry-After", "5")
			http.Error(w, "metrics sign-in temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		if !requests.Allow() {
			w.Header().Set("Retry-After", "1")
			http.Error(w, "too many scrapes", http.StatusTooManyRequests)
			return
		}
		if len(r.Header.Get("Authorization")) > 8192 {
			http.Error(w, "credentials too large", http.StatusRequestHeaderFieldsTooLarge)
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			w.Header().Set("Retry-After", "1")
			http.Error(w, "too many concurrent scrapes", http.StatusServiceUnavailable)
			return
		}
		if !s.authorized(r, m, verifier.Load()) {
			if m.Auth == "tailscale" {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			w.Header().Set("WWW-Authenticate", `Bearer realm="metrics"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		export.ServeHTTP(w, r)
	})
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", scrape)
	mux.Handle("GET /metrics/{path...}", scrape)
	return mux, nil
}

// discover looks the issuer up until it answers, and publishes its verifier.
func discover(ctx context.Context, m config.Metrics, verifier *atomic.Pointer[oidc.IDTokenVerifier]) {
	for delay := time.Second; ctx.Err() == nil; delay = min(2*delay, time.Minute) {
		provider, err := oidc.NewProvider(ctx, m.Issuer)
		if err == nil {
			verifier.Store(provider.VerifierContext(ctx, &oidc.Config{ClientID: m.Audience}))
			return
		}
		slog.WarnContext(ctx, "metrics issuer discovery unavailable", "error", err, "retry", delay)
		select {
		case <-ctx.Done():
		case <-time.After(delay):
		}
	}
}

func (s Sources) authorized(r *http.Request, m config.Metrics, verifier *oidc.IDTokenVerifier) bool {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	switch m.Auth {
	case "none":
		return true
	case "tailscale":
		status := s.Snapshot().Status
		peer, err := s.WhoIs(ctx, r.RemoteAddr)
		if err != nil || peer == nil || peer.NodeID == "" || status == nil || status.Self.ID == "" || peer.NodeID == status.Self.ID {
			return false
		}
		if len(peer.Tags) > 0 {
			return slices.ContainsFunc(peer.Tags, func(tag string) bool { return slices.Contains(m.Tags, tag) })
		}
		return peer.LoginName != "" && slices.Contains(m.Logins, peer.LoginName)
	}
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" || len(r.Header.Values("Authorization")) != 1 {
		return false
	}
	switch m.Auth {
	case "static":
		return subtle.ConstantTimeCompare([]byte(m.Key), []byte(token)) == 1
	case "oidc":
		id, err := verifier.Verify(ctx, token)
		return err == nil && id.Subject != "" && slices.Contains(m.Subjects, id.Subject)
	default:
		return false
	}
}

func gauge(name, help string, labels ...string) *prometheus.Desc {
	return prometheus.NewDesc("bield_"+name, help, labels, nil)
}

var (
	clientOK = gauge("tailscale_scrape_success", "Whether fresh Tailscale client metrics are available.", "node_id", "node")
	clientAt = gauge("tailscale_last_success_timestamp_seconds", "Time of the last successful Tailscale scrape.", "node_id", "node")
	poll     = gauge("tailnet_poll_success", "Whether the latest tailnet status poll succeeded.")
	online   = gauge("node_online", "Whether the control plane reports the node online.", "node_id", "node")
	lastSeen = gauge("node_last_seen_timestamp_seconds", "Last connection time for an offline node, when known.", "node_id", "node")
	route    = gauge("route_primary", "Current primary subnet assignments visible to Bield.", "node_id", "node", "prefix")
	pingAt   = gauge("node_ping_timestamp_seconds", "Time of the last Tailscale ping attempt.", "node_id", "node")
	ping     = gauge("node_ping_success", "Whether the last Tailscale ping of an online node returned a reply.", "node_id", "node")
	success  = gauge("check_success", "Whether the latest completed check passed.", "check_id", "check", "kind")
	duration = gauge("check_duration_seconds", "Latency of the latest completed check in seconds.", "check_id", "check", "kind")
	at       = gauge("check_timestamp_seconds", "Start time of the latest completed check.", "check_id", "check", "kind")
)

func (s Sources) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{clientOK, clientAt, poll, online, lastSeen, route, ping, pingAt, success, duration, at} {
		ch <- d
	}
}

func number(v bool) float64 {
	if v {
		return 1
	}
	return 0
}

func (s Sources) Collect(ch chan<- prometheus.Metric) {
	emit := func(d *prometheus.Desc, v float64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v, labels...)
	}
	snap := s.Snapshot()
	fresh := snap.Status != nil && snap.StatusErr == nil
	emit(poll, number(fresh))
	if fresh {
		now := time.Now()
		device := func(d tailnet.Device) {
			emit(online, number(d.Online), d.ID, d.HostName)
			if !d.Online && !d.LastSeen.IsZero() {
				emit(lastSeen, float64(d.LastSeen.Unix()), d.ID, d.HostName)
			}
			for _, prefix := range d.PrimaryRoutes {
				emit(route, 1, d.ID, d.HostName, prefix.String())
			}
			// An offline node is never pinged, and its last result stays.
			if p, ok := snap.Pings[d.ID]; ok && !p.At.IsZero() {
				emit(pingAt, float64(p.At.Unix()), d.ID, d.HostName)
				if d.Online && p.Fresh(now) {
					emit(ping, number(p.Result != nil && p.Err == nil), d.ID, d.HostName)
				}
			}
		}
		device(snap.Status.Self)
		for _, d := range snap.Status.Peers {
			device(d)
		}
	}
	if s.Clients != nil {
		for id, a := range s.Clients() {
			emit(clientOK, number(len(a.Families) > 0), id, a.Name)
			if !a.LastSuccess.IsZero() {
				emit(clientAt, float64(a.LastSuccess.Unix()), id, a.Name)
			}
		}
	}
	for _, state := range s.Checks() {
		c := state.Check
		if c.Paused || len(state.Recent) == 0 {
			continue
		}
		latest := state.Recent[len(state.Recent)-1]
		emit(success, number(latest.OK), c.ID, c.Name, c.Kind)
		emit(duration, latest.Latency.Seconds(), c.ID, c.Name, c.Kind)
		emit(at, float64(latest.At.Unix()), c.ID, c.Name, c.Kind)
	}
}
