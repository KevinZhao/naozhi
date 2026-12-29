package selfupdate

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// relaunch_launchd_test.go — the macOS restart re-registers the job (bootout +
// bootstrap) instead of `kickstart -k`. With an ad-hoc signed binary the job's
// launch constraint pins the cdhash it was loaded with, so after an upgrade a
// kickstart (or KeepAlive) fails with "Unable to get updated LWCR … error 0x3",
// exit 78, and the service never comes back.

// printOut is `launchctl print gui/<uid>/<label>` as launchd answers it, cut
// down: the job's own path one tab in, a nested block's path deeper.
func printOut(plist string) string {
	return fmt.Sprintf("gui/501/com.naozhi.agent = {\n\tactive count = 1\n\tpath = %s\n\ttype = LaunchAgent\n\tstate = running\n\n\tendpoints = {\n\t\t\"x\" = {\n\t\t\tpath = /nested/not-it.plist\n\t\t}\n\t}\n}\n", plist)
}

// relaunchExec fakes launchctl: `list` answers listOut, `print` printOut (or
// fails when printOut is ""), `bootstrap` fails its first bootstrapFails
// calls. Every argv and *exec.Cmd is recorded.
type relaunchExec struct {
	listOut        string
	printOut       string
	bootoutFail    bool
	bootstrapFails int
	calls          [][]string
	cmds           []*exec.Cmd
}

func (f *relaunchExec) command(name string, args ...string) *exec.Cmd {
	f.calls = append(f.calls, append([]string{name}, args...))
	var c *exec.Cmd
	switch {
	case len(args) > 0 && args[0] == "list":
		c = exec.Command("printf", "%s", f.listOut)
	case len(args) > 0 && args[0] == "print" && f.printOut != "":
		c = exec.Command("printf", "%s", f.printOut)
	case len(args) > 0 && args[0] == "print":
		c = exec.Command("false")
	case len(args) > 0 && args[0] == "bootout" && f.bootoutFail:
		c = exec.Command("false")
	case len(args) > 0 && args[0] == "bootstrap" && f.bootstrapFails > 0:
		f.bootstrapFails--
		c = exec.Command("false")
	default:
		c = exec.Command("true")
	}
	f.cmds = append(f.cmds, c)
	return c
}

func (f *relaunchExec) subcommands() []string {
	var subs []string
	for _, c := range f.calls {
		if strings.HasSuffix(c[0], "launchctl") && len(c) > 1 {
			subs = append(subs, c[1])
		}
	}
	return subs
}

func withRelaunchExec(t *testing.T, f *relaunchExec) {
	t.Helper()
	orig := execCommand
	execCommand = f.command
	t.Cleanup(func() { execCommand = orig })
	origWait := launchdBootstrapInterval
	launchdBootstrapInterval = time.Millisecond
	t.Cleanup(func() { launchdBootstrapInterval = origWait })
}

func TestLaunchdPlistPath_TheJobsOwnPathLine(t *testing.T) {
	const plist = "/Users/u/Library/LaunchAgents/com.naozhi.agent.plist"
	f := &relaunchExec{printOut: printOut(plist)}
	withRelaunchExec(t, f)
	if got := launchdPlistPath("gui/501/com.naozhi.agent"); got != plist {
		t.Errorf("launchdPlistPath = %q, want %q (not a nested block's path)", got, plist)
	}
	f.printOut = ""
	if got := launchdPlistPath("gui/501/com.naozhi.agent"); got != "" {
		t.Errorf("launchdPlistPath with print failing = %q, want empty", got)
	}
}

// The external upgrader boots the job out and bootstraps it from its plist,
// retrying bootstrap while launchd still holds the label; no kickstart.
func TestRelaunchLaunchd_BootoutThenBootstrapFromThePlist(t *testing.T) {
	const plist = "/Users/u/Library/LaunchAgents/com.naozhi.agent.plist"
	f := &relaunchExec{printOut: printOut(plist), bootstrapFails: 2}
	withRelaunchExec(t, f)

	if err := relaunchLaunchd(context.Background(), "com.naozhi.agent"); err != nil {
		t.Fatalf("relaunchLaunchd: %v", err)
	}
	want := []string{"print", "bootout", "bootstrap", "bootstrap", "bootstrap"}
	if got := f.subcommands(); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("launchctl calls = %v, want %v", got, want)
	}
	target := fmt.Sprintf("gui/%d/com.naozhi.agent", os.Getuid())
	if c := f.calls[1]; c[2] != target {
		t.Errorf("bootout argv = %v, want target %s", c, target)
	}
	if c := f.calls[4]; len(c) != 4 || c[2] != fmt.Sprintf("gui/%d", os.Getuid()) || c[3] != plist {
		t.Errorf("bootstrap argv = %v, want [launchctl bootstrap gui/<uid> %s]", c, plist)
	}
}

func TestRelaunchLaunchd_BootstrapNeverTakesSaysTheServiceIsUnloaded(t *testing.T) {
	const plist = "/Users/u/Library/LaunchAgents/com.naozhi.agent.plist"
	f := &relaunchExec{printOut: printOut(plist), bootstrapFails: launchdBootstrapAttempts}
	withRelaunchExec(t, f)
	err := relaunchLaunchd(context.Background(), "com.naozhi.agent")
	if err == nil || !strings.Contains(err.Error(), "unloaded") || !strings.Contains(err.Error(), "launchctl bootstrap gui/") {
		t.Fatalf("err = %v, want one saying the service is unloaded and how to load it", err)
	}
}

// A failed bootout leaves the job loaded: nothing is bootstrapped over it.
func TestRelaunchLaunchd_FailedBootoutStops(t *testing.T) {
	f := &relaunchExec{printOut: printOut("/p/com.naozhi.agent.plist"), bootoutFail: true}
	withRelaunchExec(t, f)
	if err := relaunchLaunchd(context.Background(), "com.naozhi.agent"); err == nil {
		t.Fatal("relaunchLaunchd with bootout failing returned nil")
	}
	for _, s := range f.subcommands() {
		if s == "bootstrap" {
			t.Errorf("bootstrapped after a failed bootout; calls=%v", f.calls)
		}
	}
}

// Without the plist a bootout could not be undone, so the job is kickstarted.
func TestRelaunchLaunchd_NoPlistFallsBackToKickstart(t *testing.T) {
	f := &relaunchExec{}
	withRelaunchExec(t, f)
	if err := relaunchLaunchd(context.Background(), "com.naozhi.agent"); err != nil {
		t.Fatalf("relaunchLaunchd: %v", err)
	}
	if got := strings.Join(f.subcommands(), " "); got != "print kickstart" {
		t.Errorf("launchctl calls = %q, want print then kickstart, no bootout", got)
	}
}

// In process, the caller is the job bootout stops, so the two steps go to a
// helper in a session of its own that outlives this process.
func TestRestartLaunchd_HandsTheRelaunchToADetachedHelper(t *testing.T) {
	self, err := SelfPath()
	if err != nil {
		t.Skipf("SelfPath unavailable: %v", err)
	}
	const label = "com.naozhi.agent"
	const plist = "/Users/u/Library/LaunchAgents/com.naozhi.agent.plist"
	t.Setenv(xpcServiceNameEnv, label)
	f := &relaunchExec{
		listOut:  fmt.Sprintf("{\n\t\"Label\" = %q;\n\t\"PID\" = 1552;\n\t\"Program\" = %q;\n};", label, self),
		printOut: printOut(plist),
	}
	withRelaunchExec(t, f)

	if err := restartLaunchd(); err != nil {
		t.Fatalf("restartLaunchd: %v", err)
	}
	for _, s := range f.subcommands() {
		if s == "kickstart" || s == "bootout" || s == "bootstrap" {
			t.Errorf("restartLaunchd ran launchctl %s itself; it must leave that to the helper (calls=%v)", s, f.calls)
		}
	}
	last := f.calls[len(f.calls)-1]
	if !strings.HasSuffix(last[0], "sh") || last[1] != "-c" || last[2] != relaunchScript {
		t.Fatalf("helper argv = %v, want [sh -c relaunchScript …]", last)
	}
	args := last[4:]
	if len(args) != 6 || !strings.HasSuffix(args[0], "launchctl") ||
		args[1] != fmt.Sprintf("gui/%d/%s", os.Getuid(), label) ||
		args[2] != fmt.Sprintf("gui/%d", os.Getuid()) || args[3] != plist {
		t.Errorf("helper args = %v, want [launchctl gui/<uid>/%s gui/<uid> %s attempts interval]", args, label, plist)
	}
	if c := f.cmds[len(f.cmds)-1]; c.SysProcAttr == nil || !c.SysProcAttr.Setsid {
		t.Error("helper not started in a session of its own: launchd stopping the job would take it down before it bootstraps")
	}
}

// fakeLaunchctl writes a launchctl whose first fails bootstraps fail, and
// returns its path and that of the log of its calls.
func fakeLaunchctl(t *testing.T, fails int) (fake, logPath string) {
	t.Helper()
	dir := t.TempDir()
	fake, logPath = filepath.Join(dir, "launchctl"), filepath.Join(dir, "calls")
	script := fmt.Sprintf(`#!/bin/sh
echo "$*" >> %[1]q
[ "$1" = bootstrap ] || exit 0
n=$(cat %[2]q 2>/dev/null || echo 0)
echo $((n+1)) > %[2]q
[ "$n" -ge %[3]d ]
`, logPath, filepath.Join(dir, "n"), fails)
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return fake, logPath
}

// relaunchScript run for real against a fake launchctl: bootout once, then
// bootstrap until it takes.
func TestRelaunchScript_RetriesBootstrapUntilItTakes(t *testing.T) {
	for _, tc := range []struct {
		name     string
		fails    int
		wantExit int
		wantLog  string
	}{
		{"takes on the third", 2, 0, "bootout T\nbootstrap D P\nbootstrap D P\nbootstrap D P\n"},
		{"never takes", 99, 1, "bootout T\nbootstrap D P\nbootstrap D P\nbootstrap D P\nbootstrap D P\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, logPath := fakeLaunchctl(t, tc.fails)
			cmd := exec.Command("/bin/sh", "-c", relaunchScript, "naozhi-relaunch", fake, "T", "D", "P", "4", "0.01")
			out, err := cmd.CombinedOutput()
			if code := cmd.ProcessState.ExitCode(); code != tc.wantExit {
				t.Fatalf("exit = %d (%v), want %d; output %s", code, err, tc.wantExit, out)
			}
			got, _ := os.ReadFile(logPath)
			if string(got) != tc.wantLog {
				t.Errorf("launchctl calls:\n%s\nwant:\n%s", got, tc.wantLog)
			}
			if tc.wantExit != 0 && !strings.Contains(string(out), "launchctl bootstrap D P") {
				t.Errorf("failure output %q does not say how to load the job", out)
			}
		})
	}
}

func TestLaunchdRestartCommand(t *testing.T) {
	const plist = "/Users/u/Library/LaunchAgents/com.naozhi.agent.plist"
	f := &relaunchExec{printOut: printOut(plist)}
	withRelaunchExec(t, f)
	target := "gui/501/com.naozhi.agent"
	launchdBootstrapInterval = time.Second // withRelaunchExec restores it
	want := fmt.Sprintf("launchctl bootout %s; for i in $(seq 30); do launchctl bootstrap gui/%d %s && break; sleep 1; done", target, os.Getuid(), plist)
	if got := LaunchdRestartCommand(target); got != want {
		t.Errorf("LaunchdRestartCommand = %q, want %q", got, want)
	}
	if got := chainable(want); got != "("+want+")" {
		t.Errorf("chainable = %q, want it grouped for a && chain", got)
	}
	f.printOut = ""
	if got := LaunchdRestartCommand(target); got != "launchctl kickstart -k "+target {
		t.Errorf("LaunchdRestartCommand without a plist = %q, want the kickstart", got)
	}
}

// The command as an operator pastes it, alone or after a rollback's `&&`:
// bootstrap fails while launchd still holds the job, and one failure must not
// leave the service unloaded.
func TestLaunchdRestartCommand_RetriesBootstrap(t *testing.T) {
	const plist = "/p/com.naozhi.agent.plist"
	withRelaunchExec(t, &relaunchExec{printOut: printOut(plist)})
	cmd := LaunchdRestartCommand("T")
	bootstrap := fmt.Sprintf("bootstrap %s %s\n", launchdDomain(), plist)
	want := "bootout T\n" + strings.Repeat(bootstrap, 3)
	for _, line := range []string{cmd, "true && " + chainable(cmd)} {
		fake, logPath := fakeLaunchctl(t, 2)
		c := exec.Command("/bin/sh", "-c", line)
		c.Env = append(os.Environ(), "PATH="+filepath.Dir(fake)+":/usr/bin:/bin")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", line, err, out)
		}
		if got, _ := os.ReadFile(logPath); string(got) != want {
			t.Errorf("%s\nlaunchctl calls:\n%s\nwant:\n%s", line, got, want)
		}
	}
}
