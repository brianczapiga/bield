package metrics_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/manasseh-fikadu/bield/internal/checks"
	"github.com/manasseh-fikadu/bield/internal/config"
	"github.com/manasseh-fikadu/bield/internal/metrics"
	"github.com/manasseh-fikadu/bield/internal/store"
	"github.com/manasseh-fikadu/bield/internal/tailnet"
)

func sources() metrics.Sources {
	return metrics.Sources{
		Snapshot: func() tailnet.Snapshot {
			return tailnet.Snapshot{
				Status: &tailnet.Status{Self: tailnet.Device{ID: "self", HostName: "hub", Online: true}, Peers: []tailnet.Device{{ID: "a", HostName: "router", LastSeen: time.Unix(123, 0), PrimaryRoutes: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}}, {ID: "b", HostName: "nas", Online: true}, {ID: "c", HostName: "lost", Online: true}}},
				Pings:  map[string]tailnet.PingRecord{"a": {At: time.Now(), Result: &tailnet.PingResult{}}, "b": {At: time.Now(), Result: &tailnet.PingResult{}}, "c": {At: time.Now()}},
			}
		},
		Checks: func() []checks.Status {
			return []checks.Status{{Check: store.Check{ID: "id", Kind: "http", Name: "app", Target: "https://secret"}, Recent: []checks.Result{{}, {OK: true, At: time.Unix(456, 0), Latency: 25 * time.Millisecond, Detail: "secret"}}}}
		},
	}
}

func scrape(h http.Handler, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/metrics", nil)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	r.Header.Set("X-Forwarded-For", "100.64.0.1")
	r.Header.Set("Tailscale-User-Login", "allowed")
	r.Header.Set("Cookie", "session=test")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestScrape(t *testing.T) {
	t.Parallel()
	h, err := metrics.New(t.Context(), config.Metrics{Auth: "static", Key: "right"}, sources())
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"", "wrong"} {
		if w := scrape(h, token); w.Code != 401 || strings.Contains(w.Body.String(), "bield_") {
			t.Fatal("unverified scrape")
		}
	}
	w := scrape(h, "right")
	body := w.Body.String()
	if w.Code != 200 || strings.Contains(body, "secret") {
		t.Fatalf("scrape %d: %s", w.Code, body)
	}
	for _, want := range []string{
		`bield_node_online{node="router",node_id="a"} 0`,
		`bield_node_last_seen_timestamp_seconds{node="router",node_id="a"} 123`,
		`bield_route_primary{node="router",node_id="a",prefix="192.0.2.0/24"} 1`,
		`bield_node_ping_success{node="nas",node_id="b"} 1`,
		`bield_node_ping_success{node="lost",node_id="c"} 0`,
		`bield_check_success{check="app",check_id="id",kind="http"} 1`,
		`bield_check_duration_seconds{check="app",check_id="id",kind="http"} 0.025`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(body, `bield_node_ping_success{node="router"`) {
		t.Error("an offline node reports its last ping")
	}
}

func TestWhoIs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		peer *tailnet.Identity
		want int
	}{
		{"unknown", nil, 403},
		{"self", &tailnet.Identity{NodeID: "self", LoginName: "allowed"}, 403},
		{"login", &tailnet.Identity{NodeID: "a", LoginName: "allowed"}, 200},
		{"tag", &tailnet.Identity{NodeID: "a", Tags: []string{"tag:scraper"}}, 200},
		{"other", &tailnet.Identity{NodeID: "a", Tags: []string{"tag:other"}, LoginName: "allowed"}, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := sources()
			s.WhoIs = func(_ context.Context, addr string) (*tailnet.Identity, error) {
				if addr != "192.0.2.1:1234" {
					t.Fatalf("wrong address %s", addr)
				}
				return tc.peer, nil
			}
			h, err := metrics.New(t.Context(), config.Metrics{Auth: "tailscale", Tags: []string{"tag:scraper"}, Logins: []string{"allowed"}}, s)
			if err != nil {
				t.Fatal(err)
			}
			if got := scrape(h, "").Code; got != tc.want {
				t.Fatalf("got %d", got)
			}
		})
	}
}

func TestOIDC(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var up atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/keys" {
			if err := json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, Use: "sig"}}}); err != nil {
				t.Error(err)
			}
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]string{"issuer": "http://" + r.Host, "jwks_uri": "http://" + r.Host + "/keys"}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	h, err := metrics.New(t.Context(), config.Metrics{Auth: "oidc", Issuer: server.URL, Audience: "metrics", Subjects: []string{"scraper"}}, sources())
	if err != nil {
		t.Fatalf("an issuer that is down stopped the start: %v", err)
	}
	if w := scrape(h, "token"); w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
		t.Fatalf("scrape before discovery: %d", w.Code)
	}
	up.Store(true)
	for end := time.Now().Add(20 * time.Second); scrape(h, "").Code == http.StatusServiceUnavailable; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("discovery never recovered")
		}
	}
	for _, tc := range []struct {
		name, iss, aud, sub string
		ttl                 time.Duration
		want                int
	}{
		{"valid", server.URL, "metrics", "scraper", time.Minute, 200},
		{"issuer", "https://other.example", "metrics", "scraper", time.Minute, 401},
		{"audience", server.URL, "dashboard", "scraper", time.Minute, 401},
		{"subject", server.URL, "metrics", "other", time.Minute, 401},
		{"expired", server.URL, "metrics", "scraper", -time.Minute, 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token, err := jwt.Signed(signer).Claims(jwt.Claims{Issuer: tc.iss, Subject: tc.sub, Audience: jwt.Audience{tc.aud}, Expiry: jwt.NewNumericDate(time.Now().Add(tc.ttl))}).Serialize()
			if err != nil {
				t.Fatal(err)
			}
			if got := scrape(h, token).Code; got != tc.want {
				t.Fatalf("got %d", got)
			}
		})
	}
}

func TestExpiredPing(t *testing.T) {
	t.Parallel()
	src := sources()
	snap := src.Snapshot()
	snap.Pings["b"] = tailnet.PingRecord{At: time.Unix(321, 0), Result: &tailnet.PingResult{}}
	src.Snapshot = func() tailnet.Snapshot { return snap }
	h, err := metrics.New(t.Context(), config.Metrics{Auth: "none"}, src)
	if err != nil {
		t.Fatal(err)
	}
	body := scrape(h, "").Body.String()
	if strings.Contains(body, `bield_node_ping_success{node="nas"`) || !strings.Contains(body, `bield_node_ping_timestamp_seconds{node="nas",node_id="b"} 321`) {
		t.Errorf("expired ping should have only an observation timestamp: %s", body)
	}
}

func TestScrapeViews(t *testing.T) {
	t.Parallel()
	src := sources()
	snap := src.Snapshot()
	src.Snapshot = func() tailnet.Snapshot { return snap }
	h, err := metrics.New(t.Context(), config.Metrics{Auth: "none"}, src)
	if err != nil {
		t.Fatal(err)
	}
	request := func(path, browserHeader string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		if browserHeader != "" {
			r.Header.Set(browserHeader, "cross-site")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for _, path := range []string{"/metrics", "/metrics/bield"} {
		for _, header := range []string{"Origin", "Sec-Fetch-Site"} {
			if w := request(path, header); w.Code != 403 || strings.Contains(w.Body.String(), "bield_") {
				t.Errorf("%s with %s returned %d", path, header, w.Code)
			}
		}
	}
	if w := request("/metrics/bield/extra", ""); w.Code != 404 {
		t.Errorf("unexpected subpath returned %d", w.Code)
	}
	snap.StatusErr = context.DeadlineExceeded
	all := request("/metrics", "")
	own := request("/metrics/bield", "")
	body := all.Body.String()
	if all.Code != 200 || own.Code != 200 || body != own.Body.String() ||
		!strings.Contains(body, "bield_tailnet_poll_success 0") ||
		!strings.Contains(body, "bield_check_success{") ||
		strings.Contains(body, "bield_node_") || strings.Contains(body, "bield_route_") {
		t.Fatalf("unexpected views after failed poll: %s / %s", body, own.Body)
	}
}

func TestMetricsNetworkAndAuth(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, mode, remote, credential string
		want                           int
	}{
		{"single address", "none", "192.0.2.4:9090", "", 200},
		{"mapped peer", "none", "[::ffff:192.0.2.4]:9090", "", 200},
		{"IPv6 subnet", "none", "[2001:db8::1]:9090", "", 200},
		{"other IPv6", "none", "[2001:db8:1::1]:9090", "", 403},
		{"unknown peer", "none", "invalid", "", 403},
		{"forged headers", "none", "192.0.2.5:9090", "", 403},
		{"valid key outside", "static", "192.0.2.5:9090", "secret", 403},
		{"missing key inside", "static", "192.0.2.4:9090", "", 401},
		{"both pass", "static", "192.0.2.4:9090", "secret", 200},
		{"tag outside", "tailscale", "100.64.0.5:9090", "tag:prometheus", 403},
		{"other tag inside", "tailscale", "100.64.0.4:9090", "tag:other", 403},
		{"tag inside", "tailscale", "100.64.0.4:9090", "tag:prometheus", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{"BIELD_METRICS_AUTH": tc.mode, "BIELD_METRICS_ALLOW_CIDRS": "192.0.2.4, 2001:db8::/64,100.64.0.4/32"}
			if tc.mode == "static" {
				env["BIELD_METRICS_KEY"] = "secret"
			}
			if tc.mode == "tailscale" {
				env["BIELD_METRICS_AUTH_TAGS"] = "tag:prometheus"
			}
			cfg, err := config.Parse(nil, func(k string) string { return env[k] }, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			src := sources()
			src.WhoIs = func(_ context.Context, addr string) (*tailnet.Identity, error) {
				if addr != "100.64.0.4:9090" {
					t.Fatalf("unexpected WhoIs for %q", addr)
				}
				return &tailnet.Identity{NodeID: "scraper", Tags: []string{tc.credential}}, nil
			}
			h, err := metrics.New(t.Context(), cfg.Metrics, src)
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{"/metrics", "/metrics/bield", "/metrics/tailscale", "/metrics/tailscale/a"} {
				r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
				r.RemoteAddr = tc.remote
				r.Header.Set("X-Forwarded-For", "192.0.2.4")
				r.Header.Set("Forwarded", "for=192.0.2.4")
				if tc.credential != "" {
					r.Header.Set("Authorization", "Bearer "+tc.credential)
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				want := tc.want
				if want == 200 && strings.HasPrefix(path, "/metrics/tailscale") {
					want = 404
				}
				if w.Code != want {
					t.Errorf("%s got %d, want %d", path, w.Code, want)
				}
			}
		})
	}
}

func TestScrapeLimits(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h, err := metrics.New(t.Context(), config.Metrics{Auth: "static", Key: "secret"}, sources())
		if err != nil {
			t.Fatal(err)
		}
		for range 20 {
			if w := scrape(h, "wrong"); w.Code != 401 {
				t.Fatalf("unexpected %d", w.Code)
			}
		}
		if w := scrape(h, "secret"); w.Code != 429 || w.Header().Get("Retry-After") == "" {
			t.Errorf("burst returned %d", w.Code)
		}
		time.Sleep(time.Second)
		if w := scrape(h, "secret"); w.Code != 200 {
			t.Errorf("after refill: %d", w.Code)
		}
		if w := scrape(h, strings.Repeat("x", 8193)); w.Code != 431 {
			t.Errorf("oversized credentials: %d", w.Code)
		}
	})
}

func TestLimitBeforeWhoIs(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		src := sources()
		release := make(chan struct{})
		src.WhoIs = func(ctx context.Context, _ string) (*tailnet.Identity, error) {
			select {
			case <-release:
			case <-ctx.Done():
			}
			return nil, nil
		}
		h, err := metrics.New(t.Context(), config.Metrics{Auth: "tailscale", Tags: []string{"tag:monitor"}}, src)
		if err != nil {
			t.Fatal(err)
		}
		for range 4 {
			go scrape(h, "")
		}
		synctest.Wait()
		w := scrape(h, "")
		close(release)
		if w.Code != 503 || w.Header().Get("Retry-After") == "" {
			t.Errorf("fifth request: %d", w.Code)
		}
	})
}
