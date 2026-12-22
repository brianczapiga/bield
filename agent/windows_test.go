// SPDX-License-Identifier: MIT

package agent_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/manasseh-fikadu/bield/agent"
)

func TestPowerShellInstallScripts(t *testing.T) {
	t.Parallel()
	install := agent.InstallWindows("https://bield.example.ts.net", "CODE234")
	for _, want := range []string{
		"\n$ServerUrl = 'https://bield.example.ts.net'\n",
		"\n$Code = 'CODE234'\n",
		"\n$AgentVersion = '" + agent.Version + "'",
		"\n$Name = 'bield-agent'\n",
	} {
		if !strings.Contains(strings.ReplaceAll(install, "\r\n", "\n"), want) {
			t.Errorf("InstallWindows() doesn't contain %q", want)
		}
	}
	uninstall := agent.UninstallWindows()
	for _, want := range []string{"\n$Name = 'bield-agent'", "/api/agent/enrollment"} {
		if !strings.Contains(strings.ReplaceAll(uninstall, "\r\n", "\n"), want) {
			t.Errorf("UninstallWindows() doesn't contain %q", want)
		}
	}
	for name, script := range map[string]string{"InstallWindows": install, "UninstallWindows": uninstall} {
		if strings.Contains(script, "__") {
			t.Errorf("%s() left a placeholder in the script", name)
		}
		if i := strings.IndexFunc(script, func(r rune) bool { return r > 0x7e || (r < 0x20 && r != '\n' && r != '\r') }); i >= 0 {
			t.Errorf("%s() has %q at %d; keep it to ASCII, which Windows PowerShell reads the same in every code page", name, script[i], i)
		}
	}

	// install.ps1 has agent.ps1 in a here-string, which a line starting with '@ would end.
	script, err := os.ReadFile("agent.ps1")
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`(?m)^'@`).Match(script) {
		t.Error("agent.ps1 has a line starting with '@, which would end the here-string install.ps1 keeps it in")
	}

	// A URL can't break out of its quotes, with straight quotes or curly ones.
	for _, url := range []string{"https://x/'; Remove-Item C:\\; '", "https://x/\u2019; Remove-Item C:\\; \u2018"} {
		want := "$ServerUrl = '" + strings.NewReplacer("'", "''", "\u2019", "\u2019\u2019", "\u2018", "\u2018\u2018").Replace(url) + "'"
		if got := agent.InstallWindows(url, "CODE234"); !strings.Contains(got, want) {
			t.Errorf("InstallWindows(%q) doesn't contain %s", url, want)
		}
	}

	command := agent.WindowsCommand("https://bield.example.ts.net/api/agent/windows/install/CODE234")
	if !strings.HasPrefix(command, `powershell -NoProfile -Command "`) || !strings.Contains(command, "irm -UseBasicParsing 'https://bield.example.ts.net/api/agent/windows/install/CODE234' | iex\"") {
		t.Errorf("WindowsCommand() = %s", command)
	}

	pwsh := powerShell(t)
	inner := strings.TrimSuffix(strings.TrimPrefix(command, `powershell -NoProfile -Command "`), `"`)
	for name, script := range map[string]string{"InstallWindows": install, "UninstallWindows": uninstall, "WindowsCommand": inner} {
		checkPowerShellSyntax(t, pwsh, name, script)
	}
}

// checkPowerShellSyntax fails the test if PowerShell can't read script.
func checkPowerShellSyntax(t *testing.T, pwsh, name, script string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), name+".ps1")
	if err := os.WriteFile(file, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	check := `$errs = $null; $tokens = $null
[void][Management.Automation.Language.Parser]::ParseFile(` + agent.PowerShellQuote(file) + `, [ref]$tokens, [ref]$errs)
foreach ($e in $errs) { [Console]::Out.WriteLine("line $($e.Extent.StartLineNumber): $($e.Message)") }
if ($errs) { exit 1 }`
	cmd := exec.CommandContext(t.Context(), pwsh, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", check) //nolint:gosec // G204: PowerShell, found on the PATH, parsing a file the test made.
	cmd.Env = withoutModulePath()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("PowerShell can't read %s(): %v\n%s", name, err, out)
	}
}

// withoutModulePath is the environment without PSModulePath, which Windows
// PowerShell started from PowerShell 7 would get, and fail to load its own
// modules.
func withoutModulePath() []string {
	return slices.DeleteFunc(os.Environ(), func(e string) bool { return strings.HasPrefix(strings.ToUpper(e), "PSMODULEPATH=") })
}

// TestPowerShellInstall installs the agent with the command Add agent shows,
// checks that its scheduled task sends heartbeats, and uninstalls it. It only
// runs in CI on Windows, as an administrator, since it changes Program Files
// and the scheduled tasks of the machine it runs on.
func TestPowerShellInstall(t *testing.T) {
	if runtime.GOOS != "windows" || os.Getenv("CI") != "true" {
		t.Skip("installs the agent on this machine, so it only runs in CI on Windows")
	}
	const secret = "NOTAREALSECRETXYZ"
	var (
		mu       sync.Mutex
		beats    int
		enrolls  int
		forgets  int
		problems []string
	)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			problems = append(problems, err.Error())
		}
		if r.URL.Path != "/install" && r.URL.Path != "/uninstall" && r.Header.Get("X-Bield") != "agent" {
			problems = append(problems, r.Method+" "+r.URL.Path+" has no X-Bield header")
		}
		auth := r.Header.Get("Authorization")
		switch r.Method + " " + r.URL.Path {
		case "GET /install":
			_, _ = io.WriteString(w, agent.InstallWindows("http://"+r.Host, "CODE234")) //nolint:gosec // G705: a script for PowerShell, not a page.
		case "GET /uninstall":
			_, _ = io.WriteString(w, agent.UninstallWindows())
		case "POST /api/agent/enroll":
			if auth != "Bearer CODE234" {
				problems = append(problems, "enrolled with "+auth)
			}
			enrolls++
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"secret":"`+secret+`"}`+"\n")
		case "POST /api/agent/heartbeat":
			if auth != "Bearer "+secret {
				problems = append(problems, "heartbeat with "+auth)
			}
			beats++
			w.WriteHeader(http.StatusNoContent)
		case "DELETE /api/agent/enrollment":
			if auth != "Bearer "+secret {
				problems = append(problems, "unenrolled with "+auth)
			}
			forgets++
			w.WriteHeader(http.StatusNoContent)
		default:
			problems = append(problems, "unexpected "+r.Method+" "+r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer hub.Close()
	counts := func() (int, int, int) {
		mu.Lock()
		defer mu.Unlock()
		return enrolls, beats, forgets
	}

	dir := filepath.Join(os.Getenv("ProgramFiles"), "bield-agent")
	t.Cleanup(func() {
		// If the test failed halfway, don't leave the agent running. t.Context() is done by now,
		// and exit 0 because after an uninstall there's nothing left to remove.
		powerShellOut(context.Background(), t, "Unregister-ScheduledTask -TaskName bield-agent -Confirm:$false -ErrorAction SilentlyContinue; Remove-Item -LiteralPath '"+dir+"' -Recurse -Force -ErrorAction SilentlyContinue; exit 0")
		mu.Lock()
		defer mu.Unlock()
		for _, p := range problems {
			t.Error(p)
		}
	})

	// The command is what an admin pastes, here into cmd.
	run := func(url string) string {
		t.Helper()
		file := filepath.Join(t.TempDir(), "run.cmd")
		if err := os.WriteFile(file, []byte("@"+agent.WindowsCommand(url)+"\r\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), "cmd", "/c", file) //nolint:gosec // G204: a file the test made, with Bield's command.
		cmd.Env = withoutModulePath()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", url, err, out)
		}
		return string(out)
	}

	out := run(hub.URL + "/install")
	if !strings.Contains(out, "heartbeat sent to "+hub.URL) || !strings.Contains(out, "Done.") {
		t.Errorf("the install command said:\n%s", out)
	}
	if e, b, _ := counts(); e != 1 || b != 1 {
		t.Errorf("after the install command, Bield had %d enrollments and %d heartbeats, want 1 of each", e, b)
	}
	conf, err := os.ReadFile(filepath.Join(dir, "env")) //nolint:gosec // G304: the agent's own file.
	if err != nil || !strings.Contains(string(conf), "SECRET="+secret+"\r\n") {
		t.Errorf("env = %q, %v; want the secret in it", conf, err)
	}
	if got := powerShellOut(t.Context(), t, "$t = Get-ScheduledTask -TaskName bield-agent; $t.Principal.UserId + ' ' + $t.Triggers[0].CimClass.CimClassName"); got != "SYSTEM MSFT_TaskBootTrigger" {
		t.Errorf("the scheduled task runs as and starts on %q, want SYSTEM at boot", got)
	}
	// Both env and the sessions-v1 checkpoints inherit this ACL.
	check := `$ErrorActionPreference = 'Stop'
$acl = Get-Acl -LiteralPath ` + agent.PowerShellQuote(dir) + `
if (-not $acl.AreAccessRulesProtected) { throw 'inherited permissions' }
$ids = foreach ($ace in $acl.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier])) {
  if ($ace.AccessControlType -ne 'Allow' -or [int]$ace.InheritanceFlags -ne 3 -or $ace.PropagationFlags -ne 'None') {
    throw 'expected an allow rule for this folder, subfolders and files'
  }
  $ace.IdentityReference.Value
}
($ids | Sort-Object) -join ' '`
	if got := powerShellOut(t.Context(), t, check); got != "S-1-5-18 S-1-5-32-544" {
		t.Errorf("install directory grants access to %q, want only SYSTEM and Administrators", got)
	}

	// The scheduled task sends the next heartbeats.
	deadline := time.Now().Add(90 * time.Second)
	for _, b, _ := counts(); b < 3; _, b, _ = counts() {
		if time.Now().After(deadline) {
			t.Fatalf("Bield had %d heartbeats 90 seconds after the install, want the scheduled task to send more; the task is %s", b,
				powerShellOut(t.Context(), t, "(Get-ScheduledTask -TaskName bield-agent).State; (Get-ScheduledTaskInfo -TaskName bield-agent).LastTaskResult"))
		}
		time.Sleep(time.Second)
	}

	out = run(hub.URL + "/uninstall")
	if !strings.Contains(out, "Bield forgot this machine's agent.") || !strings.Contains(out, "Removed bield-agent.") {
		t.Errorf("the uninstall command said:\n%s", out)
	}
	if _, _, f := counts(); f != 1 {
		t.Errorf("Bield was asked to forget the agent %d times, want 1", f)
	}
	if got := powerShellOut(t.Context(), t, "[bool](Get-ScheduledTask -TaskName bield-agent -ErrorAction SilentlyContinue)"); got != "False" {
		t.Errorf("after the uninstall, is there a scheduled task: %s", got)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) { //nolint:gosec // G703: the agent's folder in Program Files.
		t.Errorf("after the uninstall, %s is still there: %v", dir, err)
	}
	// Nothing sends heartbeats any more.
	_, before, _ := counts()
	time.Sleep(20 * time.Second)
	if _, after, _ := counts(); after != before {
		t.Errorf("Bield had %d heartbeats after the uninstall", after-before)
	}
}

// powerShellOut runs command in Windows PowerShell and returns what it wrote.
func powerShellOut(ctx context.Context, t *testing.T, command string) string {
	t.Helper()
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", command) //nolint:gosec // G204: the test's own commands.
	cmd.Env = withoutModulePath()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Errorf("%s: %v\n%s", command, err, out)
	}
	return strings.TrimSpace(string(out))
}
