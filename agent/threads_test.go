// SPDX-License-Identifier: MIT

//go:build !windows

package agent_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

const threadsData = "testdata/threads"

// A threadsMachine is spec 1's fixtures laid out as one machine: the four tools' files in one
// home, a /proc made from ps.txt and cwd.txt, and ps and tmux commands on PATH that print
// ps.txt and tmux-panes.txt.
type threadsMachine struct {
	home, proc, bin string
	ps, panes       string // what the fake ps and tmux print
	db              string // the real path of the OpenCode database, which 4301 has open
	ticks           map[string]string
}

// threadsNow is the time the tests run at: 2026-12-16T12:00:00Z, two hours after the fixtures.
const threadsNow = 1797422400

func newThreadsMachine(t *testing.T) *threadsMachine {
	t.Helper()
	requireShell(t)
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3 to make the OpenCode database with")
	}
	root := t.TempDir()
	m := &threadsMachine{
		home: filepath.Join(root, "home"), proc: filepath.Join(root, "proc"), bin: filepath.Join(root, "bin"),
		ps: filepath.Join(root, "ps.txt"), panes: filepath.Join(root, "tmux-panes.txt"), ticks: map[string]string{},
	}
	for _, tool := range []string{"claude", "codex", "opencode", "pi"} {
		copyTree(t, filepath.Join(threadsData, tool, "home"), m.home)
	}
	oc := filepath.Join(m.home, ".local", "share", "opencode")
	script := `import sqlite3, sys
c = sqlite3.connect(sys.argv[1]); c.executescript(open(sys.argv[2]).read()); c.commit()`
	if out, err := exec.CommandContext(t.Context(), "python3", "-I", "-c", script, filepath.Join(oc, "opencode.db"), filepath.Join(oc, "opencode.sql")).CombinedOutput(); err != nil { //nolint:gosec // G204: python3 is the one on PATH.
		t.Skipf("python3 can't make the database: %v\n%s", err, out)
	}
	m.db = realPath(t, filepath.Join(oc, "opencode.db"))
	if err := os.Remove(filepath.Join(oc, "opencode.sql")); err != nil {
		t.Fatal(err)
	}
	// Each file was last written at the last time in it, as the tools would have left it.
	var files []string
	err := filepath.WalkDir(m.home, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if err := os.Chtimes(f, lastTime(t, f), lastTime(t, f)); err != nil {
			t.Fatal(err)
		}
	}
	copyFile(t, filepath.Join(threadsData, "ps.txt"), m.ps)
	copyFile(t, filepath.Join(threadsData, "tmux-panes.txt"), m.panes)
	m.makeProc(t)
	m.hold(t, "4301", m.db)
	writeExec(t, filepath.Join(m.bin, "ps"), "#!/bin/sh\ncat '"+m.ps+"'\n")
	writeExec(t, filepath.Join(m.bin, "tmux"), "#!/bin/sh\n[ \"$1\" = list-panes ] || exit 1\n[ -s '"+m.panes+"' ] || exit 1\ncat '"+m.panes+"'\n")
	return m
}

// makeProc writes <pid>/stat and <pid>/cwd for every process of ps.txt, and locks as
// codex/proc-locks.txt has it, with the inodes of the copied lock files. A Claude Code process
// starts when its sessions file says; the others at 600000000 plus their pid.
func (m *threadsMachine) makeProc(t *testing.T) {
	t.Helper()
	cwd := map[string]string{}
	for _, l := range lines(t, filepath.Join(threadsData, "cwd.txt")) {
		pid, dir, _ := strings.Cut(l, " ")
		cwd[pid] = dir
	}
	procStart := regexp.MustCompile(`"procStart":"([0-9]+)"`)
	for _, l := range lines(t, filepath.Join(threadsData, "ps.txt")) {
		f := strings.Fields(l)
		pid, ppid := f[0], f[1]
		ticks := strconv.Itoa(600000000 + atoi(t, pid))
		if b, err := os.ReadFile(filepath.Join(m.home, ".claude", "sessions", pid+".json")); err == nil { //nolint:gosec // G304: a file the test made.
			ticks = procStart.FindStringSubmatch(string(b))[1]
		}
		m.ticks[pid] = ticks
		// The name in brackets can hold spaces and brackets, so the agent splits after the last one.
		stat := fmt.Sprintf("%s (%s) S %s%s %s 0 0\n", pid, "a (b) c", ppid, strings.Repeat(" 0", 17), ticks)
		writeFile(t, filepath.Join(m.proc, pid, "stat"), stat)
		if cwd[pid] == "" {
			continue
		}
		if err := os.Symlink(cwd[pid], filepath.Join(m.proc, pid, "cwd")); err != nil {
			t.Fatal(err)
		}
	}
	ino := map[string]string{}
	for _, l := range lines(t, filepath.Join(threadsData, "codex", "lock-inodes.txt")) {
		n, path, _ := strings.Cut(l, " ")
		fi, err := os.Stat(filepath.Join(m.home, ".codex", "thread-writer-locks", filepath.Base(path)))
		if err != nil {
			t.Fatal(err)
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			t.Fatalf("no inode for %s", fi.Name())
		}
		ino[n] = strconv.FormatUint(st.Ino, 10)
	}
	var locks strings.Builder
	for _, l := range lines(t, filepath.Join(threadsData, "codex", "proc-locks.txt")) {
		i := strings.LastIndex(l, ":")
		n, rest, _ := strings.Cut(l[i+1:], " ")
		locks.WriteString(l[:i+1] + ino[n] + " " + rest + "\n")
	}
	writeFile(t, filepath.Join(m.proc, "locks"), locks.String())
}

// hold sets the files a process of the fake /proc has open, as /proc/<pid>/fd links them.
func (m *threadsMachine) hold(t *testing.T, pid string, paths ...string) {
	t.Helper()
	fd := filepath.Join(m.proc, pid, "fd")
	if err := os.RemoveAll(fd); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(fd, 0o700); err != nil {
		t.Fatal(err)
	}
	for i, p := range paths {
		if err := os.Symlink(p, filepath.Join(fd, strconv.Itoa(3+i))); err != nil {
			t.Fatal(err)
		}
	}
}

// addProc adds a process, started at 10:00:00, to ps.txt and the fake /proc.
func (m *threadsMachine) addProc(t *testing.T, pid, ppid, cwd, args string) {
	t.Helper()
	ticks := strconv.Itoa(600000000 + atoi(t, pid))
	m.ticks[pid] = ticks
	writeFile(t, filepath.Join(m.proc, pid, "stat"), fmt.Sprintf("%s (%s) S %s%s %s 0 0\n", pid, "a (b) c", ppid, strings.Repeat(" 0", 17), ticks))
	if err := os.Symlink(cwd, filepath.Join(m.proc, pid, "cwd")); err != nil {
		t.Fatal(err)
	}
	appendTo(t, m.ps, fmt.Sprintf("%5s %5s Wed Dec 16 10:00:00 2026 %s\n", pid, ppid, args))
}

// dropProc takes processes out of ps.txt, as if they had ended.
func (m *threadsMachine) dropProc(t *testing.T, pids ...string) {
	t.Helper()
	var keep []string
	for _, l := range lines(t, m.ps) {
		if !slices.Contains(pids, strings.Fields(l)[0]) {
			keep = append(keep, l)
		}
	}
	writeFile(t, m.ps, strings.Join(keep, "\n")+"\n")
}

func (m *threadsMachine) env(extra ...string) []string {
	return agentEnv(m.home, filepath.Join(filepath.Dir(m.home), "state"), append([]string{
		"PATH=" + m.bin + string(os.PathListSeparator) + os.Getenv("PATH"), "THREADS_PROC=" + m.proc,
		"THREADS_NOW=" + strconv.Itoa(threadsNow), "TZ=UTC",
	}, extra...)...)
}

// print runs --threads-print, which must work and print nothing else, and parses the report.
func (m *threadsMachine) print(t *testing.T, extra ...string) (threadsReport, string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), threadsBash(t), "agent.sh", "--threads-print") //nolint:gosec // G204: a bash the test picked.
	cmd.Env = m.env(extra...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		t.Fatalf("agent.sh --threads-print: %v\n%s\n%s", err, out.String(), errb.String())
	}
	if errb.Len() > 0 {
		t.Errorf("agent.sh --threads-print wrote to stderr:\n%s", errb.String())
	}
	if strings.Count(out.String(), "\n") != 1 {
		t.Errorf("the report is not one line:\n%s", out.String())
	}
	var r threadsReport
	dec := json.NewDecoder(strings.NewReader(out.String()))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		t.Fatalf("the report is not JSON in the shape of spec 3: %v\n%s", err, out.String())
	}
	if r.V != 1 {
		t.Errorf("v = %d, want 1", r.V)
	}
	return r, out.String()
}

// threadsBash is the bash the tests run agent.sh with: BIELD_TEST_BASH if it is set, such as a
// build of bash 3.2, else /bin/bash if it is 3.2, as on macOS, else the one on PATH.
func threadsBash(t *testing.T) string {
	t.Helper()
	if b := os.Getenv("BIELD_TEST_BASH"); b != "" {
		return b
	}
	if out, err := exec.CommandContext(t.Context(), "/bin/bash", "-c", "echo $BASH_VERSION").Output(); err == nil && strings.HasPrefix(string(out), "3.2") {
		return "/bin/bash"
	}
	return "bash"
}

type threadRow struct {
	tool, id, state, title, project string
	pid                             int64
	tmux                            string
	started, last                   int64
}

// The threads of the fixtures, as the fixture map in testdata/threads/README.md has them.
var fixtureThreads = []threadRow{
	{"claude", "7c1a0000-0000-4000-8000-000000000001", "working", "Fix the checkout total", "shop", 4101, "work:1.1", 1797411601, 1797413401},
	{"claude", "7c1a0000-0000-4000-8000-000000000002", "waiting", "Pick a colour for the banner", "shop", 4102, "work:1.2", 1797411602, 1797413402}, //nolint:misspell // the fixture's title.
	// Waiting on a permission prompt, which looks the same as working.
	{"claude", "7c1a0000-0000-4000-8000-000000000003", "working", "Rename the config loader", "shop", 4103, "", 1797411603, 1797413403},
	{"claude", "7c1a0000-0000-4000-8000-000000000004", "idle", "Add a test for refunds", "shop", 4104, "", 1797411604, 1797413409},
	{"claude", "7c1a0000-0000-4000-8000-000000000005", "idle", "notes · 7c1a0000", "notes", 4105, "", 1797411605, 1797414006},
	{"codex", "019c1000-0000-7000-8000-000000000001", "working", "Make the search faster", "shop", 4210, "", 1797415260, 1797415263},
	{"codex", "019c1000-0000-7000-8000-000000000002", "waiting", "Which port for the dev proxy", "shop", 4210, "", 1797415320, 1797415323},
	{"codex", "019c1000-0000-7000-8000-000000000003", "working", "Clean the build folder", "shop", 4202, "work:2.2", 1797415380, 1797415383},
	{"codex", "019c1000-0000-7000-8000-000000000004", "idle", "Write the 0.4 release notes", "shop", 4210, "", 1797415440, 1797415446},
	{"codex", "019c1000-0000-7000-8000-000000000005", "idle", "notes · 019c1000", "notes", 4210, "", 1797415500, 1797415506},
	{"opencode", "ses_7f3a0000000000000000000001", "working", "Fix login redirect", "shop", 4301, "", 1797415260, 1797415263},
	{"opencode", "ses_7f3a0000000000000000000002", "waiting", "Pick the database driver", "shop", 4301, "", 1797415320, 1797415323},
	{"opencode", "ses_7f3a0000000000000000000003", "working", "Move the env loader", "shop", 4301, "", 1797415380, 1797415383},
	{"opencode", "ses_7f3a0000000000000000000004", "idle", "Add a dark theme", "shop", 4301, "", 1797415440, 1797415449},
	{"opencode", "ses_7f3a0000000000000000000005", "idle", "notes · ses_7f3a", "notes", 4303, "", 1797415500, 1797415509},
	// Waiting on a question, which Pi doesn't show.
	{"pi", "019c0000-0000-7000-8000-000000000002", "working", "Choose a cache size", "shop", 4402, "", 1797415320, 1797415325},
	{"pi", "019c0000-0000-7000-8000-000000000004", "idle", "notes · 019c0000", "notes", 4404, "", 1797415440, 1797415444},
}

// checkThreads compares a report with want, in its order: the most recent activity first, then by
// tool and ID.
func checkThreads(t *testing.T, m *threadsMachine, r threadsReport, want []threadRow) {
	t.Helper()
	got := make([]threadRow, len(r.Threads))
	for i, th := range r.Threads {
		got[i] = threadRow{th.Tool, th.ID, th.State, th.Title, th.Project, th.PID, th.Tmux, th.StartedAt, th.LastActivityAt}
		if string(th.PIDStart) != m.ticks[strconv.FormatInt(th.PID, 10)] {
			t.Errorf("%s %s: pidStart = %s, want %s", th.Tool, th.ID, th.PIDStart, m.ticks[strconv.FormatInt(th.PID, 10)])
		}
	}
	sorted := append([]threadRow(nil), want...)
	sortThreads(sorted)
	if fmt.Sprint(got) != fmt.Sprint(sorted) {
		t.Errorf("threads:\n%s\nwant:\n%s", rowsText(got), rowsText(sorted))
	}
}

func sortThreads(rows []threadRow) {
	for i := 1; i < len(rows); i++ {
		for j := i; j > 0 && threadBefore(rows[j], rows[j-1]); j-- {
			rows[j], rows[j-1] = rows[j-1], rows[j]
		}
	}
}

func threadBefore(a, b threadRow) bool {
	if a.last != b.last {
		return a.last > b.last
	}
	if a.tool != b.tool {
		return a.tool < b.tool
	}
	return a.id < b.id
}

func rowsText(rows []threadRow) string {
	var b strings.Builder
	for _, r := range rows {
		fmt.Fprintf(&b, "  %+v\n", r)
	}
	return b.String()
}

func TestThreads_fixtures(t *testing.T) {
	m := newThreadsMachine(t)
	r, _ := m.print(t)
	checkThreads(t, m, r, fixtureThreads)
	if r.LeftOut != 0 {
		t.Errorf("leftOut = %d, want 0", r.LeftOut)
	}
}

// Run with BIELD_TEST_BASH set to a bash 3.2, as macOS has, this checks that the reader keeps to
// what that bash knows.
func TestThreads_bash32(t *testing.T) {
	out, err := exec.CommandContext(t.Context(), threadsBash(t), "-c", "echo $BASH_VERSION").Output() //nolint:gosec // G204: a bash the test picked.
	if err != nil || !strings.HasPrefix(string(out), "3.2") {
		t.Skip("no bash 3.2: set BIELD_TEST_BASH to one")
	}
	m := newThreadsMachine(t)
	r, _ := m.print(t)
	checkThreads(t, m, r, fixtureThreads)
}

func TestThreads_goneProcess(t *testing.T) {
	m := newThreadsMachine(t)
	// 4101 has ended, and 4102's pid now belongs to a claude started later, so its sessions file
	// is stale. The OpenCode server has ended, so only the session a TUI names stays.
	m.dropProc(t, "4101", "4301")
	stat := filepath.Join(m.proc, "4102", "stat")
	b, err := os.ReadFile(stat) //nolint:gosec // G304: a file the test made.
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, stat, strings.Replace(string(b), m.ticks["4102"], "510599999", 1))
	var want []threadRow
	for _, th := range fixtureThreads {
		if th.pid != 4101 && th.pid != 4102 && th.pid != 4301 {
			want = append(want, th)
		}
	}
	r, _ := m.print(t)
	checkThreads(t, m, r, want)
}

func TestThreads_noTmux(t *testing.T) {
	m := newThreadsMachine(t)
	writeFile(t, m.panes, "")
	r, _ := m.print(t)
	for _, th := range r.Threads {
		if th.Tmux != "" {
			t.Errorf("%s %s: tmux = %q with no tmux server", th.Tool, th.ID, th.Tmux)
		}
	}
	if len(r.Threads) != len(fixtureThreads) {
		t.Errorf("%d threads, want %d", len(r.Threads), len(fixtureThreads))
	}
}

// The fixtures mark every prompt, reply and tool output PROMPT-LEAK. Here the user also pasted
// something that looks like a key, in every place a tool keeps what was typed, and wrote prompts
// that look like the lines the reader looks for.
func TestThreads_noPromptText(t *testing.T) {
	m := newThreadsMachine(t)
	const pasted = "PROMPT-LEAK-sk-made-up-0000-not-a-key"
	claude := filepath.Join(m.home, ".claude", "projects", "-home-demo-shop", "7c1a0000-0000-4000-8000-000000000004.jsonl")
	appendKeep(t, claude,
		`{"parentUuid":"a2","isSidechain":false,"type":"user","message":{"role":"user","content":"`+pasted+` {\"type\":\"custom-title\",\"customTitle\":\"PROMPT-LEAK\"} \"type\":\"tool_use\",\"id\":\"x\",\"name\":\"AskUserQuestion\""},"uuid":"u9","timestamp":"2026-12-16T09:30:10.000Z"}`,
		`{"parentUuid":"u9","isSidechain":false,"message":{"role":"assistant","content":[{"type":"text","text":"`+pasted+`"}],"stop_reason":"end_turn"},"type":"assistant","uuid":"a9","timestamp":"2026-12-16T09:30:11.000Z"}`,
		`{"type":"last-prompt","lastPrompt":"`+pasted+`","sessionId":"7c1a0000-0000-4000-8000-000000000004"}`)
	appendKeep(t, filepath.Join(m.home, ".codex", "sessions", "2026", "12", "16", "rollout-2026-12-16T10-01-00-019c1000-0000-7000-8000-000000000001.jsonl"),
		`{"timestamp":"2026-12-16T10:01:03.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"`+pasted+` \"thread_name\":\"PROMPT-LEAK\""}]}}`)
	appendKeep(t, filepath.Join(m.home, ".pi", "agent", "sessions", "--home-demo-notes--", "2026-12-16T10-04-00-000Z_019c0000-0000-7000-8000-000000000004.jsonl"),
		`{"type":"message","id":"e4000005","parentId":"e4000004","timestamp":"2026-12-16T10:04:04.000Z","message":{"role":"user","content":"`+pasted+` {\"type\":\"session_info\",\"name\":\"PROMPT-LEAK\"}","timestamp":1797415444000}}`,
		`{"type":"message","id":"e4000006","parentId":"e4000005","timestamp":"2026-12-16T10:04:04.000Z","message":{"role":"assistant","content":[{"type":"text","text":"`+pasted+`"}],"stopReason":"stop","timestamp":1797415444000}}`)
	// OpenCode keeps prompts and replies in its database, Codex its titles and first prompts in
	// state_5.sqlite, and OpenCode's service.json holds the server's password.
	runSQL(t, m.db, `INSERT INTO session_message VALUES ('msg_01930000000000000000000109', 'ses_7f3a0000000000000000000004', 'user', 9, 1797415448000, 1797415448000, '{"content":[{"type":"text","text":"`+pasted+` \"name\":\"question\",\"status\":\"running\""}]}');
INSERT INTO session_part VALUES ('msg_01930000000000000000000109', 'ses_7f3a0000000000000000000004', 1, 'text', NULL, 1797415448000, 1797415448000, '{"type":"text","text":"`+pasted+`"}');`)
	runSQL(t, filepath.Join(m.home, ".codex", "state_5.sqlite"), `CREATE TABLE threads (id TEXT PRIMARY KEY, name TEXT, title TEXT, first_user_message TEXT);
INSERT INTO threads VALUES ('019c1000-0000-7000-8000-000000000004', NULL, '`+pasted+`', '`+pasted+`');`)
	writeFile(t, filepath.Join(m.home, ".local", "state", "opencode", "service.json"),
		`{"id":"made-up-service","version":"2.5.1","url":"http://127.0.0.1:4096","pid":4301,"password":"PROMPT-LEAK-password-made-up"}`)
	r, raw := m.print(t)
	if strings.Contains(raw, "PROMPT-LEAK") {
		t.Errorf("the report has prompt or reply text in it:\n%s", raw)
	}
	checkThreads(t, m, r, fixtureThreads)
}

// Claude Code adds line types often. Lines of a type the reader doesn't know, and lines that
// aren't JSON, are skipped, even when they hold what looks like an open question.
func TestThreads_unknownLines(t *testing.T) {
	m := newThreadsMachine(t)
	appendKeep(t, filepath.Join(m.home, ".claude", "projects", "-home-demo-shop", "7c1a0000-0000-4000-8000-000000000001.jsonl"),
		`{"type":"made-up-kind","request":{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"toolu_z","name":"AskUserQuestion","input":{}}]}]}}`,
		`not JSON at all`,
		`{"type":"made-up-kind-2"}`)
	r, _ := m.print(t)
	checkThreads(t, m, r, fixtureThreads)
}

// Titles, folder names and tmux targets are cut to 120 characters, counting a character of
// several bytes, or an escape, as one.
func TestThreads_cut(t *testing.T) {
	m := newThreadsMachine(t)
	long := strings.Repeat("é", 100) + `\"` + strings.Repeat("ü", 40)
	appendKeep(t, filepath.Join(m.home, ".claude", "projects", "-home-demo-shop", "7c1a0000-0000-4000-8000-000000000001.jsonl"),
		`{"type":"custom-title","customTitle":"`+long+`","sessionId":"7c1a0000-0000-4000-8000-000000000001"}`)
	folder := strings.Repeat("ö", 130)
	sessions := filepath.Join(m.home, ".claude", "sessions", "4105.json")
	b, err := os.ReadFile(sessions) //nolint:gosec // G304: a file the test made.
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, sessions, strings.Replace(string(b), "/home/demo/notes", "/home/demo/"+folder, 1))
	writeFile(t, m.panes, "4001 "+strings.Repeat("w", 130)+":1.1\n")
	r, _ := m.print(t)
	found := 0
	for _, th := range r.Threads {
		switch th.ID {
		case "7c1a0000-0000-4000-8000-000000000001":
			found++
			if want := strings.Repeat("é", 100) + `"` + strings.Repeat("ü", 19); th.Title != want {
				t.Errorf("title = %q (%d characters), want %q", th.Title, utf8.RuneCountInString(th.Title), want)
			}
			if want := strings.Repeat("w", 120); th.Tmux != want {
				t.Errorf("tmux = %q, want %q", th.Tmux, want)
			}
		case "7c1a0000-0000-4000-8000-000000000005":
			found++
			if want := strings.Repeat("ö", 120); th.Project != want {
				t.Errorf("project = %q, want %q", th.Project, want)
			}
			if want := strings.Repeat("ö", 120); th.Title != want {
				t.Errorf("fallback title = %q, want %q", th.Title, want)
			}
		}
	}
	if found != 2 {
		t.Errorf("found %d of the 2 threads:\n%+v", found, r.Threads)
	}
}

// A machine with more threads than a report holds sends the 100 most recently active, and says
// how many it left out.
func TestThreads_cap(t *testing.T) {
	m := newThreadsMachine(t)
	ps := lines(t, m.ps)
	for i := range 105 {
		pid := strconv.Itoa(5000 + i)
		id := fmt.Sprintf("7c1a0000-0000-4000-8000-%012d", 1000+i)
		writeFile(t, filepath.Join(m.home, ".claude", "sessions", pid+".json"), fmt.Sprintf(
			`{"pid":%s,"sessionId":%q,"cwd":"/home/demo/many","startedAt":1797400000000,"name":"Thread %d","updatedAt":%d000,"status":"idle"}`,
			pid, id, i, 1797500000+i))
		writeFile(t, filepath.Join(m.proc, pid, "stat"), pid+" (claude) S 3901"+strings.Repeat(" 0", 17)+" 700000000 0 0\n")
		m.ticks[pid] = "700000000"
		ps = append(ps, pid+"  3901 Wed Dec 16 09:00:01 2026 claude")
	}
	writeFile(t, m.ps, strings.Join(ps, "\n")+"\n")
	r, _ := m.print(t)
	if len(r.Threads) != 100 || r.LeftOut != len(fixtureThreads)+5 {
		t.Fatalf("%d threads and %d left out, want 100 and %d", len(r.Threads), r.LeftOut, len(fixtureThreads)+5)
	}
	for i, th := range r.Threads {
		if want := fmt.Sprintf("Thread %d", 104-i); th.Title != want || th.LastActivityAt != int64(1797500104-i) {
			t.Fatalf("thread %d is %q at %d, want %q", i, th.Title, th.LastActivityAt, want)
		}
	}
}

// A session whose files don't say what it is doing is working if they changed in the last 30
// seconds, else idle.
func TestThreads_recentFiles(t *testing.T) {
	for _, tc := range []struct {
		age  time.Duration
		want string
	}{{5 * time.Second, "working"}, {10 * time.Minute, "idle"}} {
		t.Run(tc.want, func(t *testing.T) {
			m := newThreadsMachine(t)
			sessions := filepath.Join(m.home, ".claude", "sessions", "4103.json")
			b, err := os.ReadFile(sessions) //nolint:gosec // G304: a file the test made.
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, sessions, strings.Replace(string(b), `"status":"busy",`, "", 1))
			transcript := filepath.Join(m.home, ".claude", "projects", "-home-demo-shop", "7c1a0000-0000-4000-8000-000000000003.jsonl")
			writeFile(t, transcript, `{"type":"custom-title","customTitle":"Rename the config loader","sessionId":"7c1a0000-0000-4000-8000-000000000003"}`+"\n")
			at := time.Now().Add(-tc.age)
			if err := os.Chtimes(transcript, at, at); err != nil {
				t.Fatal(err)
			}
			r, _ := m.print(t, "THREADS_NOW=")
			for _, th := range r.Threads {
				if th.ID == "7c1a0000-0000-4000-8000-000000000003" {
					if th.State != tc.want {
						t.Errorf("state = %s, want %s", th.State, tc.want)
					}
					return
				}
			}
			t.Errorf("no thread for session 3:\n%+v", r.Threads)
		})
	}
}

// The reader finds the tools where the session reader does: in each home of BIELD_SESSION_HOMES,
// and where the tools' own variables say for the agent's own home.
func TestThreads_homes(t *testing.T) {
	m := newThreadsMachine(t)
	other := filepath.Join(filepath.Dir(m.home), "other")
	if err := os.Rename(m.home, other); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(m.home, 0o700); err != nil {
		t.Fatal(err)
	}
	m.hold(t, "4301", realPath(t, filepath.Join(other, ".local", "share", "opencode", "opencode.db")))
	t.Run("BIELD_SESSION_HOMES", func(t *testing.T) {
		r, _ := m.print(t, "BIELD_SESSION_HOMES="+m.home+" "+other)
		checkThreads(t, m, r, fixtureThreads)
	})
	t.Run("own variables", func(t *testing.T) {
		r, _ := m.print(t, "CLAUDE_CONFIG_DIR="+filepath.Join(other, ".claude"), "CODEX_HOME="+filepath.Join(other, ".codex"),
			"XDG_DATA_HOME="+filepath.Join(other, ".local", "share"), "PI_CODING_AGENT_DIR="+filepath.Join(other, ".pi", "agent"))
		checkThreads(t, m, r, fixtureThreads)
	})
}

// fixturesWith is fixtureThreads with the threads of one pid left out, or given another pid.
func fixturesWith(pid, to int64) []threadRow {
	var rows []threadRow
	for _, th := range fixtureThreads {
		switch {
		case th.pid != pid:
			rows = append(rows, th)
		case to != 0:
			th.pid = to
			rows = append(rows, th)
		}
	}
	return rows
}

// A pi that picks its session in a menu, or keeps its sessions elsewhere, may be on the newest
// session of its folder, so another pi in that folder can't be told to be on it either, and it
// isn't listed itself. One that keeps no session doesn't count.
func TestThreads_piPicks(t *testing.T) {
	for _, tc := range []struct {
		name, args string
		alone      bool // 4404 has ended
		want       []threadRow
	}{
		{"-r", "pi -r", false, fixturesWith(4404, 0)},
		{"--resume", "pi --resume", false, fixturesWith(4404, 0)},
		{"--session-dir", "pi --session-dir /home/demo/pi-sessions", false, fixturesWith(4404, 0)},
		{"--session-dir=", "pi --session-dir=/home/demo/pi-sessions", false, fixturesWith(4404, 0)},
		{"--no-session", "pi --no-session", false, fixtureThreads},
		{"-r alone", "pi -r", true, fixturesWith(4404, 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newThreadsMachine(t)
			if tc.alone {
				m.dropProc(t, "4404")
			}
			m.addProc(t, "4405", "3901", "/home/demo/notes", tc.args)
			r, _ := m.print(t)
			checkThreads(t, m, r, tc.want)
		})
	}
}

// A database's sessions belong to the one OpenCode server that has it open: not to another
// user's, nor to one of several, nor to a process with serve only somewhere in its words.
func TestThreads_openCodeServer(t *testing.T) {
	other := "/home/someone/.local/share/opencode/opencode.db"
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, m *threadsMachine)
		want  []threadRow
	}{
		{"another user's server too", func(t *testing.T, m *threadsMachine) {
			t.Helper()
			m.addProc(t, "4320", "1", "/home/someone", "opencode serve --service")
			m.hold(t, "4320", other)
		}, fixtureThreads},
		{"only another user's server", func(t *testing.T, m *threadsMachine) {
			t.Helper()
			m.hold(t, "4301", other)
		}, fixturesWith(4301, 0)},
		{"a server with nothing open", func(t *testing.T, m *threadsMachine) {
			t.Helper()
			m.hold(t, "4301")
		}, fixturesWith(4301, 0)},
		{"one standalone server", func(t *testing.T, m *threadsMachine) {
			t.Helper()
			m.dropProc(t, "4301")
			m.addProc(t, "4321", "3901", "/home/demo/shop", "opencode --standalone")
			m.addProc(t, "4322", "4321", "/home/demo/shop", "opencode serve --stdio --port 0")
			m.hold(t, "4322", m.db)
		}, fixturesWith(4301, 4322)},
		{"two standalone servers", func(t *testing.T, m *threadsMachine) {
			t.Helper()
			m.dropProc(t, "4301")
			for _, pid := range []string{"4321", "4323"} {
				srv := strconv.Itoa(atoi(t, pid) + 1)
				m.addProc(t, pid, "3901", "/home/demo/shop", "opencode --standalone")
				m.addProc(t, srv, pid, "/home/demo/shop", "opencode serve --stdio --port 0")
				m.hold(t, srv, m.db)
			}
		}, fixturesWith(4301, 0)},
		{"serve in a prompt", func(t *testing.T, m *threadsMachine) {
			t.Helper()
			m.dropProc(t, "4301")
			m.addProc(t, "4310", "3901", "/home/demo/shop", "opencode run fix the serve script")
			m.hold(t, "4310", m.db)
		}, fixturesWith(4301, 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newThreadsMachine(t)
			tc.setup(t, m)
			r, _ := m.print(t)
			checkThreads(t, m, r, tc.want)
		})
	}
}

// An idle OpenCode session is listed only if it was updated after the later of the server's
// start and 24 hours ago, or a TUI names it. A busy one always is.
func TestThreads_openCodeWindow(t *testing.T) {
	session := func(n int, title string, updated int64, busy bool) string {
		b, i := updated-1, updated
		if busy {
			b, i = updated, updated-1
		}
		return fmt.Sprintf(`INSERT INTO session_v2 (id, project_id, parent_id, slug, directory, title, version, agent, model, time_created, time_updated, time_busy, time_idle, idle_outcome, time_suspended) VALUES ('ses_7f3a00000000000000000000%02d', 'prj_demoshop', NULL, 'made-up-slug', '/home/demo/shop', '%s', '2.5.1', 'build', '{"id":"claude-opus-5-5","providerID":"anthropic"}', %d000, %d000, %d000, %d000, 'succeeded', NULL);`,
			n, title, updated-60, updated, b, i)
	}
	const old = 1700000000 // 2023-11-14
	row := func(n int, state, title string, pid, updated int64) threadRow {
		return threadRow{"opencode", fmt.Sprintf("ses_7f3a00000000000000000000%02d", n), state, title, "shop", pid, "", updated - 60, updated}
	}
	t.Run("server started today", func(t *testing.T) {
		m := newThreadsMachine(t)
		runSQL(t, m.db, session(11, "Old and idle", old, false)+
			session(12, "Idle from before the server", 1797415230, false)+ // 10:00:30, the server started at 10:00:40
			session(13, "Old and busy", old, true)+
			session(14, "Old and named", old, false))
		m.addProc(t, "4304", "3901", "/home/demo/shop", "opencode --session ses_7f3a0000000000000000000014")
		r, _ := m.print(t)
		checkThreads(t, m, r, append(slices.Clone(fixtureThreads),
			row(13, "working", "Old and busy", 4301, old), row(14, "idle", "Old and named", 4304, old)))
	})
	t.Run("server started days ago", func(t *testing.T) {
		m := newThreadsMachine(t)
		writeFile(t, m.ps, strings.Replace(strings.Join(lines(t, m.ps), "\n")+"\n", "Wed Dec 16 10:00:40 2026 opencode serve", "Sun Dec 13 10:00:40 2026 opencode serve", 1))
		day := int64(threadsNow - 86400)
		runSQL(t, m.db, session(11, "Idle a day and a minute", day-60, false)+session(12, "Idle a minute under a day", day+60, false))
		r, _ := m.print(t)
		checkThreads(t, m, r, append(slices.Clone(fixtureThreads), row(12, "idle", "Idle a minute under a day", 4301, day+60)))
	})
}

// A question asked earlier in a Claude Code transcript and never answered doesn't make it waiting
// once the model has moved on: only the last tool use counts.
func TestThreads_claudeOldQuestion(t *testing.T) {
	m := newThreadsMachine(t)
	appendKeep(t, filepath.Join(m.home, ".claude", "projects", "-home-demo-shop", "7c1a0000-0000-4000-8000-000000000004.jsonl"),
		`{"parentUuid":"a2","isSidechain":false,"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_q9","name":"AskUserQuestion","input":{}}],"stop_reason":"tool_use"},"uuid":"a3","timestamp":"2026-12-16T09:30:10.000Z"}`,
		`{"parentUuid":"a3","isSidechain":false,"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_b9","name":"Bash","input":{}}],"stop_reason":"tool_use"},"uuid":"a4","timestamp":"2026-12-16T09:30:11.000Z"}`,
		`{"parentUuid":"a4","isSidechain":false,"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_b9","content":"done"}]},"uuid":"r4","timestamp":"2026-12-16T09:30:12.000Z"}`,
		`{"parentUuid":"r4","isSidechain":false,"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"PROMPT-LEAK-claude made-up reply"}],"stop_reason":"end_turn"},"uuid":"a5","timestamp":"2026-12-16T09:30:13.000Z"}`)
	r, _ := m.print(t)
	checkThreads(t, m, r, fixtureThreads)
}

// The time of the last "timestamp" in a file, or of the last startedAt or updatedAt of a Claude
// Code sessions file. It is 2026-12-16T09:00:00Z for a file with neither.
func lastTime(t *testing.T, path string) time.Time {
	t.Helper()
	last := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	iso := regexp.MustCompile(`"timestamp":"([0-9T:.-]+Z)"`)
	for _, l := range lines(t, path) {
		if mm := iso.FindStringSubmatch(l); mm != nil {
			if at, err := time.Parse(time.RFC3339Nano, mm[1]); err == nil {
				last = at
			}
		}
	}
	return last
}

// appendKeep adds lines to a file and keeps its time.
func appendKeep(t *testing.T, path string, add ...string) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	appendTo(t, path, strings.Join(add, "\n")+"\n")
	if err := os.Chtimes(path, fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
}

// realPath is a path with its symbolic links followed, as pwd -P and /proc/<pid>/fd have it.
func realPath(t *testing.T, path string) string {
	t.Helper()
	p, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// runSQL runs statements on an SQLite database, making it if it isn't there.
func runSQL(t *testing.T, db, sql string) {
	t.Helper()
	script := `import sqlite3, sys
c = sqlite3.connect(sys.argv[1]); c.executescript(sys.argv[2]); c.commit()`
	if out, err := exec.CommandContext(t.Context(), "python3", "-I", "-c", script, db, sql).CombinedOutput(); err != nil { //nolint:gosec // G204: python3 is the one on PATH.
		t.Fatalf("python3: %v\n%s", err, out)
	}
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o700)
		}
		copyFile(t, path, filepath.Join(dst, rel))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	b, err := os.ReadFile(src) //nolint:gosec // G304: a fixture in testdata.
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, dst, string(b))
}

func writeExec(t *testing.T, path, text string) {
	t.Helper()
	writeFile(t, path, text)
	if err := os.Chmod(path, 0o700); err != nil { //nolint:gosec // G302: a test command.
		t.Fatal(err)
	}
}

func lines(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path) //nolint:gosec // G304: a fixture or a file the test made.
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []string
	s := bufio.NewScanner(f)
	s.Buffer(nil, 1<<20)
	for s.Scan() {
		if s.Text() != "" {
			out = append(out, s.Text())
		}
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func atoi(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}
