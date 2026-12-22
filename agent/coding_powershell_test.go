// SPDX-License-Identifier: MIT

package agent_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/manasseh-fikadu/bield/agent"
	"github.com/manasseh-fikadu/bield/internal/threads"
)

// Both agents must agree with the same hand-checked examples, including forked sessions,
// copied replies, advisors, quota limits and interrupted requests.
func TestPowerShellSessions(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"claude", "claude-copies", "codex"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := []string{"BIELD_SESSION_HOMES=" + fixture(t, name), "SESSIONS_DAYS=36500"}
			out, stderr, code := runPowerShell(t.Context(), t, powerShell(t), true, env, "-SessionsPrint")
			if code != 0 || stderr != "" {
				t.Fatalf("-SessionsPrint = %d: %s", code, stderr)
			}
			checkGolden(t, name, string(out))
		})
	}
}

func TestPowerShellSessionHomes(t *testing.T) {
	t.Parallel()
	a, b := t.TempDir(), filepath.Join(t.TempDir(), "Demo User")
	writeFile(t, claudeFile(a), claudeLine("one", "model", "2026-11-06T21:00:00Z", 11, 0, 0, 1))
	writeFile(t, claudeFile(b), claudeLine("two", "model", "2026-11-06T21:00:00Z", 13, 0, 0, 1))
	env := []string{"BIELD_SESSION_HOMES=" + a + "; relative-profile; " + b + " ;", "SESSIONS_DAYS=36500"}
	out, stderr, code := runPowerShell(t.Context(), t, powerShell(t), true, env, "-SessionsPrint")
	if code != 0 || strings.Count(stderr, "BIELD_SESSION_HOMES") != 1 || strings.Contains(stderr, "relative-profile") {
		t.Fatalf("want one warning without the path, got %d: %s", code, stderr)
	}
	if p := parsePayload(t, out); len(p.Usage) != 1 || p.Usage[0].In != 24 {
		t.Fatalf("want both profiles: %s", out)
	}
}

// The framework serializer defaults to 2 MiB. Keep the reader's 8 MiB line limit,
// and make sure neither a broken line nor an oversized one hides the next record.
func TestPowerShellSessionLineLimit(t *testing.T) {
	t.Parallel()
	pwsh := powerShell(t)
	home := t.TempDir()
	line := func(id string, size, tokens int) string {
		s := claudeLine(id, "model", "2026-11-06T21:00:00Z", tokens, 0, 0, 1)
		return strings.Replace(s, "PROMPT-LEAK", strings.Repeat("x", size), 1)
	}
	writeFile(t, claudeFile(home), line("large", 3<<20, 11)+line("oversized", 8<<20, 13)+
		`{"usage":`+"\n"+line("next", 1, 17))
	env := []string{"BIELD_SESSION_HOMES=" + home, "SESSIONS_DAYS=36500"}
	out, stderr, code := runPowerShell(t.Context(), t, pwsh, true, env, "-SessionsPrint")
	if code != 0 || stderr != "" {
		t.Fatalf("-SessionsPrint = %d: %s", code, stderr)
	}
	p := parsePayload(t, out)
	if len(p.Tools) != 1 || p.Tools[0].Status != "ok" || len(p.Usage) != 1 || p.Usage[0].In != 28 || p.Usage[0].N != 2 {
		t.Fatalf("want the large and following records only, got %s", out)
	}
}

func TestPowerShellThreads(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		pid   int
		state string
	}{
		{"claude", 4102, "waiting"},
		{"codex", os.Getpid(), "working"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, err := filepath.Abs(filepath.Join("testdata", "threads", tc.name, "home"))
			if err != nil {
				t.Fatal(err)
			}
			env := []string{"BIELD_SESSION_HOMES=" + root, "BIELD_TEST_" + strings.ToUpper(tc.name) + "=" + strconv.Itoa(tc.pid)}
			if tc.name == "codex" {
				if runtime.GOOS != "windows" {
					t.Skip("asks Windows for the process holding a real lock file")
				}
				// The other locks exist too, but no process holds them.
				lock, err := os.Open("testdata/threads/codex/home/.codex/thread-writer-locks/019c1000-0000-7000-8000-000000000001.lock")
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
			}
			out, stderr, code := runPowerShell(t.Context(), t, powerShell(t), true, env, "--threads-print")
			if code != 0 || stderr != "" || bytes.Contains(out, []byte("PROMPT-LEAK")) {
				t.Fatalf("--threads-print = %d: %s\n%s", code, stderr, out)
			}
			var r threadsReport
			if err := json.Unmarshal(out, &r); err != nil {
				t.Fatal(err)
			}
			if r.V != 1 || len(r.Threads) != 1 || r.LeftOut != 0 {
				t.Fatalf("want one thread: %s", out)
			}
			got := r.Threads[0]
			if got.Tool != tc.name || got.State != tc.state || got.PID != int64(tc.pid) || got.Project != "shop" || got.Title == "" {
				t.Errorf("unexpected thread: %s", out)
			}
		})
	}
}

// Codex keeps one append handle for the life of the rollout. On NTFS a directory
// listing can still show the previous size and write time after a buffered write.
func TestPowerShellOpenRollout(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("uses a real Windows writer lock and an open rollout")
	}
	t.Parallel()
	m := newPSMachine(t)
	const id = "019c1000-0000-7000-8000-000000000001"
	dir := filepath.Join(m.root, ".codex")
	lock := filepath.Join(dir, "thread-writer-locks", id+".lock")
	writeFile(t, lock, "")
	holder, err := os.Open(lock) //nolint:gosec // G304: a lock the test made in a temp dir.
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	log := filepath.Join(dir, "sessions", "rollout-test-"+id+".jsonl")
	writeFile(t, log, "")
	f, err := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0) //nolint:gosec // G304: a rollout the test made in a temp dir.
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	writer := bufio.NewWriter(f)
	appendTurn := func(event string, tokens int) {
		t.Helper()
		fmt.Fprintf(writer, `{"timestamp":"2026-11-06T17:00:05Z","type":"event_msg","payload":{"type":"%s"}}
{"timestamp":"2026-11-06T17:00:06Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":%d,"output_tokens":1}}}}
`, event, tokens)
		if err := writer.Flush(); err != nil {
			t.Fatal(err)
		}
	}
	fmt.Fprintf(writer, `{"timestamp":"2026-11-06T17:00:00Z","type":"session_meta","payload":{"id":"%s","cwd":"shop"}}
{"timestamp":"2026-11-06T17:00:01Z","type":"turn_context","payload":{"model":"gpt-5"}}
`, id)
	appendTurn("task_started", 11)
	// Publish the initial length. A second Sync would also refresh the directory entry.
	if err := f.Sync(); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var input, activity int64
	var state string
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/api/agent/heartbeat":
			var beat struct{ Threads threads.Beat }
			if err := json.NewDecoder(r.Body).Decode(&beat); err != nil {
				t.Error(err)
			} else if len(beat.Threads.List) == 1 {
				entry := beat.Threads.List[0]
				state, activity = entry.State, entry.At
			}
			fmt.Fprint(w, `{"coding":{"enabled":true}}`)
		case "/api/agent/sessions":
			var p payload
			if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
				t.Error(err)
			} else if len(p.Usage) == 1 {
				input = p.Usage[0].In
			}
		}
	}))
	defer hub.Close()
	m.loop(t, hub.URL, "BIELD_SESSION_HOMES="+m.root, "BIELD_TEST_CODEX="+strconv.Itoa(os.Getpid()),
		"SESSIONS_DAYS=36500", "SESSIONS_INTERVAL=1", "THREADS_INTERVAL=1")
	wait := func(want int64, status string, after int64) int64 {
		t.Helper()
		defer func() {
			if t.Failed() {
				mu.Lock()
				defer mu.Unlock()
				t.Logf("last input=%d state=%q activity=%d, want %d %q after %d", input, state, activity, want, status, after)
			}
		}()
		var at int64
		waitUntil(t, status+" thread and usage", func() bool {
			mu.Lock()
			defer mu.Unlock()
			at = activity
			return input == want && state == status && at > after
		})
		return at
	}
	first := wait(11, "working", 0)
	appendTurn("task_complete", 13)
	wait(24, "idle", first)
}

// A title far back in a large log should not decide the current title. The first record
// in the tail starts halfway through a line and the final title has no newline yet.
func TestPowerShellNodeThread(t *testing.T) {
	t.Parallel()
	const cli = `C:\Users\Demo User\node_modules\@anthropic-ai\claude-code\cli.js`
	const id = "7c1a0000-0000-4000-8000-000000000002"
	home := t.TempDir()
	session := filepath.Join(home, ".claude", "sessions", "4102.json")
	log := filepath.Join(home, ".claude", "projects", "shop", id+".jsonl")
	writeFile(t, log, `{"type":"custom-title","customTitle":"old"}`+"\n"+strings.Repeat("x", 2<<20)+"\n"+
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"q","name":"AskUserQuestion"}]}}`+"\n"+
		`{"type":"custom-title","customTitle":"partial"}`)
	for _, tc := range []struct {
		cmd, start string
		want       int
	}{
		{`"C:\Program Files\node.exe" "` + cli + `"`, "510500200", 1},
		{`node.exe "` + cli + `"`, "1", 0},
		{`node.exe "` + cli + `"`, "", 0},
		{`node.exe unrelated.js "` + cli + `"`, "510500200", 0},
	} {
		writeFile(t, session, fmt.Sprintf(`{"pid":4102,"procStart":%q,"sessionId":%q,"name":"current","status":"busy"}`, tc.start, id))
		m := newPSMachine(t)
		fmt.Fprintf(&m.procs, "4102\t0\tnode.exe\t%s\n", tc.cmd)
		env := m.env(t, "BIELD_SESSION_HOMES="+home, "BIELD_TEST_NODE=4102")
		out, stderr, code := runPowerShell(t.Context(), t, m.pwsh, true, env, "-ThreadsPrint")
		var r threadsReport
		if code != 0 || stderr != "" || json.Unmarshal(out, &r) != nil || len(r.Threads) != tc.want {
			t.Fatalf("node %q start %q: %d %s %s", tc.cmd, tc.start, code, stderr, out)
		}
		if tc.want == 1 && (r.Threads[0].Title != "current" || r.Threads[0].State != "waiting") {
			t.Errorf("unexpected tail: %s", out)
		}
	}
}

// Exercise the real loop, including a missing acknowledgement and the heartbeat's hash.
// The last line arrives in two writes, and only the affected rows should be sent.
func TestPowerShellCodingHeartbeat(t *testing.T) {
	t.Parallel()
	home := fixture(t, "claude")
	// Exercise the hash of a posted UTF-8 title, including a character that
	// the ASCII console preview escapes.
	const title = "Fix the café sign"
	writeFile(t, filepath.Join(home, ".claude", "sessions", "4102.json"),
		fmt.Sprintf(`{"pid":4102,"procStart":"510500200","sessionId":%q,"name":%q,"status":"busy"}`, claudeSession, title))
	var mu sync.Mutex
	var sessions, threads [][]byte
	var beats, withHash int
	var on, ask bool
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if bytes.Contains(b, []byte("PROMPT-LEAK")) {
			t.Error("a prompt left the machine")
		}
		switch r.URL.Path {
		case "/api/agent/heartbeat":
			beats++
			if len(threads) > 0 && bytes.Contains(b, []byte(sha(threads[len(threads)-1]))) {
				withHash++
			}
			fmt.Fprintf(w, `{"coding":{"enabled":%t},"threads":{"report":%t}}`, on, ask)
			ask = false
		case "/api/agent/sessions":
			sessions = append(sessions, b)
			if len(sessions) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		case "/api/agent/threads":
			var report threadsReport
			if err := json.Unmarshal(b, &report); err != nil || len(report.Threads) != 1 || report.Threads[0].Title != title {
				t.Errorf("unexpected thread report: %s", b)
			}
			threads = append(threads, b)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer hub.Close()
	m := newPSMachine(t)
	m.loop(t, hub.URL, "BIELD_SESSION_HOMES="+home, "BIELD_TEST_CLAUDE=4102", "SESSIONS_DAYS=36500", "SESSIONS_INTERVAL=1", "THREADS_INTERVAL=1")
	wait := func(what string, check func() bool) {
		t.Helper()
		waitUntil(t, what, func() bool { mu.Lock(); defer mu.Unlock(); return check() })
	}
	wait("heartbeats with watch off", func() bool { return beats >= 2 })
	mu.Lock()
	if len(sessions)+len(threads) != 0 {
		t.Error("sent reports with watch off")
	}
	on = true
	mu.Unlock()
	wait("retry and hash", func() bool { return len(sessions) >= 2 && withHash >= 2 })
	mu.Lock()
	if len(sessions) != 2 || !bytes.Equal(sessions[0], sessions[1]) || len(threads) != 1 {
		t.Error("reports were lost or duplicated")
	}
	ask = true
	mu.Unlock()
	line := claudeLine("added", "claude-new", "2026-11-06T21:00:00Z", 15, 5, 6, 7)
	appendTo(t, claudeFile(home), strings.TrimSuffix(line, "\n"))
	wait("requested full report", func() bool { return len(threads) >= 2 })
	appendTo(t, claudeFile(home), "\n")
	wait("new request", func() bool { return len(sessions) >= 3 })
	mu.Lock()
	update := sessions[2]
	mu.Unlock()
	p := parsePayload(t, update)
	if len(p.Usage) != 1 || p.Usage[0].In != 15 || p.Usage[0].N != 1 || len(p.Sessions) != 1 || len(p.Limits)+len(p.Tools) != 0 {
		t.Errorf("unexpected update: %s", update)
	}
	// More than 400 new totals span two reports. The session itself hasn't changed.
	var batch strings.Builder
	for i := range 401 {
		name := fmt.Sprintf("model-%03d", i)
		batch.WriteString(claudeLine(name, name, "2026-11-06T21:00:00Z", i, 0, 0, 2))
	}
	appendTo(t, claudeFile(home), batch.String())
	wait("two chunks", func() bool { return len(sessions) >= 5 })
	mu.Lock()
	defer mu.Unlock()
	for i, want := range []int{400, 1} {
		got := parsePayload(t, sessions[3+i])
		if len(got.Usage) != want || len(got.Sessions) != 0 {
			t.Errorf("chunk %d has %d usage rows and %d sessions, want %d and none", i, len(got.Usage), len(got.Sessions), want)
		}
	}
}

// threadsReport is the body of POST /api/agent/threads, as threads.Report in internal/threads.
type threadsReport struct {
	V       int `json:"v"`
	Threads []struct {
		ID             string          `json:"id"`
		Tool           string          `json:"tool"`
		State          string          `json:"state"`
		Title          string          `json:"title"`
		Project        string          `json:"project"`
		StartedAt      int64           `json:"startedAt"`
		LastActivityAt int64           `json:"lastActivityAt"`
		PID            int64           `json:"pid"`
		PIDStart       json.RawMessage `json:"pidStart"`
		Tmux           string          `json:"tmux"`
	} `json:"threads"`
	LeftOut int `json:"leftOut"`
}

// PowerShell expands short names such as RUNNER~1 before hashing a log's path.
// Look for the checkpoints the agent wrote rather than guessing their names.
func sessionCheckpoints(t *testing.T, home string) []string {
	t.Helper()
	dir := filepath.Join(home, "sessions-v1")
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Error(err)
	}
	var files []string
	for _, entry := range entries {
		if !entry.IsDir() && filepath.Ext(entry.Name()) == ".xml" {
			files = append(files, filepath.Join(dir, entry.Name()))
		}
	}
	return files
}

// Restart the real agent against the same settings file. Two logs contribute to one
// total. A partial line and a bad timestamp shouldn't invalidate the other log.
func TestPowerShellSessionRestart(t *testing.T) {
	t.Parallel()
	m := newPSMachine(t)
	home := t.TempDir()
	if runtime.GOOS == "windows" {
		// Give the settings folder one rule that reaches files and subfolders,
		// independent of the runner's temporary directory permissions.
		powerShellOut(t.Context(), t, `$ErrorActionPreference = 'Stop'
$dir = Get-Item -LiteralPath `+agent.PowerShellQuote(home)+`
$acl = New-Object Security.AccessControl.DirectorySecurity
$acl.SetAccessRuleProtection($true, $false)
$me = [Security.Principal.WindowsIdentity]::GetCurrent().User
$acl.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule $me, 'FullControl', 'ContainerInherit, ObjectInherit', 'None', 'Allow'))
$dir.SetAccessControl($acl)`)
	}
	conf := filepath.Join(home, "env")
	writeFile(t, conf, "SESSIONS_DAYS=36500\n")
	file := claudeFile(home)
	line := func(id string, n int) string { return claudeLine(id, "model", "2026-11-06T21:00:00Z", n, 0, 0, 5) }
	writeFile(t, file, line("first", 11)+claudeLine("bad", "model", "invalid", 1, 0, 0, 3)+strings.TrimSuffix(line("next", 13), "\n"))
	other := filepath.Join(filepath.Dir(file), "other.jsonl")
	writeFile(t, other, line("other", 17))
	run := func(name string, want int64) {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			var input int64
			var tools []string
			hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/agent/heartbeat":
					fmt.Fprintf(w, `{"coding":{"enabled":%t}}`, want != 0)
				case "/api/agent/sessions":
					var p payload
					if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
						t.Error(err)
					}
					mu.Lock()
					defer mu.Unlock()
					for _, tool := range p.Tools {
						tools = append(tools, tool.Tool+" "+tool.Status)
					}
					for _, u := range p.Usage {
						input = u.In
					}
				}
			}))
			t.Cleanup(hub.Close)
			m.loop(t, hub.URL, "BIELD_AGENT_CONF="+conf, "BIELD_SESSION_HOMES="+home)
			if want == 0 {
				waitUntil(t, "Watch off", func() bool { return len(sessionCheckpoints(t, home)) == 0 })
				return
			}
			// A scan that takes over 15 seconds sends the totals so far first.
			waitUntil(t, "usage", func() bool { mu.Lock(); defer mu.Unlock(); return input != 0 })
			waitUntil(t, fmt.Sprintf("%d input tokens", want), func() bool { mu.Lock(); defer mu.Unlock(); return input == want })
			mu.Lock()
			defer mu.Unlock()
			if len(tools) != 1 || tools[0] != "claude ok" {
				t.Errorf("tools = %q, want claude ok once", tools)
			}
		})
	}
	run("initial", 28)
	files := sessionCheckpoints(t, home)
	if len(files) != 2 {
		t.Fatalf("got %d checkpoints", len(files))
	}
	var unchanged string
	for _, name := range files {
		b, err := os.ReadFile(name) //nolint:gosec // G304: a checkpoint in a temp dir.
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte("PROMPT-LEAK")) {
			t.Fatal("saved prompt text")
		}
		if bytes.Contains(b, []byte("req_other")) {
			unchanged = name
		}
	}
	before, err := os.Stat(unchanged)
	if err != nil {
		t.Fatal(err)
	}
	appendTo(t, file, "\n"+line("first", 11))
	run("resume", 41)
	if runtime.GOOS == "windows" {
		// The installer protects the directory containing env. The cache must
		// inherit its permissions, including after a checkpoint is replaced.
		check := `$ErrorActionPreference = 'Stop'
$dir = ` + agent.PowerShellQuote(home) + `
$cache = Join-Path $dir 'sessions-v1'
$files = @(Get-ChildItem -LiteralPath $cache -Filter '*.xml')
if ($files.Count -ne 2) { throw 'expected two checkpoints after resume' }
$me = [Security.Principal.WindowsIdentity]::GetCurrent().User
foreach ($path in @($cache, (Join-Path $dir 'env')) + $files.FullName) {
  $acl = Get-Acl -LiteralPath $path
  $rules = $acl.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier])
  if ($acl.AreAccessRulesProtected -or $rules.Count -ne 1 -or -not $rules[0].IsInherited -or
      $rules[0].IdentityReference -ne $me -or $rules[0].AccessControlType -ne 'Allow' -or
      $rules[0].FileSystemRights -ne 'FullControl') { throw "unexpected inherited permissions on $path" }
}`
		powerShellOut(t.Context(), t, check)
	}
	writeFile(t, file, line("replacement", 7))
	run("truncate", 24)
	after, err := os.Stat(unchanged)
	if err != nil || !after.ModTime().Equal(before.ModTime()) {
		t.Fatal("unchanged log was replayed")
	}
	writeFile(t, unchanged, "incomplete checkpoint")
	run("repair", 24)
	run("disabled", 0)
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil { //nolint:gosec // G703: the path is in a temp dir.
		t.Fatal(err)
	}
}

// Hold both readers just before posting. A refusal overrides even an answer
// that asks for reports, and cleanup must not wait out the five-minute backoff.
func TestPowerShellCodingOffDuringRound(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusOK, http.StatusUnauthorized, http.StatusForbidden, http.StatusConflict} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()
			m := newPSMachine(t)
			home := t.TempDir()
			conf := filepath.Join(home, "env")
			writeFile(t, conf, "SESSIONS_DAYS=36500\n")
			file := claudeFile(home)
			writeFile(t, file, claudeLine("first", "model", "2026-11-06T21:00:00Z", 11, 0, 0, 5))
			both := func(state string) bool {
				for _, reader := range []string{"sessions", "threads"} {
					if _, err := os.Stat(filepath.Join(home, reader+state)); err != nil {
						return false
					}
				}
				return true
			}
			hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/agent/heartbeat" {
					t.Errorf("unexpected report to %s", r.URL.Path)
					return
				}
				if !both(".started") {
					fmt.Fprint(w, `{"coding":{"enabled":true}}`)
					return
				}
				if !both(".stopped") {
					if n := len(sessionCheckpoints(t, home)); n != 1 {
						t.Errorf("got %d checkpoints before stopping, want one", n)
					}
				}
				w.WriteHeader(status)
				fmt.Fprintf(w, `{"coding":{"enabled":%t}}`, status != http.StatusOK)
			}))
			t.Cleanup(hub.Close)
			m.loop(t, hub.URL, "BIELD_AGENT_CONF="+conf, "BIELD_SESSION_HOMES="+home, "BIELD_TEST_PAUSE_CODING="+home)
			waitUntil(t, "both readers to stop", func() bool { return both(".stopped") })
			for _, reader := range []string{"sessions", "threads"} {
				b, err := os.ReadFile(filepath.Join(home, reader+".started")) //nolint:gosec // G304: the fake's file in a temp dir.
				if err != nil || string(b) != "BelowNormal" {
					t.Errorf("the %s reader ran at priority %q, want BelowNormal: %v", reader, b, err)
				}
			}
			waitUntil(t, "checkpoint removal", func() bool { return len(sessionCheckpoints(t, home)) == 0 })
		})
	}
}
