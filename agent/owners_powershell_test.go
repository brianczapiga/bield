// SPDX-License-Identifier: MIT

package agent_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Block a lookup across several heartbeats. Reuse the PID before releasing it, so even
// the first heartbeat to see the late answer must not attribute the new process to Alice.
func TestPowerShellOwners(t *testing.T) {
	t.Parallel()
	m := newPSMachine(t)
	hub, url := newInferenceHub(t)
	calls := filepath.Join(m.root, "owners")
	mark := func(suffix string) {
		t.Helper()
		if err := os.WriteFile(calls+suffix, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mark(".block")
	m.loop(t, url, "BIELD_TEST_OWNERS="+calls, "BIELD_TEST_PROCS=")
	count := func(pid string) int {
		b, _ := os.ReadFile(calls) //nolint:gosec // G304: the fake's log in a temp dir.
		n := 0
		for field := range strings.FieldsSeq(string(b)) {
			if field == pid {
				n++
			}
		}
		return n
	}
	beats := func() int { n, _ := hub.counts(); return n }
	owner := func(i int, pid float64) string {
		t.Helper()
		return processOwner(t, hub.heartbeat(i), pid)
	}
	waitUntil(t, "a blocked owner lookup", func() bool { return count("101") > 0 })
	start := beats()
	waitUntil(t, "heartbeats during GetOwner", func() bool { return beats() >= start+2 })
	if got := owner(beats()-1, 100); got != "alice" {
		t.Errorf("while PID 101 was blocked, PID 100 user = %q, want alice", got)
	}
	if count("101") != 1 {
		t.Error("another batch started while GetOwner was blocked")
	}
	mark(".reused")
	waitUntil(t, "new process", func() bool { return beats() >= start+4 })
	if err := os.Remove(calls + ".block"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "Bob's process", func() bool { return owner(beats()-1, 101) == "bob" })
	n := beats()
	for i := range n {
		if owner(i, 101) == "alice" || owner(i, 4) != "" {
			t.Errorf("wrong owner in heartbeat %d", i)
		}
	}
	if owner(n-1, 100) != "alice" || count("100") != 1 || count("101") != 2 || count("4") < 2 {
		t.Errorf("lookups for unchanged, reused and denied PIDs = %d, %d, %d", count("100"), count("101"), count("4"))
	}
}

// A failed worker must leave process and group usage intact and retry on a later beat.
func TestPowerShellOwnersStartFailure(t *testing.T) {
	t.Parallel()
	m := newPSMachine(t)
	hub, url := newInferenceHub(t)
	fail := filepath.Join(m.root, "fail")
	if err := os.WriteFile(fail, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	m.loop(t, url, "BIELD_TEST_RUNSPACE_FAIL="+fail, "BIELD_TEST_PROCS=")
	waitUntil(t, "two heartbeats without a worker", func() bool { n, _ := hub.counts(); return n >= 2 })
	for i := range 2 {
		if got := processOwner(t, hub.heartbeat(i), 100); got != "" {
			t.Errorf("user without a worker = %q", got)
		}
	}
	if err := os.Remove(fail); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "worker recovery", func() bool {
		n, _ := hub.counts()
		return n > 2 && processOwner(t, hub.heartbeat(n-1), 100) == "alice"
	})
}

// PID 101 never answers. The worker must move on to PID 200 and retry 101 later.
func TestPowerShellOwnersTimeout(t *testing.T) {
	t.Parallel()
	m := newPSMachine(t)
	hub, url := newInferenceHub(t)
	stuck := filepath.Join(m.root, "stuck")
	if err := os.WriteFile(stuck, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	m.loop(t, url, "BIELD_TEST_STUCK_OWNER="+stuck, "BIELD_TEST_PROCS=")
	latest := func(pid float64) string {
		t.Helper()
		n, _ := hub.counts()
		if n == 0 {
			return ""
		}
		return processOwner(t, hub.heartbeat(n-1), pid)
	}
	waitUntil(t, "owner after a stuck lookup", func() bool { return latest(200) == "alice" })
	if latest(101) != "" {
		t.Error("got an owner for the timed out lookup")
	}
	if err := os.Remove(stuck); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "retry after timeout", func() bool { return latest(101) == "alice" })
}

func processOwner(t *testing.T, body []byte, pid float64) string {
	t.Helper()
	var b struct {
		Usage struct {
			Groups, Procs [][]any
			Total         []any
		}
	}
	if err := json.Unmarshal(body, &b); err != nil {
		t.Fatal(err)
	}
	if len(b.Usage.Groups) == 0 || len(b.Usage.Total) != 3 {
		t.Fatalf("heartbeat lost process usage: %+v", b.Usage)
	}
	for _, p := range b.Usage.Procs {
		if len(p) > 2 && p[0] == pid {
			s, _ := p[2].(string)
			return s
		}
	}
	t.Fatalf("heartbeat lacks PID %v", pid)
	return ""
}

// A one-shot report must include the result even when GetOwner takes over a second.
func TestPowerShellOneShotOwners(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"-Print", "-Once"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			hub, url := newInferenceHub(t)
			env := []string{"BIELD_TEST_SLOW_OWNER=1", "SERVER_URL=" + url, "SECRET=not-a-real-secret"}
			out, stderr, code := runPowerShell(t.Context(), t, powerShell(t), true, env, mode)
			if code != 0 || stderr != "" {
				t.Fatalf("%s = %d: %s", mode, code, stderr)
			}
			beats, _ := hub.counts()
			if mode == "-Once" {
				if beats != 1 {
					t.Fatalf("got %d heartbeats, want one", beats)
				}
				out = hub.heartbeat(0)
			} else if beats != 0 {
				t.Errorf("-Print sent %d heartbeats", beats)
			}
			if got := processOwner(t, out, 101); got != "alice" {
				t.Errorf("user = %q, want alice", got)
			}
		})
	}
}
