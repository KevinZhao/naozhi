package main

import (
	"os"
	"os/exec"
	osuser "os/user"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestServiceUser(t *testing.T) {
	// Without SUDO_USER, returns current user.
	t.Setenv("SUDO_USER", "")
	user, home := serviceUser()
	if user == "" {
		t.Error("expected non-empty user")
	}
	if home == "" {
		t.Error("expected non-empty home")
	}
}

func TestServiceUserSudo(t *testing.T) {
	t.Setenv("SUDO_USER", "testuser")
	user, home := serviceUser()
	if user != "testuser" {
		t.Errorf("expected user=testuser, got %s", user)
	}
	// os/user.Lookup may not resolve "testuser" on the test host;
	// the fallback to /home/testuser keeps the installer functional
	// in that case. (#391 — replaced exec-getent with os/user.Lookup
	// so this branch no longer requires a `getent` binary on PATH.)
	if home == "" {
		t.Error("expected non-empty home")
	}
}

// TestServiceUserSudo_ResolvesRealUser exercises the os/user.Lookup
// success branch (#391) by setting SUDO_USER to the user running the test.
// The expected home comes from the same account-record Lookup, not $HOME:
// HOME is pinned to a temp dir so a sudo branch that drifts to reading
// $HOME fails on every host. Where Lookup cannot resolve the user (minimal
// containers) the expectation is the /home/<user> fallback.
func TestServiceUserSudo_ResolvesRealUser(t *testing.T) {
	currentUser := os.Getenv("USER")
	if currentUser == "" {
		cur, err := osuser.Current()
		if err != nil || cur.Username == "" {
			t.Skipf("neither $USER nor user.Current available: %v", err)
		}
		currentUser = cur.Username
	}
	// serviceUser fatalf-exits on names outside [A-Za-z0-9_-], which would
	// take the whole test binary down.
	if strings.IndexFunc(currentUser, func(c rune) bool {
		return !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-')
	}) >= 0 {
		t.Skipf("user name %q is outside the SUDO_USER charset", currentUser)
	}
	want := filepath.Join("/home", currentUser)
	resolved := false
	if u, err := osuser.Lookup(currentUser); err == nil && u.HomeDir != "" {
		want, resolved = u.HomeDir, true
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SUDO_USER", currentUser)
	user, home := serviceUser()
	if user != currentUser {
		t.Errorf("user = %q, want %q", user, currentUser)
	}
	if home != want {
		t.Errorf("home = %q, want %q (account record resolved: %v)", home, want, resolved)
	}
	if home == os.Getenv("HOME") {
		t.Errorf("home = %q came from $HOME, want the account record", home)
	}
}

func TestLaunchdPlistPath(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("launchd plist path only meaningful on darwin")
	}
	path := launchdPlistPath()
	if !strings.HasSuffix(path, "Library/LaunchAgents/com.naozhi.naozhi.plist") {
		t.Errorf("unexpected plist path: %s", path)
	}
}

func TestGenerateSystemdUnit(t *testing.T) {
	unit := generateSystemdUnit("/usr/local/bin/naozhi", "/home/app/.naozhi/config.yaml", "app", "/home/app")

	if !strings.Contains(unit, `ExecStart="/usr/local/bin/naozhi" --config "/home/app/.naozhi/config.yaml"`) {
		t.Error("ExecStart line missing or malformed")
	}
	if !strings.Contains(unit, "WorkingDirectory=/home/app") {
		t.Error("WorkingDirectory missing")
	}
	if !strings.Contains(unit, "User=app") {
		t.Error("User field missing")
	}
	if !strings.Contains(unit, "Environment=HOME=/home/app") {
		t.Error("HOME environment missing")
	}
	if !strings.Contains(unit, "\nEnvironmentFile=-/home/app/.naozhi/env\n") {
		t.Error("EnvironmentFile missing: ${VAR} in config.yaml would stay unexpanded")
	}
	// The service-semantics directives are TestGenerateSystemdUnit_MatchesDeployTemplate's.

	unit = generateSystemdUnit("/opt/my app/naozhi", "/home/user/my config/config.yaml", "user", "/home/user")
	if !strings.Contains(unit, `ExecStart="/opt/my app/naozhi" --config "/home/user/my config/config.yaml"`) {
		t.Errorf("ExecStart does not properly quote paths with spaces:\n%s", unit)
	}
}

// TestGenerateSystemdUnit_MatchesDeployTemplate verifies the installer-
// rendered unit stays in lockstep with deploy/naozhi.service on the
// invariant fields that affect service semantics. Drift between the
// two templates produced the R-series TODO entry "deploy/naozhi.service
// 与 `naozhi install` 渲染的 systemd unit 漂移" — if the installer ever
// emits something the copy-paste deploy file would also need, both
// change together or this test fails. We compare service-semantics
// directives, not user-specific paths (User/WorkingDirectory/ExecStart).
func TestGenerateSystemdUnit_MatchesDeployTemplate(t *testing.T) {
	unit := generateSystemdUnit("/usr/local/bin/naozhi", "/etc/naozhi/config.yaml", "app", "/var/lib/naozhi")

	// Load the deploy file from the repo so drift is detected at test
	// time rather than at deploy time. Path is relative to this test
	// (cmd/naozhi/), go up two to reach the repo root.
	deployBytes, err := os.ReadFile(filepath.Join("..", "..", "deploy", "naozhi.service"))
	if err != nil {
		t.Fatalf("read deploy/naozhi.service: %v", err)
	}
	deployUnit := string(deployBytes)

	// Directives that both templates MUST carry identically. Missing in
	// either path corrupts service semantics: Type=notify is required
	// by main.go's sd_notify call, WatchdogSec catches a hung process;
	// KillMode/SendSIGKILL/TimeoutStopSec let the shims, moved into a
	// shared cgroup, outlive a `systemctl restart`.
	sharedDirectives := []string{
		"Type=notify",
		"NotifyAccess=main",
		"WatchdogSec=120",
		"Restart=always",
		"KillMode=process",
		"SendSIGKILL=no",
		"TimeoutStopSec=5",
		"EnvironmentFile=-",
	}
	for _, d := range sharedDirectives {
		if !strings.Contains(unit, d) {
			t.Errorf("rendered unit missing %q", d)
		}
		if !strings.Contains(deployUnit, d) {
			t.Errorf("deploy/naozhi.service missing %q — drift vs generateSystemdUnit", d)
		}
	}
}

// startLimitSection returns "Unit" or "Service" depending on which section
// the given StartLimit directive appears under, or "" if absent. systemd
// v230+ ignores StartLimit* placed in [Service] (logs a warning), silently
// disabling crash-loop rate-limiting (issue #1496).
func startLimitSection(unit, directive string) string {
	section := ""
	for _, line := range strings.Split(unit, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]"):
			section = strings.Trim(trimmed, "[]")
		case strings.HasPrefix(trimmed, directive+"=") || strings.HasPrefix(trimmed, directive+" "):
			return section
		}
	}
	return ""
}

// TestStartLimitDirectivesInUnitSection guards against the #1496 regression:
// StartLimit* must live in [Unit], not [Service], or systemd ignores them and
// crash-loop rate-limiting never triggers (Restart=always loops forever).
func TestStartLimitDirectivesInUnitSection(t *testing.T) {
	deployBytes, err := os.ReadFile(filepath.Join("..", "..", "deploy", "naozhi.service"))
	if err != nil {
		t.Fatalf("read deploy/naozhi.service: %v", err)
	}
	sources := map[string]string{
		"generateSystemdUnit":   generateSystemdUnit("/usr/local/bin/naozhi", "/etc/naozhi/config.yaml", "app", "/var/lib/naozhi"),
		"deploy/naozhi.service": string(deployBytes),
	}
	for name, unit := range sources {
		for _, directive := range []string{"StartLimitIntervalSec", "StartLimitBurst"} {
			if got := startLimitSection(unit, directive); got != "Unit" {
				t.Errorf("%s: %s in [%s] section, want [Unit]", name, directive, got)
			}
		}
		// The legacy name must not linger anywhere — it would shadow the
		// renamed directive and reintroduce the misplacement.
		if strings.Contains(unit, "StartLimitInterval=") {
			t.Errorf("%s: uses legacy StartLimitInterval=, want StartLimitIntervalSec=", name)
		}
	}
}

func TestGenerateLaunchdPlist(t *testing.T) {
	plist := generateLaunchdPlist("/usr/local/bin/naozhi", "/Users/app/.naozhi/config.yaml", "/Users/app/.naozhi/log")

	if !strings.Contains(plist, "<string>/usr/local/bin/naozhi</string>") {
		t.Error("binary not found in plist")
	}
	if !strings.Contains(plist, "<string>/Users/app/.naozhi/config.yaml</string>") {
		t.Error("config path not found in plist")
	}
	if !strings.Contains(plist, "naozhi.log</string>") {
		t.Error("log path not found in plist")
	}
}

func TestGenerateLaunchdPlistEscapesXML(t *testing.T) {
	plist := generateLaunchdPlist("/opt/my<app>/naozhi", "/home/user&co/config.yaml", "/tmp/log")

	if strings.Contains(plist, "<app>") {
		t.Error("XML special characters not escaped in binary path")
	}
	if !strings.Contains(plist, "&lt;app&gt;") {
		t.Error("expected escaped < and > in binary path")
	}
	if !strings.Contains(plist, "&amp;co") {
		t.Error("expected escaped & in config path")
	}
}

// TestPlanInstallSystemd_DecisionMatrix pins the idempotency contract: the
// planner output must match the (existing-unit × service-active) matrix
// below. Any future change to installSystemd that edits the action list
// should be reflected here or the test flags the drift.
//
// The four rows cover the semantically-distinct cases we care about in
// production:
//  1. Fresh install       — no unit on disk, nothing running
//  2. Re-run on healthy    — unit identical, service up → no-op
//  3. Unit edited          — unit differs, service up → restart
//  4. Orphan unit          — unit on disk but service never started
func TestPlanInstallSystemd_DecisionMatrix(t *testing.T) {
	rendered := "fake-unit-contents-v1"
	missingErr := os.ErrNotExist

	cases := []struct {
		name          string
		existing      string
		existingErr   error
		active        bool
		wantChanged   bool
		wantActive    bool
		wantStepCount int
		wantStep      string // one distinctive step that must appear
	}{
		{
			name:          "fresh install",
			existing:      "",
			existingErr:   missingErr,
			active:        false,
			wantChanged:   true,
			wantActive:    false,
			wantStepCount: 4, // write + daemon-reload + enable + start
			wantStep:      "systemctl start naozhi",
		},
		{
			name:          "re-run on healthy",
			existing:      rendered,
			existingErr:   nil,
			active:        true,
			wantChanged:   false,
			wantActive:    true,
			wantStepCount: 3, // skip + enable + skip-restart
			wantStep:      "skip: service active and unit unchanged",
		},
		{
			name:          "unit edited while running",
			existing:      "fake-unit-contents-v0",
			existingErr:   nil,
			active:        true,
			wantChanged:   true,
			wantActive:    true,
			wantStepCount: 4, // write + daemon-reload + enable + restart
			wantStep:      "systemctl restart naozhi",
		},
		{
			name:          "orphan unit present but stopped",
			existing:      rendered,
			existingErr:   nil,
			active:        false,
			wantChanged:   false,
			wantActive:    false,
			wantStepCount: 3, // skip + enable + start
			wantStep:      "systemctl start naozhi",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan := planInstallSystemd(rendered, tc.existing, tc.existingErr, tc.active, false)
			if plan.UnitChanged != tc.wantChanged {
				t.Errorf("UnitChanged = %t, want %t", plan.UnitChanged, tc.wantChanged)
			}
			if plan.ServiceActive != tc.wantActive {
				t.Errorf("ServiceActive = %t, want %t", plan.ServiceActive, tc.wantActive)
			}
			steps := plan.steps()
			if len(steps) != tc.wantStepCount {
				t.Errorf("step count = %d, want %d; steps=%v", len(steps), tc.wantStepCount, steps)
			}
			found := false
			for _, s := range steps {
				if s == tc.wantStep {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("step %q not in plan; got %v", tc.wantStep, steps)
			}
		})
	}
}

// TestPlanInstallSystemd_ReadErrorIsTreatedAsChanged verifies the defensive
// path: if os.ReadFile fails for any reason other than IsNotExist (e.g.
// EACCES after an operator chmod'd the unit file), we still treat the unit
// as changed so the installer re-writes a known-good file rather than
// silently leaving a corrupted one in place.
func TestPlanInstallSystemd_ReadErrorIsTreatedAsChanged(t *testing.T) {
	plan := planInstallSystemd("rendered", "partial-or-unreadable", os.ErrPermission, false, false)
	if !plan.UnitChanged {
		t.Error("ReadFile error must yield UnitChanged=true so the installer re-writes")
	}
}

// TestPlanInstallSystemd_ForceOverridesByteEquality locks down the only
// behavioral contract of the -force flag: even when the rendered unit is
// byte-identical to what's on disk, force=true must promote UnitChanged so
// daemon-reload + the final restart/start hop still fire. Used to push a
// binary swap through when the unit file happens not to churn.
func TestPlanInstallSystemd_ForceOverridesByteEquality(t *testing.T) {
	// Identical bytes, no read error, service active — without force this
	// would be a no-op plan.
	plan := planInstallSystemd("same", "same", nil, true, true)
	if !plan.UnitChanged {
		t.Error("force=true must set UnitChanged even when rendered == existing")
	}
	if !plan.ServiceActive {
		t.Error("ServiceActive must be preserved through the force path")
	}

	// Control: same inputs with force=false must still report UnitChanged=false.
	plan = planInstallSystemd("same", "same", nil, true, false)
	if plan.UnitChanged {
		t.Error("force=false + identical bytes must keep UnitChanged=false")
	}
}

// TestServiceSubcmdHelper is the child of TestServiceCommands_LookOnly: the
// commands under test exit the process.
func TestServiceSubcmdHelper(t *testing.T) {
	args := os.Getenv("NAOZHI_TEST_SERVICE_ARGS")
	if args == "" {
		t.Skip("child process of TestServiceCommands_LookOnly")
	}
	argv := strings.Fields(args)
	findSubcmd(argv[0]).run(argv[1:])
}

// Asking what install would do, or how uninstall is used, must leave the
// service and its plist alone.
func TestServiceCommands_LookOnly(t *testing.T) {
	cases := []struct {
		name, args, wantOut string
		darwinOnly          bool
	}{
		{"install dry run", "install -dry-run", "actions that would run:", true},
		{"uninstall help", "uninstall --help", "Usage: naozhi uninstall", false},
		{"uninstall stray argument", "uninstall now", "takes no arguments", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.darwinOnly && runtime.GOOS != "darwin" {
				t.Skip("launchd only")
			}
			home, bin := t.TempDir(), t.TempDir()
			calls := filepath.Join(bin, "calls")
			for _, tool := range []string{"launchctl", "systemctl"} {
				script := "#!/bin/sh\necho \"$0 $*\" >> " + calls + "\n"
				if err := os.WriteFile(filepath.Join(bin, tool), []byte(script), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			plist := filepath.Join(home, "Library", "LaunchAgents", launchdLabel+".plist")
			for path, body := range map[string]string{
				plist: "hand-edited",
				filepath.Join(home, ".naozhi", "config.yaml"): "{}\n",
			} {
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			cmd := exec.Command(os.Args[0], "-test.run=^TestServiceSubcmdHelper$")
			cmd.Env = append(os.Environ(), "HOME="+home, "SUDO_USER=",
				"PATH="+bin+":/usr/bin:/bin", "NAOZHI_TEST_SERVICE_ARGS="+tc.args)
			out, _ := cmd.CombinedOutput()

			if !strings.Contains(string(out), tc.wantOut) {
				t.Errorf("output lacks %q:\n%s", tc.wantOut, out)
			}
			if got, err := os.ReadFile(plist); err != nil || string(got) != "hand-edited" {
				t.Errorf("plist touched: %q, %v", got, err)
			}
			if got, err := os.ReadFile(calls); err == nil {
				t.Errorf("service manager called:\n%s", got)
			}
		})
	}
}
