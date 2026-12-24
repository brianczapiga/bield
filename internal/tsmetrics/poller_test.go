package tsmetrics

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"tailscale.com/util/usermetric"

	"github.com/manasseh-fikadu/bield/internal/tailnet"
)

const sample = `# TYPE tailscaled_inbound_bytes_total counter
# HELP tailscaled_inbound_bytes_total Received bytes
tailscaled_inbound_bytes_total{path="derp"} 70
tailscaled_inbound_bytes_total{path="direct_ipv4"} 30
# TYPE tailscaled_health_messages gauge
tailscaled_health_messages{type="warning"} 2
# TYPE tailscaled_outbound_dropped_packets_total counter
tailscaled_outbound_dropped_packets_total{reason="error"} 4
`

func TestPoll(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() != "/metrics" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected request")
		}
		if calls.Add(1) > 1 {
			http.Redirect(w, r, "/other", http.StatusFound)
			return
		}
		fmt.Fprint(w, sample)
	}))
	defer server.Close()
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != "100.64.0.2:5252" {
			t.Errorf("unexpected target %s", addr)
		}
		var d net.Dialer
		return d.DialContext(ctx, network, server.Listener.Addr().String())
	}
	peer := tailnet.Device{ID: "a", HostName: "nas", IPs: []netip.Addr{netip.MustParseAddr("100.64.0.2")}, Tags: []string{"tag:monitor"}, Online: true}
	other := peer
	other.ID = "b"
	other.Tags = nil
	st := &tailnet.Status{Peers: []tailnet.Device{peer, other}}
	p := New(dial, func() tailnet.Snapshot { return tailnet.Snapshot{Status: st} }, []string{"tag:monitor"}, time.Minute)
	ticks := make(chan time.Time)
	updates := make(chan struct{}, 2)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go p.run(ctx, func() { updates <- struct{}{} }, ticks)
	poll := func() {
		t.Helper()
		<-updates // inventory
		if len(st.Peers) > 0 && st.Peers[0].Online {
			<-updates // completed request
		}
	}
	poll()
	got := p.Snapshot()
	a := got["a"]
	if len(got) != 1 || len(a.Families) != 3 || a.Warnings == nil || *a.Warnings != 2 || a.Drops == nil || *a.Drops != 4 || a.Inbound["derp"] != 70 {
		t.Fatalf("bad snapshot %+v", got)
	}
	if p.snapshot(time.Now().Add(3 * time.Minute))["a"].Families != nil {
		t.Fatal("expired samples")
	}
	ticks <- time.Now()
	poll()
	if b := p.Snapshot()["a"]; b.Families != nil || b.LastSuccess != a.LastSuccess || calls.Load() != 2 {
		t.Fatalf("redirect followed or stale data: %+v", b)
	}
	st.Peers[0].Online = false
	ticks <- time.Now()
	poll()
	if b := p.Snapshot()["a"]; b.Families != nil || b.LastSuccess != a.LastSuccess || calls.Load() != 2 {
		t.Fatal("offline peer was scraped or lost its last success")
	}
	st.Peers = nil
	ticks <- time.Now()
	poll()
	if len(p.Snapshot()) != 0 {
		t.Fatal("removed peer retained")
	}
}

func TestRejectInvalid(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"", "invalid", sample + sample, strings.Replace(sample, "path=", "bield_node_id=", 1), strings.Replace(sample, "70", "NaN", 1), strings.Replace(sample, "70", "70 100", 1), strings.Repeat("x", maxBytes+1)} {
		if _, err := parse(strings.NewReader(s), tailnet.Device{ID: "id"}); err == nil {
			t.Errorf("accepted %.60q", s)
		}
	}
}

// Exercise the same exposition format as the Tailscale version Bield uses.
func TestTailscaleRegistry(t *testing.T) {
	t.Parallel()
	var reg usermetric.Registry
	type path struct{ Path string }
	traffic := usermetric.NewMultiLabelMapWithRegistry[path](&reg, "tailscaled_outbound_bytes_total", "counter", "Sent bytes")
	traffic.Add(path{"direct_ipv6"}, 1234)
	reg.NewGauge("tailscaled_home_derp_region_id", "Relay region").Set(7)
	w := httptest.NewRecorder()
	reg.Handler(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	a, err := parse(w.Body, tailnet.Device{ID: "node", HostName: "server"})
	if err != nil || a.Outbound["direct_ipv6"] != 1234 || len(a.Families) != 2 {
		t.Fatalf("unexpected Tailscale response: %+v, %v", a, err)
	}
}

func TestDropOverflow(t *testing.T) {
	t.Parallel()
	const drops = `# TYPE tailscaled_inbound_dropped_packets_total counter
tailscaled_inbound_dropped_packets_total{reason="a"} 1e308
tailscaled_inbound_dropped_packets_total{reason="b"} 1e308
`
	if _, err := parse(strings.NewReader(drops), tailnet.Device{ID: "node"}); err == nil {
		t.Fatal("accepted non-finite total")
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSlowPeers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		st := &tailnet.Status{}
		for i := range 25 {
			ip := netip.AddrFrom4([4]byte{100, 64, 0, byte(i + 1)})
			st.Peers = append(st.Peers, tailnet.Device{ID: ip.String(), IPs: []netip.Addr{ip}, Tags: []string{"tag:monitor"}, Online: true})
		}
		const fast = "100.64.0.1"
		p := New(nil, func() tailnet.Snapshot { return tailnet.Snapshot{Status: st} }, []string{"tag:monitor"}, 5*time.Second)
		seen := map[string]bool{}
		var mu sync.Mutex
		p.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			seen[r.URL.Hostname()] = true
			mu.Unlock()
			if r.URL.Hostname() != fast {
				<-r.Context().Done()
				return nil, r.Context().Err()
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(sample))}, nil
		})
		var last atomic.Pointer[time.Time]
		last.Store(new(time.Time))
		go p.Run(ctx, func() {
			at := p.Snapshot()[fast].LastSuccess
			last.Store(&at)
		})
		for i := range 4 {
			synctest.Wait()
			a := p.Snapshot()[fast]
			published := *last.Load()
			if len(a.Families) == 0 || !a.LastSuccess.Equal(published) || time.Since(published) >= 5*time.Second {
				t.Fatalf("healthy peer missing or stale at tick %d: last success %v, published %v", i, a.LastSuccess, published)
			}
			time.Sleep(5 * time.Second)
		}
		synctest.Wait()
		mu.Lock()
		defer mu.Unlock()
		if len(seen) != len(st.Peers) {
			t.Fatalf("only %d of %d peers attempted", len(seen), len(st.Peers))
		}
	})
}

func TestRemovedPeerInFlight(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		status := &tailnet.Status{Peers: []tailnet.Device{{ID: "server", IPs: []netip.Addr{netip.MustParseAddr("100.64.0.2")}, Tags: []string{"tag:monitor"}, Online: true}}}
		ticks := make(chan time.Time)
		release := make(chan struct{})
		p := New(nil, func() tailnet.Snapshot { return tailnet.Snapshot{Status: status} }, []string{"tag:monitor"}, time.Minute)
		p.client.Transport = transportFunc(func(*http.Request) (*http.Response, error) {
			<-release
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(sample))}, nil
		})
		go p.run(ctx, func() {}, ticks)
		synctest.Wait()
		if _, ok := p.Snapshot()["server"]; !ok {
			t.Fatal("missing pending peer")
		}
		status.Peers = nil
		ticks <- time.Now()
		synctest.Wait()
		close(release)
		synctest.Wait()
		if len(p.Snapshot()) != 0 {
			t.Fatal("late response restored a removed peer")
		}
	})
}
