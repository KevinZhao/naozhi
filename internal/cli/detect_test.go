package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestParseVersionOutput pins the parser against the two known --version
// formats (claude, kiro) plus failure / edge cases. Without this, kiro's
// "kiro-cli 2.3.0" output silently degraded to empty version string,
// which `cli backend version probe failed` masked at runtime. Lives in
// detect_test.go alongside parseVersionOutput's owner (R228-ARCH-16).
func TestParseVersionOutput(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"claude format", "2.1.143 (Claude Code)\n", "2.1.143"},
		{"kiro format", "kiro-cli 2.3.0\n", "2.3.0"},
		{"version-prefix", "version 1.2.3\n", "1.2.3"},
		{"empty", "", ""},
		{"no semver token", "claude (no version available)\n", ""},
		{"trailing whitespace", "  4.5.6   \n", "4.5.6"},
		{"truncate over 32 bytes", "9.9.9-" + strings.Repeat("x", 100), "9.9.9-" + strings.Repeat("x", 26)},
		{"multiline first match wins", "naozhi build\n7.8.9\n", "7.8.9"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := parseVersionOutput(tc.in); got != tc.want {
				t.Errorf("parseVersionOutput(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestDetectVersionCtx_CancelledCtxAbortsPromptly locks R55-QUAL-004's
// ctx plumbing: when the caller's ctx is already cancelled, the probe
// must return immediately instead of waiting out the inner 5s timeout.
//
// We simulate a slow --version binary with a shell script that sleeps
// 10s. Without ctx wiring, the probe would need ≥5s (inner timeout) or
// ≥10s (script). With ctx wiring, an already-cancelled parent returns
// well under 1s.
func TestDetectVersionCtx_CancelledCtxAbortsPromptly(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}

	dir := t.TempDir()
	slow := filepath.Join(dir, "slow-cli")
	script := "#!/bin/sh\nsleep 10\n"
	if err := os.WriteFile(slow, []byte(script), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // immediate cancel — mimics SIGTERM during startup

	start := time.Now()
	version := detectVersionCtx(ctx, slow)
	elapsed := time.Since(start)

	// With a cancelled parent ctx, exec.CommandContext should kill the
	// child almost immediately; allow generous slack for slow CI, but
	// assert well under the inner 5s cap and the script's 10s sleep.
	if elapsed > 2*time.Second {
		t.Errorf("cancelled ctx probe took %v; want <2s (ctx not wired)", elapsed)
	}
	// The binary never printed a version string, so we expect empty.
	if version != "" {
		t.Errorf("version = %q; want empty on cancelled probe", version)
	}
}

// A launcher's child survives the kill with the pipe open; the probe returns
// all the same.
func TestDetectVersionCtx_LauncherChildHoldsPipe(t *testing.T) {
	t.Parallel()
	bin := filepath.Join(t.TempDir(), "launcher")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nsleep 15 &\nwait\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Long enough for the script to have started its child.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	if v := detectVersionCtx(ctx, bin); v != "" {
		t.Errorf("version = %q", v)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("returned after %v", d)
	}
}

// TestDetectBackendsCtx_CancelledCtxStillReturnsSlice verifies that even
// when the parent ctx is cancelled, DetectBackendsCtx returns a well-
// formed slice (one entry per knownBackends) with Available=false for
// any that needed a --version call — the function must not panic or
// return nil under a pre-cancelled parent, because main.go's fail-fast
// logic relies on a deterministic response shape.
func TestDetectBackendsCtx_CancelledCtxStillReturnsSlice(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	got := DetectBackendsCtx(ctx)
	if len(got) != len(knownBackends) {
		t.Errorf("DetectBackendsCtx returned %d entries, want %d", len(got), len(knownBackends))
	}
	// Detection still probes disk (os.Stat), so we cannot assert Available
	// is universally false — the test just validates the shape contract.
	for i, info := range got {
		if info.ID == "" {
			t.Errorf("entry[%d] has empty ID", i)
		}
	}
}

// TestDetectCLI_NoBareNamePathPoisoning is the behavioural guard for
// R249-SEC-7 (#920): when neither candidatePaths nor exec.LookPath
// resolves the binary, detectCLI must return "" so the spawn path
// surfaces a clear error instead of letting exec.Command re-resolve
// against the live PATH at fork time. A regression that flipped this
// back to the bare basename ("claude", "kiro-cli") would re-open the
// PATH-poisoning vector. NOT t.Parallel — mutates os.Setenv("PATH").
func TestDetectCLI_NoBareNamePathPoisoning(t *testing.T) {
	origPath := os.Getenv("PATH")
	os.Setenv("PATH", "")
	defer os.Setenv("PATH", origPath)

	origHome := os.Getenv("HOME")
	os.Setenv("HOME", t.TempDir())
	defer os.Setenv("HOME", origHome)

	// Probe every known backend; each must return "" (or an absolute
	// path if the test runner happens to have the binary at a candidate
	// path despite our HOME override). The forbidden value is the bare
	// basename — that is the historical regression path.
	for _, b := range knownBackends {
		got := detectCLI(b.ID)
		bin := b.defaultBinary
		if got == bin {
			t.Errorf("backend %q: detectCLI returned bare basename %q; "+
				"PATH-poisoning vector — must be \"\" or absolute path",
				b.ID, got)
		}
	}
}

// A flag is known when the help names it as a word of its own: a longer flag
// that starts with it, or a bracketed spelling of two flags, is not it.
func TestHelpListsFlag(t *testing.T) {
	t.Parallel()
	const help = `Usage: claude [options] [command] [prompt]

Options:
  --append-system-prompt <prompt>       Add text to the end of the default
                                        system prompt
  --bare                                Minimal mode: skips
                                        --system-prompt[-file],
                                        --append-system-prompt[-file], --add-dir
  -p, --print                           Print response and exit
  --system-prompt-snapshot <on|off>     Record the system prompt once per
                                        conversation
  -v, --version                         Output the version number
`
	cases := []struct {
		name, help, flag string
		want             bool
	}{
		{"defined", help, "--system-prompt-snapshot", true},
		{"defined after a short form", help, "--print", true},
		{"only the start of longer flags", help, "--system-prompt", false},
		{"not in an older CLI's help", strings.Replace(help, "--system-prompt-snapshot <on|off>", "--other <on|off>", 1), "--system-prompt-snapshot", false},
		{"no help", "", "--system-prompt-snapshot", false},
	}
	for _, c := range cases {
		if got := helpListsFlag(c.help, c.flag); got != c.want {
			t.Errorf("%s: helpListsFlag(%q) = %v, want %v", c.name, c.flag, got, c.want)
		}
	}
}

// KnowsFlag asks the binary at the wrapper's path. Whatever keeps it from an
// answer (no binary, a failing one, one that hangs) reads as a flag not
// known, the side on which the caller's session still starts.
func TestKnowsFlag(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	dir := t.TempDir()
	script := func(name, body string) *Wrapper {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
		return &Wrapper{CLIPath: path}
	}
	const flag = "--system-prompt-snapshot"
	// Each prints its help only when asked for it.
	newer := script("newer", `[ "$1" = --help ] && printf '  --system-prompt <prompt>  x\n  --system-prompt-snapshot <on|off>  y\n'`+"\n")
	older := script("older", `[ "$1" = --help ] && printf '  --system-prompt <prompt>  x\n'`+"\n")
	failing := script("failing", `printf '  --system-prompt-snapshot <on|off>  y\n'; exit 1`+"\n")
	hanging := script("hanging", "sleep 10\n")
	ctx := context.Background()
	// macOS scans a new executable on its first run, which on a loaded machine
	// can outlast KnowsFlag's own bound.
	_ = exec.Command(newer.CLIPath, "--help").Run()
	if !newer.KnowsFlag(ctx, flag) {
		t.Error("a CLI whose help defines the flag: not known")
	}
	for name, w := range map[string]*Wrapper{"an older CLI": older, "a failing CLI": failing,
		"no binary": {CLIPath: filepath.Join(dir, "absent")}, "no path": {}, "no wrapper": nil} {
		if w.KnowsFlag(ctx, flag) {
			t.Errorf("%s: the flag is known", name)
		}
	}
	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if hanging.KnowsFlag(short, flag) {
		t.Error("a CLI that hangs: the flag is known")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("a CLI that hangs held the probe %v", d)
	}
	done, cancel := context.WithCancel(ctx)
	cancel()
	if newer.KnowsFlag(done, flag) {
		t.Error("asked on a context already ended")
	}
}
