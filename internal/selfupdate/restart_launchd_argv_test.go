package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

// restart_launchd_argv_test.go — asserts the argv the macOS restart path actually
// builds, replacing four strings.Contains checks over service.go. Epic I #2547.
//
// The strings were "kickstart", "-k", "gui/" and "verifiedLaunchdLabel()". They
// confirm those tokens appear in restartLaunchd's body; they cannot confirm the
// argv is assembled from them correctly, nor that the label reaching launchctl is
// the VERIFIED one. That distinction is the whole bug this path was fixed for: a
// label naming some other job makes `launchctl list` fail, verifiedLaunchdLabel
// return "", and the restart become a silent no-op.

// fakeExec replaces execCommand for one test, recording every argv and answering
// `launchctl list` with a canned plist so the label verification can succeed
// hermetically. `true` is used as the program so the returned *exec.Cmd is
// runnable without touching launchctl.
type fakeExec struct {
	t        *testing.T
	listOut  string
	listFail bool
	calls    [][]string
}

func (f *fakeExec) command(name string, args ...string) *exec.Cmd {
	f.calls = append(f.calls, append([]string{name}, args...))
	if len(args) > 0 && args[0] == "list" {
		if f.listFail {
			return exec.Command("false")
		}
		// `echo` the canned plist so .Output() returns it.
		return exec.Command("printf", "%s", f.listOut)
	}
	return exec.Command("true")
}

func (f *fakeExec) argvFor(sub string) []string {
	for _, c := range f.calls {
		for _, a := range c {
			if a == sub {
				return c
			}
		}
	}
	return nil
}

func withFakeExec(t *testing.T, f *fakeExec) {
	t.Helper()
	orig := execCommand
	execCommand = f.command
	t.Cleanup(func() { execCommand = orig })
}

// TestRestartLaunchd_NoPlistKickstartsTheVerifiedLabel: when launchd does not
// name the job's plist (here `launchctl print` answers nothing) the restart
// cannot be a bootout + bootstrap (relaunch_launchd_test.go), and falls back to
// kickstarting the VERIFIED label.
func TestRestartLaunchd_NoPlistKickstartsTheVerifiedLabel(t *testing.T) {
	self, err := SelfPath()
	if err != nil {
		t.Skipf("SelfPath unavailable: %v", err)
	}
	const label = "com.naozhi.agent"
	t.Setenv(xpcServiceNameEnv, label)
	// The plist must name THIS test binary, or launchdJobRunsPath rejects it and
	// verifiedLaunchdLabel returns "" — which is the silent no-op under test.
	f := &fakeExec{t: t, listOut: fmt.Sprintf("{\n\t\"Label\" = %q;\n\t\"PID\" = 1552;\n\t\"Program\" = %q;\n};", label, self)}
	withFakeExec(t, f)

	if err := restartLaunchd(); err != nil {
		t.Fatalf("restartLaunchd: %v", err)
	}

	argv := f.argvFor("kickstart")
	if argv == nil {
		t.Fatalf("no launchctl kickstart call was made; calls=%v — a restart that issues no command is the silent no-op this path was fixed for", f.calls)
	}
	want := []string{"kickstart", "-k", fmt.Sprintf("gui/%d/%s", os.Getuid(), label)}
	if len(argv) != 1+len(want) {
		t.Fatalf("argv = %v, want [<launchctl> %s]", argv, strings.Join(want, " "))
	}
	if !strings.HasSuffix(argv[0], "launchctl") {
		t.Errorf("argv[0] = %q, want the launchctl binary", argv[0])
	}
	for i, w := range want {
		if argv[i+1] != w {
			t.Errorf("argv[%d] = %q, want %q (full argv %v)", i+1, argv[i+1], w, argv)
		}
	}
	// unload/load from the job's own process would remove the job making the call,
	// so the service ends up stopped rather than restarted.
	for _, c := range f.calls {
		for _, a := range c {
			if a == "unload" || a == "load" {
				t.Errorf("restartLaunchd issued %q: unload/load stops the job instead of restarting it; calls=%v", a, f.calls)
			}
		}
	}
}

// TestRestartLaunchd_UnverifiedLabelIssuesNoCommand pins the OTHER half: when the
// job that answers to the inherited label runs a different executable — the
// Terminal.app case, since XPC_SERVICE_NAME is inherited — restartLaunchd must
// issue no kickstart at all rather than restarting the operator's terminal.
func TestRestartLaunchd_UnverifiedLabelIssuesNoCommand(t *testing.T) {
	t.Setenv(xpcServiceNameEnv, "com.apple.Terminal")
	f := &fakeExec{t: t, listOut: "{\n\t\"Label\" = \"com.apple.Terminal\";\n\t\"PID\" = 421;\n\t\"Program\" = \"/System/Applications/Utilities/Terminal.app/Contents/MacOS/Terminal\";\n};"}
	withFakeExec(t, f)

	if err := restartLaunchd(); err != nil {
		t.Fatalf("restartLaunchd should be a no-op, got %v", err)
	}
	if argv := f.argvFor("kickstart"); argv != nil {
		t.Errorf("issued %v against a job running a different executable — this is how `kickstart -k` restarts Terminal instead of naozhi", argv)
	}
}

// TestServiceRunning_UsesTheVerifiedLabel replaces
// TestServiceRunningUsesResolvedLabel's text check: with the label unverifiable,
// ServiceRunning must report false, because that is what gates every restart.
// darwin-only: elsewhere ServiceRunning never consults the label, so faking
// launchctl would pass for a reason that says nothing about this path.
func TestServiceRunning_UsesTheVerifiedLabel(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skipf("ServiceRunning consults the launchd label only on darwin, not %s", runtime.GOOS)
	}
	t.Setenv(xpcServiceNameEnv, "com.naozhi.agent")
	f := &fakeExec{t: t, listFail: true}
	withFakeExec(t, f)
	if ServiceRunning() {
		t.Error("ServiceRunning() = true while `launchctl list` fails; a restart gated on this would act on an unverified label")
	}
}

// TestServiceRunning_LinuxAsksSystemd covers the other branch through the
// injection point instead of the host's real unit: without it the test reports
// whatever `systemctl is-active naozhi` says, so it fails on any machine that
// actually runs naozhi and passes on CI only because no service is there.
func TestServiceRunning_LinuxAsksSystemd(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skipf("ServiceRunning consults systemd only on linux, not %s", runtime.GOOS)
	}
	for _, active := range []bool{true, false} {
		withStubbedUnitActive(t, func() bool { return active })
		if got := ServiceRunning(); got != active {
			t.Errorf("ServiceRunning() = %v with the unit active=%v", got, active)
		}
	}
}

// With no service managing this process the in-process restart cannot happen,
// and it must say so: a nil sent update.mode auto's doInstall on to report
// "restarting" forever while the old binary kept running. Every probe is faked
// (systemd unit/MainPID on linux, `launchctl` on darwin), so nothing on the
// host is restarted.
func TestRestartServiceNoWait_UnmanagedReportsUnsupported(t *testing.T) {
	switch runtime.GOOS {
	case "linux":
		withStubbedUnitActive(t, func() bool { return false })
		withStubbedMainPID(t, 0)
	case "darwin":
	default:
		t.Skipf("no service manager restart on %s", runtime.GOOS)
	}
	t.Setenv(xpcServiceNameEnv, "com.naozhi.agent")
	f := &fakeExec{t: t, listFail: true}
	withFakeExec(t, f)

	if err := restartServiceNoWait(context.Background()); !errors.Is(err, ErrRestartUnsupported) {
		t.Errorf("restartServiceNoWait() = %v, want ErrRestartUnsupported when nothing manages this process", err)
	}
	if argv := f.argvFor("kickstart"); argv != nil {
		t.Errorf("issued %v with no verified launchd job", argv)
	}
}
