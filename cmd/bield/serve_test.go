package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/manasseh-fikadu/bield/internal/api"
	"github.com/manasseh-fikadu/bield/internal/config"
	"github.com/manasseh-fikadu/bield/internal/oidc"
	"github.com/manasseh-fikadu/bield/internal/tailnet"
	"github.com/manasseh-fikadu/bield/internal/tailnet/tailnettest"
)

var laptopIP = netip.MustParseAddr("100.64.0.2")

func testConfig(t *testing.T, mode string) config.Config {
	t.Helper()
	return config.Config{
		Tailscale:   mode,
		Hostname:    config.DefaultHostname,
		SetupListen: "127.0.0.1:0",
		Port:        config.DefaultPort,
		DataDir:     filepath.Join(t.TempDir(), "data"),
	}
}

func fakeTailnet(state string) *tailnettest.Tailnet {
	return tailnettest.New(tailnet.Status{
		State:    state,
		LoginURL: "https://login.tailscale.com/a/0123456789",
		Self:     tailnet.Device{ID: "bield", DNSName: "bield.example.ts.net", IPs: []netip.Addr{netip.MustParseAddr("100.64.0.1")}},
		Peers: []tailnet.Device{
			{ID: "laptop", DNSName: "laptop.example.ts.net", IPs: []netip.Addr{laptopIP}, Owner: "alice@example.com", Online: true},
		},
	})
}

func openFake(tn tailnet.Node) openNodeFunc {
	return func(context.Context, config.Config, *slog.Logger) (tailnet.Node, error) { return tn, nil }
}

// startServe runs runServe until the test ends, and returns its log.
func startServe(t *testing.T, cfg config.Config, tn tailnet.Node) *logWriter {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	log := newLogWriter()
	done := make(chan error, 1)
	go func() { done <- runServe(ctx, cfg, log, openFake(tn)) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("runServe() error = %v, want none; log:\n%s", err, log)
		}
	})
	return log
}

func get(t *testing.T, client *http.Client, url string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	return res.StatusCode, string(body)
}

// getUntil GETs url until done says the answer is the one the test waits
// for, or 10 seconds have passed, and returns the last answer.
func getUntil(t *testing.T, client *http.Client, url string, done func(code int, body string) bool) (int, string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		code, body := get(t, client, url)
		if done(code, body) || time.Now().After(deadline) {
			return code, body
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestServe_tailnet(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{config.Embedded, config.Host} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			tn := fakeTailnet(tailnet.StateRunning)
			cfg := testConfig(t, mode)
			log := startServe(t, cfg, tn)
			log.waitFor(t, "bield is running")

			code, body := get(t, tn.Client(laptopIP), tailnettest.URL+"/api/health")

			if code != http.StatusOK || !strings.Contains(body, `"status":"ok"`) {
				t.Errorf("GET /api/health on the tailnet = %d %q, want 200 and ok", code, body)
			}
			if _, err := os.Stat(filepath.Join(cfg.DataDir, "bield.db")); err != nil {
				t.Errorf("runServe() didn't create the database: %v", err)
			}
			if !strings.Contains(log.String(), "url="+tailnettest.URL) {
				t.Errorf("log doesn't give the app's URL:\n%s", log)
			}
			// Host mode has no setup page, so nothing listens off the tailnet.
			if setup := strings.Contains(log.String(), "setup page"); setup != (mode == config.Embedded) {
				t.Errorf("serving a setup page = %v in %s mode; log:\n%s", setup, mode, log)
			}
		})
	}
}

func TestServe_login(t *testing.T) {
	t.Parallel()
	tn := fakeTailnet(tailnet.StateNeedsLogin)
	log := startServe(t, testConfig(t, config.Embedded), tn)
	line := log.waitFor(t, "log Bield in to your tailnet")
	m := regexp.MustCompile(`setup_page=(\S+)`).FindStringSubmatch(line)
	if m == nil || !strings.Contains(line, "login_url=https://login.tailscale.com/a/0123456789") {
		t.Fatalf("the login line doesn't give the setup page and the login URL: %s", line)
	}
	setupURL := m[1]
	local := &http.Client{}
	if strings.Contains(log.String(), "other machines can reach the setup page") {
		t.Errorf("warned that a setup page on 127.0.0.1 can be reached from other machines; log:\n%s", log)
	}

	if code, body := get(t, local, setupURL); code != http.StatusOK || !strings.Contains(body, "Add Bield to your tailnet") {
		t.Errorf("setup page before login = %d:\n%s", code, body)
	}
	if code, _ := get(t, local, setupURL+"/api/health"); code != http.StatusNotFound {
		t.Errorf("GET /api/health on the setup address = %d, want 404", code)
	}

	tn.SetStatus(tailnet.Status{State: tailnet.StateRunning, Self: tailnet.Device{ID: "bield"}})
	log.waitFor(t, "bield is running")

	if code, body := get(t, local, setupURL); code != http.StatusOK || !strings.Contains(body, `href="`+tailnettest.URL+`"`) {
		t.Errorf("setup page after login = %d, want a link to the app:\n%s", code, body)
	}
}

func TestServe_loginInDocker(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		listen    string
		wantSetup bool
	}{
		{name: "loopback, which only the container can open", listen: "127.0.0.1:0"},
		{name: "every address, for a published port", listen: "0.0.0.0:0", wantSetup: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t, config.Embedded)
			cfg.Installed = config.InstalledDocker
			cfg.SetupListen = tt.listen
			log := startServe(t, cfg, fakeTailnet(tailnet.StateNeedsLogin))

			line := log.waitFor(t, "log Bield in to your tailnet")

			if !strings.Contains(line, "login_url=https://login.tailscale.com/a/0123456789") {
				t.Errorf("the login line doesn't give the login URL: %s", line)
			}
			if got := strings.Contains(line, "setup_page="); got != tt.wantSetup {
				t.Errorf("the login line gives the setup page = %v, want %v: %s", got, tt.wantSetup, line)
			}
			if got := strings.Contains(log.String(), "serving the setup page"); got != tt.wantSetup {
				t.Errorf("logged the setup page's address = %v, want %v; log:\n%s", got, tt.wantSetup, log)
			}
		})
	}
}

func TestServe_firstAdmins(t *testing.T) {
	t.Parallel()
	const alice, bob, carol = "alice@example.com", "bob@example.com", "carol@example.com"
	tests := []struct {
		name     string
		owner    string   // of Bield's node; "" means it's tagged
		admins   []string // BIELD_ADMINS
		existing []string // admins already in the database
		want     []string
		wantLog  string
	}{
		{name: "owner of Bield's node", owner: alice, want: []string{alice}, wantLog: "made Bield's first admins"},
		{name: "owner and BIELD_ADMINS", owner: alice, admins: []string{bob}, want: []string{alice, bob}},
		{name: "tagged node uses BIELD_ADMINS", admins: []string{bob}, want: []string{bob}},
		{name: "tagged node and no BIELD_ADMINS", wantLog: "Bield has no admins"},
		{name: "already has admins", owner: alice, admins: []string{bob}, existing: []string{carol}, want: []string{carol}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t, config.Host)
			cfg.Admins = tt.admins
			if len(tt.existing) > 0 {
				var out bytes.Buffer
				for _, login := range tt.existing {
					if err := run(t.Context(), []string{"admin", "add", "--data-dir", cfg.DataDir, login}, &out, &out); err != nil {
						t.Fatalf("bield admin add: %v\n%s", err, &out)
					}
				}
			}
			tn := fakeTailnet(tailnet.StateRunning)
			st, _ := tn.Status(t.Context())
			if tt.owner != "" {
				st.Self.Owner = tt.owner
			} else {
				st.Self.Tags = []string{"tag:bield"}
			}
			tn.SetStatus(*st)

			log := startServe(t, cfg, tn)
			log.waitFor(t, "bield is running")

			var out bytes.Buffer
			if err := run(t.Context(), []string{"admin", "list", "--data-dir", cfg.DataDir}, &out, io.Discard); err != nil {
				t.Fatal(err)
			}
			var got []string
			for line := range strings.Lines(out.String()) {
				if login, role, _ := strings.Cut(strings.TrimSpace(line), " "); strings.TrimSpace(role) == "admin" {
					got = append(got, login)
				}
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("admins = %q, want %q", got, tt.want)
			}
			if !strings.Contains(log.String(), tt.wantLog) {
				t.Errorf("log doesn't say %q:\n%s", tt.wantLog, log)
			}
		})
	}
}

// The owner of Bield's node signs in from their own devices, and the node
// itself is anonymous.
func TestServe_signIn(t *testing.T) {
	t.Parallel()
	tn := fakeTailnet(tailnet.StateRunning)
	st, _ := tn.Status(t.Context())
	st.Self.Owner = "alice@example.com"
	tn.SetStatus(*st)
	log := startServe(t, testConfig(t, config.Host), tn)
	log.waitFor(t, "bield is running")

	code, body := get(t, tn.Client(laptopIP), tailnettest.URL+"/api/me")
	if code != http.StatusOK || !strings.Contains(body, `"login":"alice@example.com"`) || !strings.Contains(body, `"role":"admin"`) {
		t.Errorf("GET /api/me from alice's laptop = %d %s, want alice as an admin", code, body)
	}
	if code, _ := get(t, tn.Client(laptopIP), tailnettest.URL+"/api/debug/tailnet"); code != http.StatusOK {
		t.Errorf("GET /api/debug/tailnet from alice's laptop = %d, want 200", code)
	}
	self := netip.MustParseAddr("100.64.0.1")
	if code, body := get(t, tn.Client(self), tailnettest.URL+"/api/me"); !strings.Contains(body, `"reason":"bield-machine"`) {
		t.Errorf("GET /api/me from Bield's own node = %d %s, want anonymous", code, body)
	}
}

// Stopping the server ends the live streams that browsers keep open, rather
// than waiting for them until the shutdown times out.
func TestServe_endsStreams(t *testing.T) {
	t.Parallel()
	tn := fakeTailnet(tailnet.StateRunning)
	st, _ := tn.Status(t.Context())
	st.Self.Owner = "alice@example.com"
	tn.SetStatus(*st)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	log := newLogWriter()
	done := make(chan error, 1)
	go func() { done <- runServe(ctx, testConfig(t, config.Host), log, openFake(tn)) }()
	log.waitFor(t, "bield is running")

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, tailnettest.URL+"/api/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := tn.Client(laptopIP).Do(req)
	if err != nil {
		t.Fatalf("GET /api/stream: %v", err)
	}
	defer func() { _ = res.Body.Close() }()
	body := bufio.NewReader(res.Body)
	if line, err := body.ReadString('\n'); err != nil || line != "event: snapshot\n" {
		t.Fatalf("GET /api/stream = %d, first line %q, error %v; want a snapshot event", res.StatusCode, line, err)
	}
	// Keep reading, as a browser does. The fake tailnet's connections have no
	// buffer, so the server can't finish a response no one reads.
	go func() { _, _ = io.Copy(io.Discard, body) }()

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("runServe() error = %v, want none; log:\n%s", err, log)
		}
	case <-time.After(shutdownTimeout / 2):
		t.Fatalf("runServe() is still waiting for the stream to end; log:\n%s", log)
	}
}

func TestServe_errors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		cfg     func(*testing.T) config.Config
		open    openNodeFunc
		wantErr string // substring
	}{
		{
			name: "HTTP address in use",
			cfg: func(t *testing.T) config.Config {
				t.Helper()
				var lc net.ListenConfig
				ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = ln.Close() })
				cfg := testConfig(t, config.Embedded)
				cfg.OIDC = config.OIDC{Mode: "oidc", PublicURL: "https://dashboard.test", Issuer: "https://127.0.0.1:1", TokenEncryptionKey: make([]byte, 32)}
				cfg.HTTPListen = ln.Addr().String()
				return cfg
			},
			open:    openFake(fakeTailnet(tailnet.StateRunning)),
			wantErr: "listen for HTTP on",
		},
		{
			name: "bad setup address",
			cfg: func(t *testing.T) config.Config {
				t.Helper()
				cfg := testConfig(t, config.Embedded)
				cfg.SetupListen = "not-an-address"
				return cfg
			},
			wantErr: "listen on not-an-address",
		},
		{
			name: "data directory is a file",
			cfg: func(t *testing.T) config.Config {
				t.Helper()
				cfg := testConfig(t, config.Embedded)
				cfg.DataDir = filepath.Join(t.TempDir(), "file")
				if err := os.WriteFile(cfg.DataDir, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				return cfg
			},
			wantErr: "bield.db",
		},
		{
			name: "Tailscale isn't running",
			cfg:  func(t *testing.T) config.Config { t.Helper(); return testConfig(t, config.Host) },
			open: func(context.Context, config.Config, *slog.Logger) (tailnet.Node, error) {
				return nil, errors.New("no tailscaled")
			},
			wantErr: "connect to the tailnet: no tailscaled",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			open := tt.open
			if open == nil {
				open = func(context.Context, config.Config, *slog.Logger) (tailnet.Node, error) {
					t.Error("runServe() connected to the tailnet before failing")
					return fakeTailnet(tailnet.StateRunning), nil
				}
			}

			err := runServe(t.Context(), tt.cfg(t), io.Discard, open)

			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("runServe() error = %v, want one containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestLoopback(t *testing.T) {
	t.Parallel()
	tests := []struct {
		addr net.Addr
		want bool
	}{
		{&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 4700}, true},
		{&net.TCPAddr{IP: net.IPv6loopback, Port: 4700}, true},
		{&net.TCPAddr{IP: net.IPv4zero, Port: 4700}, false},
		{&net.TCPAddr{IP: net.IPv6unspecified, Port: 4700}, false},
		{&net.TCPAddr{IP: net.IPv4(192, 168, 1, 20), Port: 4700}, false},
		{&net.UnixAddr{Name: "/run/bield.sock", Net: "unix"}, false},
	}
	for _, tt := range tests {
		if got := loopback(tt.addr); got != tt.want {
			t.Errorf("loopback(%v) = %v, want %v", tt.addr, got, tt.want)
		}
	}
}

func TestServe_badFlags(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	if err := serve(t.Context(), []string{"--tailscale", "funnel"}, &stderr); err == nil {
		t.Error("serve() with an unknown mode succeeded")
	}
}

// logWriter collects a log for waitFor to watch.
type logWriter struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	changed chan struct{} // closed and replaced on each write
}

func newLogWriter() *logWriter {
	return &logWriter{changed: make(chan struct{})}
}

func (w *logWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	close(w.changed)
	w.changed = make(chan struct{})
	return w.buf.Write(p)
}

func (w *logWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// waitFor waits until a line of the log contains marker, and returns it.
func (w *logWriter) waitFor(t *testing.T, marker string) string {
	t.Helper()
	timeout := time.After(30 * time.Second)
	for {
		w.mu.Lock()
		changed := w.changed
		for line := range strings.Lines(w.buf.String()) {
			if strings.Contains(line, marker) {
				w.mu.Unlock()
				return line
			}
		}
		w.mu.Unlock()
		select {
		case <-changed:
		case <-timeout:
			t.Fatalf("the log never said %q:\n%s", marker, w)
		}
	}
}

// firstSnapshot reads the first snapshot of the stream at url.
func firstSnapshot(t *testing.T, client *http.Client, url string) api.Snapshot {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"/api/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
	for sc.Scan() {
		if data, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
			var snap api.Snapshot
			if err := json.Unmarshal([]byte(data), &snap); err != nil {
				t.Fatal(err)
			}
			return snap
		}
	}
	t.Fatalf("the stream ended without a snapshot: %v", sc.Err())
	return api.Snapshot{}
}

func TestServe_demo(t *testing.T) {
	t.Parallel()
	cfg := config.Config{
		Demo: true, DemoListen: "127.0.0.1:0", DemoDevices: config.DefaultDemoDevices, DemoDays: 0.05,
		DataDir: filepath.Join(t.TempDir(), "data"),
	}
	// A demo has a tailnet of its own, whatever it's given.
	log := startServe(t, cfg, nil)
	line := log.waitFor(t, "bield is running")
	url := regexp.MustCompile(`url=(\S+)`).FindStringSubmatch(line)
	if url == nil {
		t.Fatalf("the log line %q doesn't give a URL", line)
	}
	client := &http.Client{Timeout: 20 * time.Second}

	code, body := get(t, client, url[1]+"/api/me")
	if code != http.StatusOK || !strings.Contains(body, `"role":"admin"`) || !strings.Contains(body, "alex@example.com") {
		t.Errorf("GET /api/me = %d %q, want Alex, an admin", code, body)
	}

	snap := firstSnapshot(t, client, url[1])
	if !snap.Hub.Demo || snap.Hub.Name != "Bield demo" || !snap.Hub.SetupDone {
		t.Errorf("hub = %+v, want a demo that has been set up", snap.Hub)
	}
	if len(snap.Devices) != config.DefaultDemoDevices {
		t.Errorf("%d devices, want %d", len(snap.Devices), config.DefaultDemoDevices)
	}
	var titles []string
	for _, a := range snap.Alerts {
		titles = append(titles, a.Title)
	}
	for _, want := range []string{"Disk 90% full on NAS", "Garage Pi is offline", "Garage camera is failing"} {
		if !slices.Contains(titles, want) {
			t.Errorf("alerts = %q, want %q among them", titles, want)
		}
	}
	if len(snap.Checks) < 14 || snap.Health.Failing == 0 {
		t.Errorf("%d checks and health %+v, want the demo's checks and one that fails", len(snap.Checks), snap.Health)
	}

	if code, body := get(t, client, url[1]+"/api/events"); code != http.StatusOK || !strings.Contains(body, "Garage Pi went offline") {
		t.Errorf("GET /api/events = %d %q, want the demo's log", code, body)
	}
	// Its coding tools have threads in every state, and one machine's are
	// stale. The agents send them a moment after Bield starts.
	var list api.ThreadList
	everyState := func() bool {
		c := list.Counts
		return c.Working > 0 && c.Waiting > 0 && c.Idle > 0 && c.Machines >= 2 &&
			slices.ContainsFunc(list.Devices, func(d api.ThreadDevice) bool { return d.Stale })
	}
	code, body = getUntil(t, client, url[1]+"/api/threads", func(code int, body string) bool {
		list = api.ThreadList{}
		return code == http.StatusOK && json.Unmarshal([]byte(body), &list) == nil && everyState()
	})
	if code != http.StatusOK || json.Unmarshal([]byte(body), &list) != nil {
		t.Fatalf("GET /api/threads = %d %q, want the demo's threads", code, body)
	}
	if c := list.Counts; c.Working == 0 || c.Waiting == 0 || c.Idle == 0 || c.Machines < 2 {
		t.Errorf("thread counts = %+v, want threads in every state on machines that report", c)
	}
	if !slices.ContainsFunc(list.Devices, func(d api.ThreadDevice) bool { return d.Stale }) {
		t.Errorf("thread devices = %+v, want a stale one", list.Devices)
	}
	// Finding model runners is on, and the machines run some of each status,
	// one on a stale machine and one that went away, with requests on the
	// models Bield serves.
	code, body = getUntil(t, client, url[1]+"/api/inference", func(code int, body string) bool {
		var l api.InferenceList
		return code == http.StatusOK && json.Unmarshal([]byte(body), &l) == nil && len(l.Runners) == 10
	})
	var runners api.InferenceList
	if code != http.StatusOK || json.Unmarshal([]byte(body), &runners) != nil {
		t.Fatalf("GET /api/inference = %d %q, want the demo's runners", code, body)
	}
	statuses, served, stale, requests := map[string]int{}, map[api.InferenceServed]int{}, 0, 0
	for _, r := range runners.Runners {
		statuses[r.Status]++
		served[r.Served]++
		if r.Stale {
			stale++
		}
		for _, m := range r.Models {
			requests += m.Requests1h
		}
	}
	if !runners.Find || len(runners.Runners) != 10 || statuses["up"] != 6 || statuses["needs-key"] != 1 || statuses["stopped"] != 1 ||
		statuses["error"] != 1 || statuses[api.InferenceGone] != 1 || served[api.InferenceServedSSH] != 6 || served[api.InferenceServedNo] != 4 ||
		stale != 1 || requests == 0 {
		t.Errorf("the demo's runners: find %v, %d runners, statuses %v, served %v, %d stale, %d requests; want 10 runners, 6 up and served over SSH, 4 not served, 1 gone, 1 stale and some requests",
			runners.Find, len(runners.Runners), statuses, served, stale, requests)
	}
	// Terminals need a real machine.
	code, body = get(t, client, url[1]+"/api/devices/anything/terminal/sessions")
	if code != http.StatusForbidden || !strings.Contains(body, "turned off in this demo") {
		t.Errorf("GET a terminal's sessions = %d %q, want a notice that a demo has none", code, body)
	}
	if strings.Contains(log.String(), "level=ERROR") {
		t.Errorf("the demo logged an error:\n%s", log)
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, "bield.db")); err != nil {
		t.Errorf("the demo didn't make its database: %v", err)
	}
}

func TestMCPRoutes(t *testing.T) {
	t.Parallel()
	const base = "https://dashboard.test"
	cfg := config.Config{OIDC: config.OIDC{Mode: "both", PublicURL: base, Issuer: "https://issuer.test", TokenEncryptionKey: make([]byte, 32)}, MCPEnabled: true}
	// Discovery metadata and the challenge must work before the provider is ready.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	provider, err := oidc.New(ctx, cfg.OIDC, nil)
	if err != nil {
		t.Fatal(err)
	}
	dashboard := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	h, err := withMCP(dashboard, cfg, provider)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		url    string
		status int
	}{
		{base + "/mcp", 401},
		{base + "/.well-known/oauth-protected-resource", 200},
		{base + "/.well-known/oauth-protected-resource/mcp", 200},
		{"https://other.test/mcp", 404},
		{"https://other.test/.well-known/oauth-protected-resource", 404},
		{base + "/%6dcp", 404},
		{base + "/api/me", 204},
		{base + "/auth/oidc/callback", 204},
		{base + "/", 204},
	} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.url, nil)
		r.RemoteAddr = "100.64.0.2:1234"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Errorf("%s: got %d, want %d", tc.url, w.Code, tc.status)
		}
		if tc.status == http.StatusOK && !strings.Contains(w.Body.String(), base+"/mcp") {
			t.Errorf("bad discovery document: %s", w.Body.String())
		}
	}
	// Throttling must run before authentication and leave discovery available.
	synctest.Test(t, func(t *testing.T) {
		request := func(path string) int {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, base+path, nil)
			r.RemoteAddr = "192.0.2.42:1234"
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			return w.Code
		}
		for range 20 {
			if got := request("/mcp"); got != http.StatusUnauthorized {
				t.Fatalf("challenge: got %d", got)
			}
		}
		if got := request("/mcp"); got != http.StatusTooManyRequests {
			t.Fatalf("burst: got %d", got)
		}
		if got := request(oidc.MCPMetadata); got != http.StatusOK {
			t.Fatalf("discovery: got %d", got)
		}
	})

}

func clientMetricsTailnet(t *testing.T) *tailnettest.Tailnet {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "# TYPE tailscaled_health_messages gauge\ntailscaled_health_messages{type=\"warning\"} 2\n")
	}))
	t.Cleanup(server.Close)
	tn := fakeTailnet(tailnet.StateRunning)
	st, err := tn.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	st.Self.Owner = "alice@example.com"
	st.Peers = append(st.Peers, tailnet.Device{ID: "server", DNSName: "server.example.ts.net", IPs: []netip.Addr{netip.MustParseAddr("100.64.0.3")}, Tags: []string{"tag:monitor"}, Online: true})
	tn.SetStatus(*st)
	tn.SetDialer(func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != "100.64.0.3:5252" {
			return nil, errors.New("unexpected dial")
		}
		var d net.Dialer
		return d.DialContext(ctx, network, server.Listener.Addr().String())
	})
	return tn
}

func TestServe_clientMetrics(t *testing.T) {
	t.Parallel()
	tn := clientMetricsTailnet(t)
	cfg := testConfig(t, config.Embedded)
	cfg.ClientMetrics = config.ClientMetrics{Tags: []string{"tag:monitor"}, Interval: time.Minute}
	startServe(t, cfg, tn).waitFor(t, "bield is running")
	client := tn.Client(laptopIP)
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		code, body := get(t, client, tailnettest.URL+"/api/snapshot")
		var snap api.Snapshot
		if code == http.StatusOK && json.Unmarshal([]byte(body), &snap) == nil {
			for _, d := range snap.Devices {
				if m := d.ClientMetrics; d.ID == "server" && m != nil && m.Available && m.Warnings != nil && *m.Warnings == 2 {
					return
				}
			}
		}
		if time.Now().After(end) {
			t.Fatalf("missing Tailscale client metrics in snapshot (status %d)", code)
		}
	}
}

func TestServe_metrics(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		metrics config.Metrics
		want    int
	}{
		{"disabled", config.Metrics{}, 0},
		{"shared", config.Metrics{Auth: "none"}, 200},
		{"protected", config.Metrics{Auth: "static", Key: "test-secret"}, 401},
		{"separate protected", config.Metrics{Auth: "static", Key: "test-secret", Port: 9191}, 401},
		{"separate", config.Metrics{Auth: "none", Port: 9191}, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tn := fakeTailnet(tailnet.StateRunning)
			cfg := testConfig(t, config.Embedded)
			cfg.Metrics = tc.metrics
			startServe(t, cfg, tn).waitFor(t, "bield is running")
			client := tn.Client(laptopIP)
			url := tailnettest.URL
			const sample = "bield_node_online"
			if tc.metrics.Port != 0 || tc.want == 0 {
				for _, path := range []string{"/metrics", "/metrics/bield"} {
					if _, body := get(t, client, url+path); strings.Contains(body, sample) {
						t.Fatal("metrics leaked on dashboard")
					}
				}
				if tc.want == 0 {
					return
				}
				url += ":9191"
				if code, _ := get(t, client, url+"/api/health"); code != http.StatusNotFound {
					t.Errorf("dashboard on metrics port: %d", code)
				}
			}
			for _, path := range []string{"/metrics", "/metrics/bield"} {
				code, body := get(t, client, url+path)
				if code != tc.want || strings.Contains(body, sample) != (code == 200) {
					t.Fatalf("scrape %s %d: %s", path, code, body)
				}
			}
		})
	}
}

func TestServe_metricsLocal(t *testing.T) {
	t.Parallel()
	tn := fakeTailnet(tailnet.StateRunning)
	cfg := testConfig(t, config.Embedded)
	cfg.Metrics = config.Metrics{Auth: "none", Listen: "127.0.0.1:0"}
	log := startServe(t, cfg, tn)
	line := log.waitFor(t, "serving metrics separately")
	addr := regexp.MustCompile(`127\.0\.0\.1:[0-9]+`).FindString(line)
	client := &http.Client{Timeout: 5 * time.Second}
	if code, body := get(t, client, "http://"+addr+"/metrics"); code != 200 || !strings.Contains(body, "bield_node_online") {
		t.Fatalf("scrape %d: %s", code, body)
	}
	if code, _ := get(t, client, "http://"+addr+"/api/health"); code != 404 {
		t.Errorf("metrics listener served dashboard: %d", code)
	}
}

func TestServe_passthrough(t *testing.T) {
	t.Parallel()
	tn := clientMetricsTailnet(t)
	cfg := testConfig(t, config.Embedded)
	cfg.ClientMetrics = config.ClientMetrics{Tags: []string{"tag:monitor"}, Interval: time.Minute}
	cfg.Metrics = config.Metrics{Auth: "none", Passthrough: true}
	startServe(t, cfg, tn).waitFor(t, "bield is running")
	client := tn.Client(laptopIP)
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		code, body := get(t, client, tailnettest.URL+"/metrics")
		if strings.Contains(body, "tailscaled_health_messages{") {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("missing client data: %d %s", code, body)
		}
	}
	for _, tc := range []struct {
		path        string
		code        int
		native, own bool
	}{
		{"/metrics/bield", 200, false, true},
		{"/metrics/tailscale", 200, true, false},
		{"/metrics/tailscale/server", 200, true, false},
		{"/metrics/tailscale/missing", 404, false, false},
	} {
		code, body := get(t, client, tailnettest.URL+tc.path)
		if code != tc.code || strings.Contains(body, "tailscaled_health_messages{") != tc.native || strings.Contains(body, "bield_node_online{") != tc.own {
			t.Errorf("%s: %d %s", tc.path, code, body)
		}
	}
}

func TestServe_HTTPListener(t *testing.T) {
	t.Parallel()
	tn := fakeTailnet(tailnet.StateRunning)
	cfg := testConfig(t, config.Embedded)
	cfg.OIDC = config.OIDC{Mode: "oidc", PublicURL: "https://dashboard.test", Issuer: "https://127.0.0.1:1", TokenEncryptionKey: make([]byte, 32)}
	cfg.MCPEnabled = true
	cfg.HTTPListen = "127.0.0.1:0"
	log := startServe(t, cfg, tn)
	line := log.waitFor(t, "serving HTTP behind a proxy")
	addr := regexp.MustCompile(`127\.0\.0\.1:[0-9]+`).FindString(line)
	client := &http.Client{Timeout: 5 * time.Second}
	for _, tc := range []struct {
		host, path string
		want       int
	}{
		{"dashboard.test", "/api/health", 200},
		{"dashboard.test:443", "/api/me", 401},
		{"bield.example.ts.net", "/api/health", 421},
		{"dashboard.test:8080", "/api/health", 421},
		{"dashboard.test", "/mcp", 401},
		{"dashboard.test", "/.well-known/oauth-protected-resource/mcp", 200},
	} {
		r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+tc.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Host = tc.host
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != tc.want {
			t.Errorf("%s%s: got %d, want %d", tc.host, tc.path, res.StatusCode, tc.want)
		}
	}
	if code, _ := get(t, tn.Client(laptopIP), tailnettest.URL+"/api/health"); code != 200 {
		t.Errorf("tailnet health: %d", code)
	}
}

func TestServe_proxyMetrics(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		auth     string
		external bool
		want     int
	}{
		{"tailscale", false, 404}, {"none", false, 404}, {"static", false, 404}, {"static", true, 401},
	} {
		tn := fakeTailnet(tailnet.StateRunning)
		cfg := testConfig(t, config.Embedded)
		cfg.OIDC = config.OIDC{Mode: "both", PublicURL: "https://dashboard.test", Issuer: "https://127.0.0.1:1", TokenEncryptionKey: make([]byte, 32)}
		cfg.HTTPListen = "127.0.0.1:0"
		cfg.Metrics = config.Metrics{Auth: tc.auth, External: tc.external}
		if tc.auth == "static" {
			cfg.Metrics.Key = "scraper"
		}
		if tc.auth == "tailscale" {
			cfg.Metrics.Logins = []string{"alice@example.com"}
		}
		line := startServe(t, cfg, tn).waitFor(t, "serving HTTP behind a proxy")
		addr := regexp.MustCompile(`127\.0\.0\.1:[0-9]+`).FindString(line)
		client := &http.Client{Timeout: 5 * time.Second}
		check := func(host, path, token string, want int) {
			t.Helper()
			r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			r.Host = host
			r.Header.Set("X-Forwarded-For", laptopIP.String())
			if token != "" {
				r.Header.Set("Authorization", "Bearer "+token)
			}
			resp, err := client.Do(r)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != want {
				t.Errorf("%s external=%v %s: got %d want %d", tc.auth, tc.external, path, resp.StatusCode, want)
			}
		}
		for _, path := range []string{"/metrics", "/metrics/bield", "/metrics/tailscale", "/metrics/tailscale/server"} {
			check("dashboard.test", path, "", tc.want)
		}
		if tc.external {
			check("dashboard.test", "/metrics", "scraper", 200)
			check("bield.example.ts.net", "/metrics", "scraper", 421)
		} else if tc.auth == "tailscale" {
			if code, _ := get(t, tn.Client(laptopIP), tailnettest.URL+"/metrics"); code != 200 {
				t.Fatalf("direct scrape: %d", code)
			}
		}
	}
}
