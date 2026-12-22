// SPDX-License-Identifier: MIT

package agent_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// A psMachine is the made-up Windows machine of testdata/windows.ps1 with the listening sockets
// and the processes agent.ps1 finds model runners from. It runs on Windows too, where the fake
// takes the place of Get-NetTCPConnection and CIM.
type psMachine struct {
	pwsh, root    string
	listen, procs strings.Builder
	usual         []string
}

func newPSMachine(t *testing.T) *psMachine {
	t.Helper()
	return &psMachine{pwsh: powerShell(t), root: t.TempDir()}
}

// add adds a listening socket, as Get-NetTCPConnection gives its address, with its process when
// proc has one: "name pid ppid command line", with _ for a space in the name, which gets .exe.
func (m *psMachine) add(addr string, port int, proc string) {
	pid := "0"
	if f := strings.SplitN(proc, " ", 4); len(f) == 4 {
		pid = f[1]
		fmt.Fprintf(&m.procs, "%s\t%s\t%s.exe\t%s\n", f[1], f[2], strings.ReplaceAll(f[0], "_", " "), f[3])
	}
	fmt.Fprintf(&m.listen, "%s %d %s\n", addr, port, pid)
}

// setListen replaces the listening sockets the fake gives from now on.
func (m *psMachine) setListen(t *testing.T, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(m.root, "listen.txt"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// env writes the machine's files and returns what agent.ps1 runs with on it.
func (m *psMachine) env(t *testing.T, extra ...string) []string {
	t.Helper()
	m.setListen(t, m.listen.String())
	if err := os.WriteFile(filepath.Join(m.root, "procs.txt"), []byte(m.procs.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return append([]string{
		"BIELD_TEST_LISTEN=" + filepath.Join(m.root, "listen.txt"), "BIELD_TEST_PROCS=" + filepath.Join(m.root, "procs.txt"),
		"BIELD_TEST_CALLS=" + filepath.Join(m.root, "calls.txt"), "INFERENCE_PORTS=" + strings.Join(m.usual, " "),
		"VLLM_API_KEY=sk-test", "OPENAI_API_KEY=sk-test",
	}, extra...)
}

// calls is how many times the finder listed the listening sockets.
func (m *psMachine) calls() int {
	b, _ := os.ReadFile(filepath.Join(m.root, "calls.txt"))
	return strings.Count(string(b), "\n")
}

func (m *psMachine) print(t *testing.T) (inferenceReport, string) {
	t.Helper()
	out, stderr, code := runPowerShell(t.Context(), t, m.pwsh, true, m.env(t), "-InferencePrint")
	if code != 0 {
		t.Fatalf("agent.ps1 -InferencePrint = %d: %s\n%s", code, out, stderr)
	}
	return checkReport(t, "agent.ps1 -InferencePrint", string(out), stderr), string(out)
}

// loop runs agent.ps1 as its service does, with a heartbeat every second or so and a round of
// finding at most every second, until the test ends.
func (m *psMachine) loop(t *testing.T, url string, extra ...string) {
	t.Helper()
	cmd := powerShellCmd(t.Context(), m.pwsh, true, m.env(t, append(extra, "SERVER_URL="+url, "SECRET=not-a-real-secret", "INTERVAL=1", "INFERENCE_INTERVAL=1")...))
	var mu sync.Mutex
	var stderr strings.Builder
	cmd.Stderr = writerFunc(func(b []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return stderr.Write(b)
	})
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if t.Failed() {
			mu.Lock()
			defer mu.Unlock()
			t.Logf("agent.ps1 wrote:\n%s", stderr.String())
		}
	})
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

// psRunnerMachine is a psMachine with one runner listening on a usual port.
func psRunnerMachine(t *testing.T) (*psMachine, *countedRunner) {
	t.Helper()
	m := newPSMachine(t)
	r := newCountedRunner(t, `{"id":"qwen3","owned_by":"someone"}`)
	m.usual = []string{strconv.Itoa(r.port)}
	m.add("127.0.0.1", r.port, "")
	return m, r
}

// beatOf is the inference field of a heartbeat, or nil if it has none.
func beatOf(t *testing.T, b []byte) *inferenceBeat {
	t.Helper()
	var hb struct {
		Inference *inferenceBeat `json:"inference"`
	}
	if err := json.Unmarshal(b, &hb); err != nil {
		t.Fatalf("heartbeat %q: %v", b, err)
	}
	return hb.Inference
}

// Each runner of find.txt, against find.golden.json, as agent.sh finds it, less what Windows
// doesn't have: systemd units and Docker containers. A few go in each run, since PowerShell is
// slow to start, but not more than the 20 a report has room for.
func TestPowerShellInferenceKinds(t *testing.T) {
	t.Parallel()
	all := readFakeRunners(t)
	got := map[string]any{}
	for start := 0; start < len(all); start += 15 {
		m := newPSMachine(t)
		byPort := map[int]string{}
		for _, r := range all[start:min(start+15, len(all))] {
			port := r.serve(t)
			byPort[port] = r.name
			m.usual = append(m.usual, strconv.Itoa(port))
			m.add("0.0.0.0", port, r.proc)
		}
		rep, out := m.print(t)
		for _, r := range rep.Runners {
			name := byPort[r.Port]
			if name == "" || strings.HasPrefix(name, "skip-") || got[name] != nil {
				t.Errorf("a runner on %d, which is %q:\n%s", r.Port, name, out)
				continue
			}
			r.Port = 0
			got[name] = r
		}
	}
	raw, err := os.ReadFile(filepath.Join(inferenceData, "find.golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]map[string]any
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	for _, r := range want {
		delete(r, "unit")
		delete(r, "unitUser")
		delete(r, "container")
	}
	pretty, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	var have map[string]map[string]any
	if err := json.Unmarshal(pretty, &have); err != nil {
		t.Fatal(err)
	}
	for name, w := range want {
		if !reflect.DeepEqual(have[name], w) {
			t.Errorf("%s:\ngot  %v\nwant %v", name, have[name], w)
		}
	}
	for name := range have {
		if want[name] == nil {
			t.Errorf("%s isn't in find.golden.json", name)
		}
	}
}

// Which sockets are probed, as in TestInference_candidates, with Windows command lines that name
// a home folder and a key, which the report leaves out.
func TestPowerShellInferenceCandidates(t *testing.T) {
	t.Parallel()
	m := newPSMachine(t)
	openai := &fakeRunner{name: "openai", routes: map[string]fakeRoute{
		"/v1/models": {200, `{"object":"list","data":[{"id":"m","owned_by":"someone"}]}`},
	}}
	port := func() int { return openai.serve(t) }
	usual, hidden, runner, helper, other, lan, v6 := port(), port(), port(), port(), port(), port(), port()
	closed := httptest.NewServer(http.NotFoundHandler())
	dead := portOf(closed.Listener.Addr())
	closed.Close()
	for _, p := range []int{usual, hidden, lan, v6, dead} {
		m.usual = append(m.usual, strconv.Itoa(p))
	}
	home := `C:\Users\alice\AppData\Local\Programs`
	m.add("127.0.0.1", usual, `python 201 1 "`+home+`\Python\Python313\python.exe" serve.py --api-key sk-test`)
	m.add("::1", usual, "")
	m.add("0.0.0.0", hidden, "")
	m.add("127.0.0.1", runner, `ollama 202 1 "`+home+`\Ollama\ollama.exe" serve --api-key=sk-test`)
	m.add("127.0.0.1", helper, `llama-server 203 202 "`+home+`\Ollama\lib\ollama\llama-server.exe" --port 40001`)
	m.add("127.0.0.1", other, `python 204 1 "`+home+`\Python\Python313\python.exe" -m http.server`)
	m.add("192.168.1.5", lan, "")
	// Only on IPv6, so probed on ::1, where the fake isn't.
	m.add("::", v6, "")
	m.add("127.0.0.1", dead, "")
	rep, out := m.print(t)
	want := map[int]string{usual: "loopback 201 python", hidden: "all 0 ", runner: "loopback 202 ollama"}
	gotPorts := map[int]string{}
	for _, r := range rep.Runners {
		gotPorts[r.Port] = fmt.Sprintf("%s %d %s", r.Bind, r.PID, r.Process)
	}
	if !reflect.DeepEqual(gotPorts, want) {
		t.Errorf("runners = %v, want %v\n%s", gotPorts, want, out)
	}
	for _, s := range []string{"alice", "Users", "AppData", `\`, "serve"} {
		if strings.Contains(out, s) {
			t.Errorf("the report has %q in it:\n%s", s, out)
		}
	}
	if m.calls() != 1 {
		t.Errorf("the sockets were listed %d times, want once", m.calls())
	}
}

// At most 30 sockets are probed and 20 runners reported, with 200 models each, as in
// TestInference_limits and TestInference_modelsLeftOut.
func TestPowerShellInferenceLimits(t *testing.T) {
	t.Parallel()
	m := newPSMachine(t)
	var list strings.Builder
	for i := range 205 {
		fmt.Fprintf(&list, `%s{"id":"m%d","owned_by":"someone"}`, map[bool]string{true: ",", false: ""}[i > 0], i)
	}
	big := &fakeRunner{name: "big", routes: map[string]fakeRoute{"/v1/models": {200, `{"data":[` + list.String() + `]}`}}}
	for range 32 {
		p := big.serve(t)
		m.usual = append(m.usual, strconv.Itoa(p))
		m.add("127.0.0.1", p, "")
	}
	rep, out := m.print(t)
	if len(rep.Runners) != 20 || rep.LeftOut != 10+20*5 {
		t.Fatalf("%d runners and %d left out, want 20 and %d:\n%.500s", len(rep.Runners), rep.LeftOut, 10+20*5, out)
	}
	for _, r := range rep.Runners {
		if len(r.Models) != 200 || r.Models[199].ID != "m199" {
			t.Errorf("port %d has %d models, want the first 200", r.Port, len(r.Models))
		}
	}

	m = newPSMachine(t)
	models := []string{`{"id":"m0","owned_by":"someone"}`, `{"id":"bad\u0001","owned_by":"someone"}`}
	for i := range 250 {
		models = append(models, fmt.Sprintf(`{"id":"m%d","owned_by":"someone"}`, i))
	}
	p := (&fakeRunner{name: "big", routes: map[string]fakeRoute{"/v1/models": {200, `{"data":[` + strings.Join(models, ",") + `]}`}}}).serve(t)
	m.usual = []string{strconv.Itoa(p)}
	m.add("127.0.0.1", p, "")
	rep, out = m.print(t)
	if len(rep.Runners) != 1 || len(rep.Runners[0].Models) != 200 || rep.LeftOut != 50 {
		t.Fatalf("want 1 runner with 200 models and 50 left out:\n%.500s", out)
	}
	if got := rep.Runners[0].Models[199].ID; got != "m199" {
		t.Errorf("the last model = %q, want m199", got)
	}
}

// The loop of agent.ps1 with the hub turning finding on and off, as TestInference_heartbeat does
// for agent.sh: nothing is probed or sent while it's off, and while it's on the report is what
// -InferencePrint prints, the heartbeats carry its hash, and it goes again only when it changes
// or the hub asks.
func TestPowerShellInferenceHeartbeat(t *testing.T) {
	t.Parallel()
	m, runner := psRunnerMachine(t)
	_, printed := m.print(t)
	// What -InferencePrint asked.
	runner.got.Store(0)
	if err := os.Remove(filepath.Join(m.root, "calls.txt")); err != nil {
		t.Fatal(err)
	}
	hub, url := newInferenceHub(t)
	m.loop(t, url)
	heartbeats := func() int { n, _ := hub.counts(); return n }
	reports := func() int { _, n := hub.counts(); return n }

	waitUntil(t, "3 heartbeats", func() bool { return heartbeats() >= 3 })
	for i := range heartbeats() {
		if beat := beatOf(t, hub.heartbeat(i)); beat != nil {
			t.Errorf("heartbeat %d with finding off carries %+v", i, beat)
		}
	}
	if n, calls := runner.got.Load(), m.calls(); n != 0 || calls != 0 {
		t.Errorf("with finding off the runner got %d requests and the sockets were listed %d times, want none", n, calls)
	}
	if n := reports(); n != 0 {
		t.Errorf("reports with finding off = %d, want 0", n)
	}

	hub.set(func(h *inferenceHub) { h.find = true })
	waitUntil(t, "a report", func() bool { return reports() == 1 })
	if string(hub.report(0)) != printed {
		t.Errorf("the report differs from what -InferencePrint prints:\n%s\n%s", hub.report(0), printed)
	}
	// The one going now may have left before the round ended.
	since := heartbeats() + 1
	waitUntil(t, "3 heartbeats with the field", func() bool { return heartbeats() >= since+3 })
	for i := since; i < heartbeats(); i++ {
		if beat := beatOf(t, hub.heartbeat(i)); beat == nil || beat.V != 1 || beat.Hash != sha(hub.report(0)) {
			t.Errorf("heartbeat %d with finding on carries %+v, want the hash of the report", i, beat)
		}
	}
	if n := reports(); n != 1 {
		t.Errorf("reports while nothing changed = %d, want 1", n)
	}

	// The hub restarted, so it has no report and asks for one.
	hub.set(func(h *inferenceHub) { h.hash = "" })
	waitUntil(t, "the report the hub asked for", func() bool { return reports() == 2 })
	if string(hub.report(1)) != string(hub.report(0)) {
		t.Errorf("the report the hub asked for differs:\n%s\n%s", hub.report(1), hub.report(0))
	}

	m.setListen(t, "")
	waitUntil(t, "the report without the runner", func() bool { return reports() == 3 })
	if !strings.Contains(string(hub.report(2)), `"runners":[]`) {
		t.Errorf("the report after the runner stopped listening still has it:\n%s", hub.report(2))
	}

	hub.set(func(h *inferenceHub) { h.find = false })
	since = heartbeats()
	waitUntil(t, "3 heartbeats with finding off again", func() bool { return heartbeats() >= since+3 })
	// The first may still carry the field: it went before the agent learned that finding is off.
	for i := since + 1; i < heartbeats(); i++ {
		if beat := beatOf(t, hub.heartbeat(i)); beat != nil {
			t.Errorf("heartbeat %d with finding off again carries %+v", i, beat)
		}
	}
	calls := m.calls()
	// INFERENCE_INTERVAL is 1 s, so an agent that kept finding would have listed the sockets by now.
	time.Sleep(3 * time.Second)
	if n := m.calls(); n != calls {
		t.Errorf("the sockets were listed %d more times with finding off", n-calls)
	}
}

// A report the hub refuses with 400 doesn't go again, even when the hub asks, until the runners
// change; until then the heartbeats carry an empty hash, as agent.sh's do.
func TestPowerShellInferenceRefused(t *testing.T) {
	t.Parallel()
	m, _ := psRunnerMachine(t)
	hub, url := newInferenceHub(t)
	hub.set(func(h *inferenceHub) { h.find, h.status = true, http.StatusBadRequest })
	m.loop(t, url)
	waitUntil(t, "a report", func() bool { _, n := hub.counts(); return n == 1 })
	hub.set(func(h *inferenceHub) { h.status = http.StatusOK })
	since, _ := hub.counts()
	// The hub has no report, so it asks for one in every answer.
	waitUntil(t, "3 more heartbeats", func() bool { n, _ := hub.counts(); return n >= since+4 })
	if _, n := hub.counts(); n != 1 {
		t.Errorf("reports after a refusal = %d, want still 1", n)
	}
	if beat := beatOf(t, hub.heartbeat(since+3)); beat == nil || beat.Hash != "" {
		t.Errorf("heartbeat after a refusal carries %+v, want an empty hash", beat)
	}

	m.setListen(t, "")
	waitUntil(t, "the report once the runners changed", func() bool { _, n := hub.counts(); return n == 2 })
	waitUntil(t, "a heartbeat with its hash", func() bool {
		n, _ := hub.counts()
		beat := beatOf(t, hub.heartbeat(n-1))
		return beat != nil && beat.Hash == sha(hub.report(1))
	})
}

// A hub older than agent 1.7.0 says nothing about runners: the heartbeat stays as it was, and
// nothing is probed or posted.
func TestPowerShellInferenceOlderHub(t *testing.T) {
	t.Parallel()
	m, runner := psRunnerMachine(t)
	hub, url := newInferenceHub(t)
	hub.set(func(h *inferenceHub) { h.older = true })
	m.loop(t, url)
	waitUntil(t, "4 heartbeats", func() bool { n, _ := hub.counts(); return n >= 4 })
	n, reports := hub.counts()
	for i := range n {
		if beat := beatOf(t, hub.heartbeat(i)); beat != nil {
			t.Errorf("heartbeat %d to an older hub carries %+v", i, beat)
		}
	}
	if got, calls := runner.got.Load(), m.calls(); got != 0 || calls != 0 || reports != 0 {
		t.Errorf("with an older hub the runner got %d requests, the sockets were listed %d times and %d reports went; want none", got, calls, reports)
	}
}

// A heartbeat answered with 401, 403 or 409 turns finding off, as in agent.sh. The loop then
// waits 5 minutes for its next heartbeat, so what shows it is that the round going on with a
// slow runner stops, and no other starts.
func TestPowerShellInferenceHeartbeatRefused(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusConflict} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()
			m, runner := psRunnerMachine(t)
			hub, url := newInferenceHub(t)
			hub.set(func(h *inferenceHub) { h.find = true })
			m.loop(t, url)
			waitUntil(t, "a report", func() bool { _, n := hub.counts(); return n == 1 })

			runner.slow.Store(true)
			hub.set(func(h *inferenceHub) { h.refuse = status })
			since, _ := hub.counts()
			waitUntil(t, "a refused heartbeat", func() bool { n, _ := hub.counts(); return n > since })
			// A request already going ends in at most 2 s.
			time.Sleep(2500 * time.Millisecond)
			got, calls := runner.got.Load(), m.calls()
			// INFERENCE_INTERVAL is 1 s, and a round takes several seconds with the runner this slow.
			time.Sleep(4 * time.Second)
			if n := runner.got.Load(); n != got {
				t.Errorf("the runner got %d more requests after HTTP %d", n-got, status)
			}
			if n := m.calls(); n != calls {
				t.Errorf("the sockets were listed %d more times after HTTP %d", n-calls, status)
			}
		})
	}
}

// Turning finding off while a round waits on a slow runner stops the round: the runner is asked
// nothing more and nothing is posted.
func TestPowerShellInferenceOffDuringSlowRound(t *testing.T) {
	t.Parallel()
	m, runner := psRunnerMachine(t)
	hub, url := newInferenceHub(t)
	hub.set(func(h *inferenceHub) { h.find = true })
	m.loop(t, url)
	waitUntil(t, "a report", func() bool { _, n := hub.counts(); return n == 1 })

	runner.slow.Store(true)
	got := runner.got.Load()
	waitUntil(t, "a slow request", func() bool { return runner.got.Load() > got })
	hub.set(func(h *inferenceHub) { h.find = false })
	since, _ := hub.counts()
	waitUntil(t, "a heartbeat with finding off", func() bool { n, _ := hub.counts(); return n > since })
	// The loop stops the round right after that heartbeat, and a request already going ends in
	// at most 2 s.
	time.Sleep(2500 * time.Millisecond)
	got = runner.got.Load()
	_, reports := hub.counts()
	time.Sleep(6 * time.Second)
	if n := runner.got.Load(); n != got {
		t.Errorf("the runner got %d more requests after finding went off", n-got)
	}
	if _, n := hub.counts(); n != reports {
		t.Errorf("%d reports went after finding went off", n-reports)
	}
}

// Model IDs that are paths are cut to the file or folder name, as TestInference_modelPaths has
// it, and on Windows also those that start with a drive letter or have a backslash, so no user
// name or folder is sent. An ID with any other escape is left out.
func TestPowerShellInferenceModelPaths(t *testing.T) {
	t.Parallel()
	m := newPSMachine(t)
	ids := map[string]string{
		"/srv/models/a.gguf":                 "a.gguf",
		"models/7B/llama.gguf":               "llama.gguf",
		"../w/x.gguf":                        "x.gguf",
		"./y.bin":                            "y.bin",
		"~/models/z.safetensors":             "z.safetensors",
		"~":                                  "",
		"dir/q.llamafile":                    "q.llamafile",
		"weights/W.GGUF":                     "W.GGUF",
		"Qwen/Qwen3-8B":                      "Qwen/Qwen3-8B",
		"TheBloke/Mistral-7B-GGUF":           "TheBloke/Mistral-7B-GGUF",
		"llama3.2:3b":                        "llama3.2:3b",
		`C:\Users\alice\models\win.gguf`:     "win.gguf",
		`.\models\dot.gguf`:                  "dot.gguf",
		`..\up\up.bin`:                       "up.bin",
		`\\nas\alice\share.safetensors`:      "share.safetensors",
		`D:\llm\Mistral-7B`:                  "Mistral-7B",
		`mine\phi-4`:                         "phi-4",
		"C:/Users/alice/models/Qwen3-8B":     "Qwen3-8B",
		"e:/alice/Llama-3.1-8B-Instruct.BIN": "Llama-3.1-8B-Instruct.BIN",
		`C:\Users\alice\models\`:             "",
		`quote"d`:                            "",
	}
	var list []string
	for id := range ids {
		b, err := json.Marshal(id)
		if err != nil {
			t.Fatal(err)
		}
		list = append(list, `{"id":`+string(b)+`,"owned_by":"someone"}`)
	}
	p := (&fakeRunner{name: "paths", routes: map[string]fakeRoute{"/v1/models": {200, `{"data":[` + strings.Join(list, ",") + `]}`}}}).serve(t)
	m.usual = []string{strconv.Itoa(p)}
	m.add("127.0.0.1", p, "")
	rep, out := m.print(t)
	if len(rep.Runners) != 1 {
		t.Fatalf("want one runner:\n%s", out)
	}
	got := map[string]bool{}
	for _, md := range rep.Runners[0].Models {
		got[md.ID] = true
	}
	want := map[string]bool{}
	for _, id := range ids {
		if id != "" {
			want[id] = true
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("models = %v, want %v", got, want)
	}
	for _, leak := range []string{"alice", "Users", `\`, "C:", "e:", "/srv", "models/", "../", "./", "~", "weights/", "dir/", "nas", "llm", "mine"} {
		if strings.Contains(out, leak) {
			t.Errorf("the report has %q in it:\n%s", leak, out)
		}
	}
}
