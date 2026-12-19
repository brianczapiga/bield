package api_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/manasseh-fikadu/bield/internal/api"
	"github.com/manasseh-fikadu/bield/internal/inference"
	"github.com/manasseh-fikadu/bield/internal/ssh/sshtest"
	"github.com/manasseh-fikadu/bield/internal/store"
)

// What the tests' requests and runners' answers say, which no log may have.
const (
	promptMarker = "a prompt about the blue heron"
	replyMarker  = "a reply about the green otter"
)

// A forwardEnv is Bield's /v1 on the test tailnet, served over HTTP as an
// OpenAI client reaches it, with fake runners on three machines: Bield's own,
// reached directly; the laptop, over its Bield SSH connection; and the
// server, which has no SSH, at its tailnet address.
type forwardEnv struct {
	g     api.Gateway
	opts  api.Options
	st    *store.Store
	sshd  *sshtest.Server
	srv   *httptest.Server
	token string // a viewer token of bob's
	logs  *lockedBuffer

	mu      sync.Mutex
	tailnet map[string]string // tailnet address → its fake runner's
	reports map[string][]string
}

func newForwardEnv(t *testing.T, demo bool) *forwardEnv {
	t.Helper()
	e := &forwardEnv{sshd: sshtest.New(), logs: &lockedBuffer{}, tailnet: map[string]string{}, reports: map[string][]string{}}
	t.Cleanup(e.sshd.Close)
	tn := testTailnet()
	status, _ := tn.Status(t.Context())
	status.Peers[0].OS = "linux"
	tn.SetStatus(*status)
	tn.SetDialer(func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == net.JoinHostPort(laptopIP.String(), "22") {
			return e.sshd.Dial(ctx, network, addr)
		}
		e.mu.Lock()
		to, ok := e.tailnet[addr]
		e.mu.Unlock()
		if !ok {
			return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
		}
		var d net.Dialer
		return d.DialContext(ctx, network, to)
	})
	e.st = testStore(t)
	logger := slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	e.opts = withStore(t, tn, e.st, api.Options{Inference: inference.NewStore(), Logger: logger, Demo: demo})
	t.Cleanup(func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		e.opts.SSH.Run(ctx)
	})
	e.g = api.NewGateway(e.opts)
	findRunners(t, e.opts, true)
	if _, err := e.opts.SSH.SetUp(t.Context(), "laptop", "alice", 22, alice); err != nil {
		t.Fatal(err)
	}
	key, err := e.opts.SSH.Key()
	if err != nil {
		t.Fatal(err)
	}
	e.sshd.Authorize(key.PublicKey())
	e.srv = httptest.NewServer(e.g)
	t.Cleanup(e.srv.Close)
	e.token = newToken(t, e.st, "chat", store.Viewer, bob)
	t.Cleanup(func() {
		// Nothing from a request or an answer is logged, whatever happened.
		for _, marker := range []string{promptMarker, replyMarker} {
			if strings.Contains(e.logs.String(), marker) {
				t.Errorf("the log has %q:\n%s", marker, e.logs)
			}
		}
	})
	return e
}

// place reports a runner of kind on port of a machine, with its models as
// id or id=state pairs (loaded if there's no state), answered by f, or by
// nothing if f is nil. On "bield", the port is f's. "tablet" has no SSH, and
// its runner listens on loopback, so Bield can't serve it.
func (e *forwardEnv) place(t *testing.T, machine, kind string, port int, f *fakeRunner, models ...string) {
	t.Helper()
	key, bind := machine, "loopback"
	for i, m := range models {
		if !strings.Contains(m, "=") {
			models[i] = m + "=loaded"
		}
	}
	switch machine {
	case "bield":
		key, port = store.HubID, f.port()
	case "laptop":
		if f != nil {
			e.sshd.HandlePort(net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), f.pipe)
		}
	case "server":
		bind = "all"
		if f != nil {
			e.mu.Lock()
			e.tailnet[net.JoinHostPort(serverIP.String(), strconv.Itoa(port))] = f.addr()
			e.mu.Unlock()
		}
	}
	e.mu.Lock()
	e.reports[key] = append(e.reports[key], runner(port, bind, kind, "up", kind, models...))
	reports := slices.Clone(e.reports[key])
	e.mu.Unlock()
	reportRunners(t, e.opts, key, reports...)
}

// post sends body to path on Bield's /v1 as an OpenAI client does, with the
// viewer token, and a cookie no runner may get.
func (e *forwardEnv) post(t *testing.T, ctx context.Context, path, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = bieldHost
	req.Header.Set("Authorization", "Bearer "+e.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", "session=for-bield-only")
	resp, err := e.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// An answer is the status and headers of an answer that postRead read.
type answer struct {
	StatusCode int
	Header     http.Header
}

// postRead is post that reads the whole answer.
func (e *forwardEnv) postRead(t *testing.T, path, body string) (answer, string) {
	t.Helper()
	resp := e.post(t, t.Context(), path, body)
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return answer{resp.StatusCode, resp.Header}, string(b)
}

// counts returns requests1h and errors1h of the model on a machine, from
// GET /api/inference.
func (e *forwardEnv) counts(t *testing.T, machine, model string) (requests, errors int) {
	t.Helper()
	rec := serve(e.g, newRequest(t, http.MethodGet, "/api/inference", laptopIP))
	var l api.InferenceList
	if err := json.Unmarshal(rec.Body.Bytes(), &l); err != nil {
		t.Fatal(err)
	}
	for _, run := range l.Runners {
		for _, m := range run.Models {
			if run.DeviceName == machine && m.ID == model {
				return m.Requests1h, m.Errors1h
			}
		}
	}
	t.Fatalf("GET /api/inference has no %s on %s", model, machine)
	return 0, 0
}

func chatBody(model string, stream bool) string {
	return fmt.Sprintf(`{"model": %q, "messages": [{"role": "user", "content": %q}], "stream": %t, "temperature": 0.25}`, model, promptMarker, stream)
}

// A fakeRunner is a model runner that answers each request with answer, and
// keeps what came.
type fakeRunner struct {
	srv *httptest.Server
	mu  sync.Mutex
	got []runnerRequest
}

type runnerRequest struct {
	path, host string
	header     http.Header
	body       string
}

func newFakeRunner(t *testing.T, answer http.HandlerFunc) *fakeRunner {
	t.Helper()
	f := &fakeRunner{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.got = append(f.got, runnerRequest{r.URL.Path, r.Host, r.Header.Clone(), string(body)})
		f.mu.Unlock()
		answer(w, r)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// answerJSON is a runner's answer that isn't streamed.
func answerJSON(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Set-Cookie", "runner=1")
	_, _ = io.WriteString(w, `{"object":"chat.completion","choices":[{"message":{"content":"`+replyMarker+`"}}]}`)
}

func (f *fakeRunner) requests() []runnerRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.got)
}

func (f *fakeRunner) addr() string { return f.srv.Listener.Addr().String() }

func (f *fakeRunner) port() int {
	_, port, _ := net.SplitHostPort(f.addr())
	n, _ := strconv.Atoi(port)
	return n
}

// pipe connects c, a connection from sshd to the runner's port, to f.
func (f *fakeRunner) pipe(c net.Conn) {
	defer func() { _ = c.Close() }()
	var d net.Dialer
	up, err := d.DialContext(context.Background(), "tcp", f.addr())
	if err != nil {
		return
	}
	defer func() { _ = up.Close() }()
	go func() {
		_, _ = io.Copy(up, c)
		if tc, ok := up.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	_, _ = io.Copy(c, up)
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// Each of /v1's routes reaches a runner on Bield's own machine, one over SSH
// and one at a tailnet address, with the runner's own name of the model and
// the rest of the body as it was, and none of the caller's headers but the
// content's type. The answer comes back without the runner's cookies or
// CORS headers, and each request counts for its model.
func TestForward(t *testing.T) {
	t.Parallel()
	e := newForwardEnv(t, false)
	runners := map[string]*fakeRunner{}
	for _, machine := range []string{"bield", "laptop", "server"} {
		runners[machine] = newFakeRunner(t, answerJSON)
		e.place(t, machine, "vllm", 8000, runners[machine], "chat-"+machine)
	}
	paths := []string{"/v1/chat/completions", "/v1/completions", "/v1/embeddings"}
	for machine, f := range runners {
		for _, path := range paths {
			body := chatBody("chat-"+machine+"@"+machine, false)
			resp, got := e.postRead(t, path, body)
			if resp.StatusCode != http.StatusOK || !strings.Contains(got, replyMarker) {
				t.Errorf("%s to %s = %d %s, want the runner's answer", path, machine, resp.StatusCode, got)
			}
			if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
				t.Errorf("%s to %s has Content-Type %q, want the runner's", path, machine, ct)
			}
			for _, name := range []string{"Access-Control-Allow-Origin", "Set-Cookie"} {
				if v := resp.Header.Get(name); v != "" {
					t.Errorf("%s to %s has the runner's %s: %s", path, machine, name, v)
				}
			}
		}
		reqs := f.requests()
		if len(reqs) != len(paths) {
			t.Fatalf("the runner on %s got %d requests, want %d", machine, len(reqs), len(paths))
		}
		host := net.JoinHostPort("127.0.0.1", strconv.Itoa(f.port()))
		switch machine {
		case "laptop":
			host = "127.0.0.1:8000"
		case "server":
			host = net.JoinHostPort(serverIP.String(), "8000")
		}
		for i, req := range reqs {
			if want := strings.Replace(chatBody("chat-"+machine+"@"+machine, false), "@"+machine, "", 1); req.body != want {
				t.Errorf("the runner on %s got\n%s\nwant\n%s", machine, req.body, want)
			}
			if req.path != paths[i] || req.host != host {
				t.Errorf("the runner on %s got a request for %s at %s, want %s at %s", machine, req.path, req.host, paths[i], host)
			}
			for _, name := range []string{"Authorization", "Cookie", api.CSRFHeader} {
				if v := req.header.Get(name); v != "" {
					t.Errorf("the runner on %s got the caller's %s: %s", machine, name, v)
				}
			}
		}
		if n, errs := e.counts(t, machine, "chat-"+machine); n != len(paths) || errs != 0 {
			t.Errorf("chat-%s has %d requests and %d errors in the last hour, want %d and 0", machine, n, errs, len(paths))
		}
	}
	if logs := e.logs.String(); !strings.Contains(logs, `msg="forwarded a model request" caller=`+bob+" token=chat model=chat-laptop machine=laptop status=200 duration=") {
		t.Errorf("the log has no line for a request with its caller, model, machine, status and duration:\n%s", logs)
	}
}

// A streamed chat to each kind of runner, from its sample in
// agent/testdata/inference, comes through event by event: the runner sends
// the next one only once the caller has the one before, so an answer Bield
// held back would never finish. Docker Model Runner gets the request under
// /engines.
func TestForward_streamsEachKind(t *testing.T) {
	t.Parallel()
	e := newForwardEnv(t, false)
	dir := filepath.Join("..", "..", "agent", "testdata", "inference")
	var kinds []string
	for kind := range inference.Labels {
		if _, err := os.Stat(filepath.Join(dir, kind, "chat.sse")); err == nil {
			kinds = append(kinds, kind)
		}
	}
	slices.Sort(kinds)
	if len(kinds) < 20 {
		t.Fatalf("found streamed chat samples for %d kinds of runner, want them all", len(kinds))
	}
	for i, kind := range kinds {
		sample, err := os.ReadFile(filepath.Join(dir, kind, "chat.sse")) //nolint:gosec // G304: the repo's samples.
		if err != nil {
			t.Fatal(err)
		}
		var events []string
		for _, ev := range strings.SplitAfter(string(sample), "\n\n") {
			if ev != "" {
				events = append(events, ev)
			}
		}
		has := make(chan struct{})
		f := newFakeRunner(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			for j, ev := range events {
				_, _ = io.WriteString(w, ev)
				_ = http.NewResponseController(w).Flush()
				if j == len(events)-1 {
					return
				}
				select {
				case <-has:
				case <-r.Context().Done():
					return
				case <-time.After(10 * time.Second):
					t.Errorf("%s: the caller didn't get event %d of %d while the runner waited", kind, j+1, len(events))
					return
				}
			}
		})
		machine := []string{"bield", "laptop", "server"}[i%3]
		model := "m-" + kind
		e.place(t, machine, kind, 20000+i, f, model)

		resp := e.post(t, t.Context(), "/v1/chat/completions", chatBody(model, true))
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
			t.Fatalf("%s on %s: a streamed chat = %d %s", kind, machine, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
		for j, ev := range events {
			got := make([]byte, len(ev))
			if _, err := io.ReadFull(resp.Body, got); err != nil {
				t.Fatalf("%s on %s: event %d: %v", kind, machine, j+1, err)
			}
			if string(got) != ev {
				t.Fatalf("%s on %s: event %d = %q, want %q", kind, machine, j+1, got, ev)
			}
			if j < len(events)-1 {
				has <- struct{}{}
			}
		}
		if rest, _ := io.ReadAll(resp.Body); len(rest) > 0 {
			t.Errorf("%s on %s: the stream went on with %q", kind, machine, rest)
		}
		_ = resp.Body.Close()
		want := "/v1/chat/completions"
		if kind == "docker-model-runner" {
			want = "/engines/v1/chat/completions"
		}
		if reqs := f.requests(); len(reqs) != 1 || reqs[0].path != want {
			t.Errorf("%s on %s got %+v, want one request for %s", kind, machine, reqs, want)
		}
	}
}

// The model in a body is swapped for the runner's own name, and nothing else
// changes, not even the spaces. A body that isn't one JSON object naming one
// model is refused.
func TestForward_body(t *testing.T) {
	t.Parallel()
	e := newForwardEnv(t, false)
	f := newFakeRunner(t, answerJSON)
	e.place(t, "bield", "ollama", 0, f, "rw")
	for _, tt := range []struct {
		body, want string
	}{
		{
			`{ "model" : "rw@bield" ,"messages":[{"role":"user","content":"model: rw@bield"}], "options": {"model": "rw@bield"} }`,
			`{ "model" : "rw" ,"messages":[{"role":"user","content":"model: rw@bield"}], "options": {"model": "rw@bield"} }`,
		},
		{`{"stream":false,"model":"rw\u0040bield"}`, `{"stream":false,"model":"rw"}`},
		{"{\"model\":\"rw\"}\n", "{\"model\":\"rw\"}\n"},
		{`[{"model":"rw"}]`, ""},
		{`{"model":1}`, ""},
		{`{"model":"rw","model":"rw"}`, ""},
		{`{"model":"rw"} {}`, ""},
		{`{"messages":[]}`, ""},
		{`{"model":""}`, ""},
		{`{"model":"rw"`, ""},
		{`model=rw`, ""},
	} {
		before := len(f.requests())
		resp, got := e.postRead(t, "/v1/chat/completions", tt.body)
		reqs := f.requests()
		switch {
		case tt.want == "" && resp.StatusCode != http.StatusBadRequest:
			t.Errorf("%s = %d %s, want 400", tt.body, resp.StatusCode, got)
		case tt.want == "" && len(reqs) != before:
			t.Errorf("%s reached the runner", tt.body)
		case tt.want != "" && (len(reqs) != before+1 || reqs[before].body != tt.want):
			t.Errorf("%s = %d; the runner got %+v, want %s", tt.body, resp.StatusCode, reqs[before:], tt.want)
		}
	}

	// Up to 16 MiB.
	pad := func(n int) string {
		const head, tail = `{"model":"nothing","pad":"`, `"}`
		return head + strings.Repeat("a", n-len(head)-len(tail)) + tail
	}
	if resp, got := e.postRead(t, "/v1/chat/completions", pad(16<<20)); resp.StatusCode != http.StatusNotFound || !strings.Contains(got, "model_not_found") {
		t.Errorf("16 MiB = %d %s, want 404 for the model", resp.StatusCode, got)
	}
	if resp, got := e.postRead(t, "/v1/chat/completions", pad(16<<20+1)); resp.StatusCode != http.StatusRequestEntityTooLarge || !strings.Contains(got, `"error"`) {
		t.Errorf("16 MiB and a byte = %d %s, want 413 in OpenAI's shape", resp.StatusCode, got)
	}
}

// A runner that can't be reached gets a second try, once, on another machine
// with the model, and a 502 that names the runner and its machine if that
// fails too. An answer from a runner, an error too, is the answer.
func TestForward_unreachable(t *testing.T) {
	t.Parallel()
	e := newForwardEnv(t, false)
	hub := newFakeRunner(t, answerJSON)
	failing := newFakeRunner(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":{"message":"out of memory"}}`, http.StatusInternalServerError)
	})
	e.place(t, "bield", "ollama", 0, hub, "shared-a=available", "shared-b=available", "flaky=available")
	// Nothing listens on the laptop's 11434 or the server's 8000, and the
	// models are loaded there, so Bield tries them first.
	e.place(t, "laptop", "ollama", 11434, nil, "shared-a", "shared-b")
	e.place(t, "server", "vllm", 8000, nil, "shared-b")
	e.place(t, "laptop", "lmstudio", 1234, failing, "flaky")

	if resp, got := e.postRead(t, "/v1/chat/completions", chatBody("shared-a", false)); resp.StatusCode != http.StatusOK {
		t.Errorf("shared-a, on the laptop that can't be reached and on Bield's machine = %d %s, want 200", resp.StatusCode, got)
	}
	if n := len(hub.requests()); n != 1 {
		t.Errorf("Bield's machine got %d requests, want the second try", n)
	}
	if n, errs := e.counts(t, "laptop", "shared-a"); n != 1 || errs != 1 {
		t.Errorf("shared-a on the laptop has %d requests and %d errors, want 1 and 1", n, errs)
	}

	resp, got := e.postRead(t, "/v1/chat/completions", chatBody("shared-b", false))
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(got, "vLLM on server") {
		t.Errorf("shared-b, which can't be reached on two machines = %d %s, want 502 naming the runner and machine", resp.StatusCode, got)
	}
	if n := len(hub.requests()); n != 1 {
		t.Errorf("Bield's machine got a third try at shared-b")
	}

	if resp, got := e.postRead(t, "/v1/chat/completions", chatBody("flaky", false)); resp.StatusCode != http.StatusInternalServerError || !strings.Contains(got, "out of memory") {
		t.Errorf("flaky, whose runner fails = %d %s, want its answer", resp.StatusCode, got)
	}
	if n := len(hub.requests()); n != 1 {
		t.Errorf("Bield's machine got a second try at flaky, which its runner answered")
	}
	if n, errs := e.counts(t, "laptop", "flaky"); n != 1 || errs != 1 {
		t.Errorf("flaky on the laptop has %d requests and %d errors, want 1 and 1", n, errs)
	}

	if resp, got := e.postRead(t, "/v1/chat/completions", chatBody("shared-a@laptop", false)); resp.StatusCode != http.StatusBadGateway || !strings.Contains(got, "Ollama on laptop") {
		t.Errorf("shared-a@laptop = %d %s, want 502 naming the runner and machine", resp.StatusCode, got)
	}
}

// A model Bield sees but can't reach says why, and one it doesn't see says
// so, in OpenAI's shape.
func TestForward_notServed(t *testing.T) {
	t.Parallel()
	e := newForwardEnv(t, false)
	e.place(t, "tablet", "llama-server", 8080, nil, "far")
	resp, got := e.postRead(t, "/v1/chat/completions", chatBody("far", false))
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(got, "not served: set up SSH for tablet") {
		t.Errorf("a model on a machine without SSH = %d %s, want 503 saying to set up SSH", resp.StatusCode, got)
	}
	resp, got = e.postRead(t, "/v1/chat/completions", chatBody("nowhere", false))
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(got, `"code":"model_not_found"`) {
		t.Errorf("a model no machine has = %d %s, want 404 model_not_found", resp.StatusCode, got)
	}
}

// A runner has at most 32 requests in flight, and the hub 128, and a request
// beyond that is told to come back in 5 seconds.
func TestForward_tooMany(t *testing.T) {
	t.Parallel()
	e := newForwardEnv(t, false)
	f := newFakeRunner(t, answerJSON)
	e.place(t, "bield", "ollama", 0, f, "busy")
	r := newRequest(t, http.MethodGet, "/v1/models", phoneIP)
	var dones []func()
	for range 32 {
		dones = append(dones, e.g.Begin(r, "busy"))
	}
	resp, got := e.postRead(t, "/v1/chat/completions", chatBody("busy", false))
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "5" || !strings.Contains(got, `"error"`) {
		t.Errorf("a 33rd request to a runner = %d, Retry-After %q, %s; want 429 and 5", resp.StatusCode, resp.Header.Get("Retry-After"), got)
	}
	dones[0]()
	if resp, _ := e.postRead(t, "/v1/chat/completions", chatBody("busy", false)); resp.StatusCode != http.StatusOK {
		t.Errorf("a 32nd request to a runner = %d, want 200", resp.StatusCode)
	}
	for _, done := range dones[1:] {
		done()
	}

	done := e.g.Busy(128)
	if resp, _ := e.postRead(t, "/v1/chat/completions", chatBody("busy", false)); resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "5" {
		t.Errorf("a 129th request on the hub = %d, want 429", resp.StatusCode)
	}
	done()
	if n := len(f.requests()); n != 1 {
		t.Errorf("the runner got %d requests, want 1", n)
	}
}

// A runner that sends nothing for the idle time loses the request: before
// it answered, Bield answers 504; midway, the stream ends. Either way, the
// runner's request is canceled and counts as an error. Each part of an
// answer starts the time again.
func TestForward_idle(t *testing.T) {
	t.Parallel()
	e := newForwardEnv(t, false)
	e.g.SetIdle(300 * time.Millisecond)
	canceled := make(chan string, 2)
	hold := func(r *http.Request) {
		select {
		case <-r.Context().Done():
			canceled <- "canceled"
		case <-time.After(10 * time.Second):
			canceled <- "not canceled"
		}
	}
	silent := newFakeRunner(t, func(_ http.ResponseWriter, r *http.Request) { hold(r) })
	stalls := newFakeRunner(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {}\n\n")
		_ = http.NewResponseController(w).Flush()
		hold(r)
	})
	e.place(t, "laptop", "ollama", 11434, silent, "silent")
	e.place(t, "laptop", "vllm", 8000, stalls, "stalls")

	resp, got := e.postRead(t, "/v1/chat/completions", chatBody("silent", false))
	if resp.StatusCode != http.StatusGatewayTimeout || !strings.Contains(got, "Ollama on laptop sent nothing") {
		t.Errorf("a runner that sends nothing = %d %s, want 504", resp.StatusCode, got)
	}
	if got := <-canceled; got != "canceled" {
		t.Errorf("the silent runner's request was %s", got)
	}
	resp, got = e.postRead(t, "/v1/chat/completions", chatBody("stalls", true))
	if resp.StatusCode != http.StatusOK || got != "data: {}\n\n" {
		t.Errorf("a stream that stalls = %d %q, want what came before", resp.StatusCode, got)
	}
	if got := <-canceled; got != "canceled" {
		t.Errorf("the stalled runner's request was %s", got)
	}
	for _, model := range []string{"silent", "stalls"} {
		if n, errs := e.counts(t, "laptop", model); n != 1 || errs != 1 {
			t.Errorf("%s has %d requests and %d errors, want 1 and 1", model, n, errs)
		}
	}

	// A stream that takes longer than the idle time, but is never idle that
	// long, comes through whole.
	slow := newFakeRunner(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for range 8 {
			_, _ = io.WriteString(w, "data: {}\n\n")
			_ = http.NewResponseController(w).Flush()
			time.Sleep(100 * time.Millisecond)
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	})
	e.place(t, "laptop", "lmstudio", 1234, slow, "slow")
	resp, got = e.postRead(t, "/v1/chat/completions", chatBody("slow", true))
	if want := strings.Repeat("data: {}\n\n", 8) + "data: [DONE]\n\n"; resp.StatusCode != http.StatusOK || got != want {
		t.Errorf("a slow stream = %d %q, want it whole", resp.StatusCode, got)
	}
	if n, errs := e.counts(t, "laptop", "slow"); n != 1 || errs != 0 {
		t.Errorf("slow has %d requests and %d errors, want 1 and 0", n, errs)
	}
}

// A caller who goes away cancels the runner's request.
func TestForward_callerGoes(t *testing.T) {
	t.Parallel()
	e := newForwardEnv(t, false)
	canceled := make(chan bool, 1)
	f := newFakeRunner(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {}\n\n")
		_ = http.NewResponseController(w).Flush()
		select {
		case <-r.Context().Done():
			canceled <- true
		case <-time.After(10 * time.Second):
			canceled <- false
		}
	})
	e.place(t, "laptop", "ollama", 11434, f, "long")
	ctx, cancel := context.WithCancel(t.Context())
	resp := e.post(t, ctx, "/v1/chat/completions", chatBody("long", true))
	defer func() { _ = resp.Body.Close() }()
	if line, err := bufio.NewReader(resp.Body).ReadString('\n'); err != nil || line != "data: {}\n" {
		t.Fatalf("the stream began with %q, %v", line, err)
	}
	cancel()
	if !<-canceled {
		t.Error("the runner's request went on after the caller went away")
	}
}

// An API token may POST to /v1 without the X-Bield header, since OpenAI's
// clients don't send it, and is the caller then. Without one, a person needs
// the header, as for any request that changes things, so a page on another
// site can't send a model a prompt as them. Viewers may POST to /v1, and
// get a 404 for a path it doesn't have.
func TestForward_auth(t *testing.T) {
	t.Parallel()
	e := newForwardEnv(t, false)
	f := newFakeRunner(t, answerJSON)
	e.place(t, "bield", "ollama", 0, f, "auth")
	revoked := newToken(t, e.st, "old", store.Viewer, bob)
	toks, err := e.st.Tokens(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, tok := range toks {
		if tok.Name == "old" {
			if _, err := e.st.RevokeToken(t.Context(), tok.ID, alice, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
	}
	body := chatBody("auth", false)
	for _, tt := range []struct {
		name, method, path string
		from               string
		auth               string
		csrf               bool
		want               int
	}{
		{"a viewer token", http.MethodPost, "/v1/chat/completions", "stranger", e.token, false, http.StatusOK},
		{"a viewer token from bob's phone", http.MethodPost, "/v1/embeddings", "phone", e.token, false, http.StatusOK},
		{"bob, a viewer, with the header", http.MethodPost, "/v1/chat/completions", "phone", "", true, http.StatusOK},
		{"bob, a viewer, without it", http.MethodPost, "/v1/chat/completions", "phone", "", false, http.StatusUnauthorized},
		{"alice, an admin, without it", http.MethodPost, "/v1/completions", "laptop", "", false, http.StatusUnauthorized},
		{"carol, who has no role, with it", http.MethodPost, "/v1/chat/completions", "tablet", "", true, http.StatusForbidden},
		{"a stranger with it", http.MethodPost, "/v1/chat/completions", "stranger", "", true, http.StatusUnauthorized},
		{"another API's key", http.MethodPost, "/v1/chat/completions", "phone", "sk-not-bields", false, http.StatusUnauthorized},
		{"a revoked token", http.MethodPost, "/v1/chat/completions", "phone", revoked, false, http.StatusUnauthorized},
		{"a viewer token to a path /v1 doesn't have", http.MethodPost, "/v1/responses", "stranger", e.token, false, http.StatusNotFound},
		{"bob to a path /v1 doesn't have", http.MethodPost, "/v1/responses", "phone", "", true, http.StatusNotFound},
		{"bob's PUT to a path /v1 doesn't have", http.MethodPut, "/v1/responses", "phone", "", true, http.StatusNotFound},
		{"a token's PUT without the header", http.MethodPut, "/v1/chat/completions", "stranger", e.token, false, http.StatusForbidden},
		{"a token's POST to /api without the header", http.MethodPost, "/api/nope", "stranger", e.token, false, http.StatusForbidden},
	} {
		from := map[string]string{"stranger": strangerIP.String(), "phone": phoneIP.String(), "laptop": laptopIP.String(), "tablet": tabletIP.String()}[tt.from]
		req := httptest.NewRequestWithContext(t.Context(), tt.method, tt.path, strings.NewReader(body))
		req.Host, req.RemoteAddr = bieldHost, from+":40000"
		if tt.auth != "" {
			req.Header.Set("Authorization", "Bearer "+tt.auth)
		}
		if tt.csrf {
			req.Header.Set(api.CSRFHeader, "1")
		}
		before := len(f.requests())
		rec := serve(e.g, req)
		if rec.Code != tt.want {
			t.Errorf("%s: %s %s = %d %s, want %d", tt.name, tt.method, tt.path, rec.Code, rec.Body, tt.want)
		}
		if reached := len(f.requests()) > before; reached != (tt.want == http.StatusOK) {
			t.Errorf("%s: reached the runner %v, want %v", tt.name, reached, tt.want == http.StatusOK)
		}
		if tt.want == http.StatusUnauthorized && !strings.HasPrefix(rec.Header().Get("WWW-Authenticate"), "Bearer") {
			t.Errorf("%s: a 401 without WWW-Authenticate: Bearer", tt.name)
		}
		if strings.HasPrefix(tt.path, "/v1/") && tt.want != http.StatusOK && !strings.Contains(rec.Body.String(), `"error":{`) {
			t.Errorf("%s: %s, want an error in OpenAI's shape", tt.name, rec.Body)
		}
	}
}

// A demo has no models to run, so /v1 answers a chat with a reply that says
// so, streamed or not, without reaching a runner.
func TestForward_demo(t *testing.T) {
	t.Parallel()
	e := newForwardEnv(t, true)
	e.place(t, "laptop", "ollama", 11434, nil, "demo-model")
	type reply struct {
		Choices []struct {
			Message struct{ Content string } `json:"message"`
			Delta   struct{ Content string } `json:"delta"`
			Text    string                   `json:"text"`
		} `json:"choices"`
	}
	text := func(r reply) string {
		var b strings.Builder
		for _, c := range r.Choices {
			b.WriteString(c.Message.Content + c.Delta.Content + c.Text)
		}
		return b.String()
	}
	for _, path := range []string{"/v1/chat/completions", "/v1/completions"} {
		resp, got := e.postRead(t, path, chatBody("demo-model", false))
		var r reply
		if err := json.Unmarshal([]byte(got), &r); resp.StatusCode != http.StatusOK || err != nil || !strings.Contains(text(r), "Bield's demo") {
			t.Errorf("%s in a demo = %d %s, want a reply that says it's a demo", path, resp.StatusCode, got)
		}

		resp, got = e.postRead(t, path, chatBody("demo-model", true))
		var all strings.Builder
		events := strings.Split(strings.TrimSuffix(got, "\n\n"), "\n\n")
		for _, ev := range events[:len(events)-1] {
			var r reply
			if err := json.Unmarshal([]byte(strings.TrimPrefix(ev, "data: ")), &r); err != nil {
				t.Fatalf("%s streamed in a demo: %q: %v", path, ev, err)
			}
			all.WriteString(text(r))
		}
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" ||
			len(events) < 3 || events[len(events)-1] != "data: [DONE]" || !strings.Contains(all.String(), "Bield's demo") {
			t.Errorf("%s streamed in a demo = %d %s, want events that say it's a demo", path, resp.StatusCode, got)
		}
	}
	if resp, got := e.postRead(t, "/v1/embeddings", chatBody("demo-model", false)); resp.StatusCode != http.StatusBadRequest || !strings.Contains(got, "demo") {
		t.Errorf("embeddings in a demo = %d %s, want 400 saying it's a demo", resp.StatusCode, got)
	}
	if dialed := e.sshd.Dialed(); len(dialed) > 0 {
		t.Errorf("a demo dialed %v", dialed)
	}
}

// Saving another setting, or inference.find as it was, leaves every
// machine's runners as they were: /v1 still lists the model and still
// reaches its runner.
func TestForward_otherSettings(t *testing.T) {
	t.Parallel()
	e := newForwardEnv(t, false)
	f := newFakeRunner(t, answerJSON)
	e.place(t, "laptop", "ollama", 11434, f, "kept")
	for _, body := range []string{
		`{"general": {"name": "Home lab"}}`,
		`{"rules": {"cpu": false}}`,
		`{"inference": {"find": true}}`,
	} {
		patchSettings(t, e.g, body)
		rec := serve(e.g, newRequest(t, http.MethodGet, "/v1/models", phoneIP))
		if !strings.Contains(rec.Body.String(), `"id":"kept"`) {
			t.Errorf("after PATCH %s, GET /v1/models = %d %s, want kept", body, rec.Code, rec.Body)
		}
		if resp, got := e.postRead(t, "/v1/chat/completions", chatBody("kept", false)); resp.StatusCode != http.StatusOK {
			t.Errorf("after PATCH %s, a chat with kept = %d %s, want 200", body, resp.StatusCode, got)
		}
	}
	if n := len(f.requests()); n != 3 {
		t.Errorf("the runner got %d requests, want 3", n)
	}
}
