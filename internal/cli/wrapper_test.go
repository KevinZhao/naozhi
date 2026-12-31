package cli

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestCandidatePaths_ContainsNativeInstaller(t *testing.T) {
	t.Parallel()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}

	paths := candidatePaths("claude")
	if len(paths) == 0 {
		t.Fatal("expected at least one candidate path")
	}

	expected := filepath.Join(home, ".local", "bin", "claude")
	if paths[0] != expected {
		t.Errorf("first candidate should be native installer path, got %q, want %q", paths[0], expected)
	}
}

// NOT t.Parallel() — mutates process-global env (NVM_BIN etc).
func TestNpmGlobalBinDirs_EnvDerived(t *testing.T) {
	// Clear the env vars npmGlobalBinDirs reads so the host's real toolchain
	// doesn't perturb assertions.
	for _, k := range []string{"NVM_BIN", "NPM_CONFIG_PREFIX", "N_PREFIX", "VOLTA_HOME"} {
		t.Setenv(k, "") // restores the host value on cleanup
		_ = os.Unsetenv(k)
	}

	t.Setenv("NVM_BIN", "/x/nvm/versions/node/v22.0.0/bin")
	t.Setenv("NPM_CONFIG_PREFIX", "/x/npmprefix")
	t.Setenv("VOLTA_HOME", "/x/volta")

	dirs := npmGlobalBinDirs("/home/tester")
	want := map[string]bool{
		"/x/nvm/versions/node/v22.0.0/bin": false, // NVM_BIN verbatim
		"/x/npmprefix/bin":                 false, // NPM_CONFIG_PREFIX + /bin
		"/x/volta/bin":                     false, // VOLTA_HOME + /bin
		"/home/tester/.npm-global/bin":     false, // static user prefix
	}
	for _, d := range dirs {
		if _, ok := want[d]; ok {
			want[d] = true
		}
	}
	for d, found := range want {
		if !found {
			t.Errorf("npmGlobalBinDirs missing expected dir %q; got %v", d, dirs)
		}
	}
	// NVM_BIN must come before static fallbacks (env is more specific).
	if len(dirs) == 0 || dirs[0] != "/x/nvm/versions/node/v22.0.0/bin" {
		t.Errorf("env-derived NVM_BIN should rank first; got %v", dirs)
	}
}

// NOT t.Parallel() — mutates process-global env.
func TestNpmGlobalBinDirs_Dedup(t *testing.T) {
	for _, k := range []string{"NVM_BIN", "NPM_CONFIG_PREFIX", "N_PREFIX", "VOLTA_HOME"} {
		t.Setenv(k, "") // restores the host value on cleanup
		_ = os.Unsetenv(k)
	}
	// NVM_BIN equal to the ~/.npm-global/bin static entry → must appear once.
	t.Setenv("NVM_BIN", "/home/tester/.npm-global/bin")
	dirs := npmGlobalBinDirs("/home/tester")
	count := 0
	for _, d := range dirs {
		if d == "/home/tester/.npm-global/bin" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("duplicate dir not deduped: appeared %d times in %v", count, dirs)
	}
}

// TestCandidatePaths_CodexIncludesNpmGlobal pins that an npm-global backend
// name composes against the npm-global bin dirs so codex detection no longer
// depends solely on the service $PATH.
func TestCandidatePaths_CodexIncludesNpmGlobal(t *testing.T) {
	t.Setenv("NVM_BIN", "/x/node/bin")

	paths := candidatePaths("codex")
	want := filepath.Join("/x/node/bin", "codex")
	found := false
	for _, p := range paths {
		if p == want {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("candidatePaths(codex) missing npm-global path %q; got %v", want, paths)
	}
}

// NOT t.Parallel() — mutates process-global env PATH/HOME via os.Setenv.
// Parallel siblings reading PATH (e.g., exec.LookPath) would see torn
// state across the deferred restore window. Serial only.
//
// R249-SEC-7 (#920): the historical bare-name fallback let exec.Command
// re-resolve through the live PATH at spawn time, opening a PATH-poisoning
// window between detect and exec. detectCLI now returns "" when neither
// candidatePaths nor exec.LookPath finds the binary; callers (NewWrapper,
// DetectBackendsCtx) already handle empty paths gracefully (Probe
// short-circuits, dashboard marks unavailable, exec.Command surfaces a
// clear error at spawn time instead of launching whatever happens to be
// on PATH at exec time).
func TestDetectCLI_ReturnsEmptyWhenNothingFound(t *testing.T) {
	// candidatePaths uses "claude" for any non-"kiro" backend,
	// so we test with a name unlikely to exist via PATH lookup
	origPath := os.Getenv("PATH")
	os.Setenv("PATH", "")
	defer os.Setenv("PATH", origPath)

	// Use a temp HOME with no .local/bin to avoid native installer hit
	origHome := os.Getenv("HOME")
	os.Setenv("HOME", t.TempDir())
	defer os.Setenv("HOME", origHome)

	result := detectCLI("claude")
	// With empty PATH and no files, must return "" rather than the bare
	// basename — the bare name re-resolves through live PATH at exec time
	// and opens a PATH-poisoning vector.
	if result != "" {
		t.Errorf("expected empty fallback, got %q", result)
	}
}

// NOT t.Parallel() — uses t.Setenv to point PATH/HOME at a fake-binary
// fixture, which Go test forbids combining with parallel mode.
//
// R249-SEC-7 (#920): detectCLI now returns "" when neither candidatePaths
// nor exec.LookPath finds the binary, so a CI runner without a real claude
// install legitimately produces an empty CLIPath. Stage a fake claude in a
// temp PATH dir so we exercise the actual contract — NewWrapper threads
// detectCLI's resolved absolute path into CLIPath — without depending on
// the host having claude on its real PATH.
func TestNewWrapper_EmptyPathAutoDetects(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: skipped in -short")
	}
	dir := t.TempDir()
	fakeCLI := filepath.Join(dir, "claude")
	if err := os.WriteFile(fakeCLI, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir()) // avoid native installer hit at ~/.local/bin/claude
	t.Setenv("PATH", dir)

	w := NewWrapperLazy("", &ClaudeProtocol{}, "claude")
	if w.CLIPath == "" {
		t.Error("auto-detect should produce a non-empty path when binary exists on PATH")
	}
}

// TestNewWrapper_UnavailableBinaryLeavesVersionEmpty locks in the contract
// main.go relies on for R55-QUAL-001: when the configured binary is
// missing (or --version crashes), NewWrapper returns a wrapper with
// CLIVersion=="". main.go surfaces this as a startup Warn (non-default
// backend) or a fatal Error (default backend). If a future refactor
// populates CLIVersion with a placeholder or defaults-on-error, that
// detection path silently breaks — this test is the tripwire.
// TestNewWrapper_DisplayNameMatchesNormalizedID locks the R228-ARCH-15
// contract: NewWrapper feeds the post-normalize id (case-folded,
// whitespace-trimmed) into backendDisplayName so case variants like
// "Kiro"/"KIRO" surface as "kiro" instead of leaking the raw operator
// string. Pre-fix the default arm received the raw value, so "Kiro"
// rendered as "Kiro" while "kiro" rendered as "kiro" — same backend,
// two display labels in dashboard chips.
func TestNewWrapper_DisplayNameMatchesNormalizedID(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in            string
		wantBackendID string
		wantCLIName   string
	}{
		{"kiro", "kiro", "kiro"},
		{"Kiro", "kiro", "kiro"},
		{"KIRO", "kiro", "kiro"},
		{"  kiro  ", "kiro", "kiro"},
		{"Claude", "claude", "claude-code"},
		{"", "claude", "claude-code"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.in, func(t *testing.T) {
			t.Parallel()
			w := NewWrapperLazy("/definitely/not/a/real/path/claude-xyz", &ClaudeProtocol{}, tc.in)
			if w.BackendID != tc.wantBackendID {
				t.Errorf("BackendID = %q, want %q", w.BackendID, tc.wantBackendID)
			}
			if w.CLIName != tc.wantCLIName {
				t.Errorf("CLIName = %q, want %q", w.CLIName, tc.wantCLIName)
			}
		})
	}
}

func TestNewWrapper_UnavailableBinaryLeavesVersionEmpty(t *testing.T) {
	t.Parallel()
	// Use an absolute path that cannot exist so Probe's exec.Command fails
	// immediately with ENOENT. We intentionally do not tamper with PATH or
	// HOME here because Probe runs --version against the given path without
	// falling back; a non-existent absolute path is the clearest way to
	// simulate "binary not installed".
	w := NewWrapperLazy("/definitely/not/a/real/path/claude-xyz", &ClaudeProtocol{}, "claude")
	if v := w.Probe(context.Background()); v != "" {
		t.Errorf("Probe for missing binary should return empty, got %q", v)
	}
	if w.CLIVersion != "" {
		t.Errorf("CLIVersion for missing binary should be empty, got %q", w.CLIVersion)
	}
	// BackendID and CLIName must still be populated so the dashboard can
	// render the configured backend as "unavailable" instead of dropping
	// it from the list entirely.
	if w.BackendID != "claude" {
		t.Errorf("BackendID = %q, want %q", w.BackendID, "claude")
	}
	if w.CLIName != "claude-code" {
		t.Errorf("CLIName = %q, want %q", w.CLIName, "claude-code")
	}
}

// TestWrapper_Probe_CtxCancelled pins that Probe respects an
// already-cancelled context: the underlying exec.CommandContext fails
// immediately, CLIVersion is set to "" (unchanged from zero), and
// the call returns "" rather than blocking 5s. R241-ARCH-1.
func TestWrapper_Probe_CtxCancelled(t *testing.T) {
	t.Parallel()
	w := NewWrapperLazy("/definitely/not/a/real/path/claude-xyz", &ClaudeProtocol{}, "claude")
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // pre-cancel
	v := w.Probe(ctx)
	if v != "" {
		t.Errorf("Probe with cancelled ctx must return empty, got %q", v)
	}
	if w.CLIVersion != "" {
		t.Errorf("Probe with cancelled ctx must not populate CLIVersion, got %q", w.CLIVersion)
	}
}

// A bare name in cli.path passes the --version probe but is refused at spawn,
// so it has to become an absolute path up front, also when $PATH (launchd's)
// lacks the install dir.
func TestResolveCLIPath_BareName(t *testing.T) {
	home := t.TempDir()
	const name = "naozhi-test-cli"
	want := filepath.Join(home, ".local", "bin", name)
	if err := os.MkdirAll(filepath.Dir(want), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(want, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)

	for _, path := range []string{"/usr/bin:/bin", filepath.Dir(want) + ":/usr/bin:/bin"} {
		t.Setenv("PATH", path)
		if got := ResolveCLIPath(name, "claude"); got != want {
			t.Errorf("PATH=%s: ResolveCLIPath(%q) = %q, want %q", path, name, got, want)
		}
	}
	for in, want := range map[string]string{
		"naozhi-test-missing": "naozhi-test-missing",
		"./" + name:           "./" + name,
		"~/bin/" + name:       filepath.Join(home, "bin", name),
	} {
		if got := ResolveCLIPath(in, "claude"); got != want {
			t.Errorf("ResolveCLIPath(%q) = %q, want %q", in, got, want)
		}
	}
}
