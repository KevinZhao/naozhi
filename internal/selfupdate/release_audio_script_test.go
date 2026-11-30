package selfupdate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// scripts/release-audio.sh decides at release time whether the meeting-audio
// helper is rebuilt or carried over from the previous release. Only a tag push
// runs it for real, and its plan and check run on Linux there, so they run
// here too, on every platform CI tests: against a made-up previous release in
// a directory (RELEASE_AUDIO_FROM_DIR: no network, no gh, no swift). What plan
// carries over is held to the check a client makes of it (verifyChecksum).
//
// The made-up release is unsigned, which release-sign verify lets through
// while trustedSigKeys is empty. Once a key is embedded plan refuses it ("does
// not pass release-sign verify") and this fixture has to be signed.

const audioFromTag = "v0.0.1"

var (
	audioArches = []string{"arm64", "amd64"}
	audioInputs = []string{"tools/naozhi-audio", "scripts/release-audio.sh", ".github/workflows/release.yml"}
)

func audioAsset(arch string) string { return "naozhi-audio-darwin-" + arch }

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

type audioScript struct {
	t    *testing.T
	root string
}

// newAudioScript finds the checkout the test runs in. Where the script cannot
// run (no bash or git, not a git checkout, its inputs edited but not
// committed) the test is skipped, except in CI, where a skip would hide that
// the script was never run on Linux.
func newAudioScript(t *testing.T) *audioScript {
	t.Helper()
	unusable := func(format string, args ...any) {
		t.Helper()
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatalf(format, args...)
		}
		t.Skipf(format, args...)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	s := &audioScript{t: t, root: filepath.Join(wd, "..", "..")}
	for _, tool := range []string{"bash", "git", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			unusable("release-audio.sh needs %s: %v", tool, err)
		}
	}
	dirty, err := exec.Command("git", append([]string{"-C", s.root, "status", "--porcelain", "--"}, audioInputs...)...).Output()
	if err != nil {
		unusable("not a git checkout: %v", err)
	}
	if len(dirty) > 0 {
		unusable("the fingerprint's inputs differ from HEAD, which the script refuses to describe:\n%s", dirty)
	}
	return s
}

// run calls the script with env added to an environment cleared of what CI or
// a shell may have set for it.
func (s *audioScript) run(env []string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", append([]string{filepath.Join(s.root, "scripts", "release-audio.sh")}, args...)...)
	cmd.Dir = s.root
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "RELEASE_AUDIO_") || strings.HasPrefix(kv, "GITHUB_OUTPUT=") || strings.HasPrefix(kv, "GITHUB_REF_NAME=") {
			continue
		}
		cmd.Env = append(cmd.Env, kv)
	}
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (s *audioScript) fingerprint(arch string) string {
	s.t.Helper()
	out, err := s.run(nil, "fingerprint", arch)
	if err != nil {
		s.t.Fatalf("fingerprint %s: %v\n%s", arch, err, out)
	}
	return strings.TrimSpace(out)
}

func (s *audioScript) write(path, content string) {
	s.t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		s.t.Fatal(err)
	}
}

// fingerprintFile is the file a release ships beside a helper. The next
// release's script reads the previous release's, so its lines are a format
// kept across versions; this spells them out rather than asking the script.
func (s *audioScript) fingerprintFile(arch, fingerprint string, helper []byte) string {
	s.t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "naozhi-audio-fingerprint-v1\nfingerprint %s\narch %s\n", fingerprint, arch)
	for _, p := range audioInputs {
		id, err := exec.Command("git", "-C", s.root, "rev-parse", "HEAD:"+p).Output()
		if err != nil {
			s.t.Fatalf("git rev-parse HEAD:%s: %v", p, err)
		}
		fmt.Fprintf(&b, "%s %s\n", p, strings.TrimSpace(string(id)))
	}
	fmt.Fprintf(&b, "sha256 %s\nbuilt %s 0000000000000000000000000000000000000000\nswift test\nxcode test\n", sha256Hex(helper), audioFromTag)
	return b.String()
}

// previousRelease makes the assets of a release that published both helpers
// with fingerprints of this commit.
func (s *audioScript) previousRelease() string {
	s.t.Helper()
	dir := s.t.TempDir()
	for _, arch := range audioArches {
		helper := []byte("helper bytes for " + arch)
		s.write(filepath.Join(dir, audioAsset(arch)), string(helper))
		s.write(filepath.Join(dir, audioAsset(arch)+".fingerprint"), s.fingerprintFile(arch, s.fingerprint(arch), helper))
	}
	s.write(filepath.Join(dir, "naozhi-linux-amd64"), "naozhi")
	s.listChecksums(dir)
	return dir
}

// listChecksums writes dir's checksums.txt over every other file in it.
func (s *audioScript) listChecksums(dir string) {
	s.t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		s.t.Fatal(err)
	}
	var b strings.Builder
	for _, e := range entries {
		if e.Name() == "checksums.txt" {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			s.t.Fatal(err)
		}
		fmt.Fprintf(&b, "%s  %s\n", sha256Hex(body), e.Name())
	}
	s.write(filepath.Join(dir, "checksums.txt"), b.String())
}

// plan runs `plan` against the release in from and returns the two lists it
// wrote to $GITHUB_OUTPUT, the directory it put reused helpers in, and its log.
func (s *audioScript) plan(from string) (build, reused, out, log string) {
	s.t.Helper()
	tmp := s.t.TempDir()
	out = filepath.Join(tmp, "dist")
	output := filepath.Join(tmp, "github_output")
	log, err := s.run([]string{
		"RELEASE_AUDIO_FROM=" + audioFromTag,
		"RELEASE_AUDIO_FROM_DIR=" + from,
		"GITHUB_OUTPUT=" + output,
		"GITHUB_REF_NAME=v0.0.2",
	}, "plan", out)
	if err != nil {
		s.t.Fatalf("plan: %v\n%s", err, log)
	}
	written, err := os.ReadFile(output)
	if err != nil {
		s.t.Fatalf("plan wrote no outputs: %v\n%s", err, log)
	}
	for _, line := range strings.Split(string(written), "\n") {
		if v, ok := strings.CutPrefix(line, "build="); ok {
			build = v
		}
		if v, ok := strings.CutPrefix(line, "reused="); ok {
			reused = v
		}
	}
	return build, reused, out, log
}

func (s *audioScript) files(dir string) string {
	s.t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		s.t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return strings.Join(names, " ")
}

func TestReleaseAudioScript_Fingerprint(t *testing.T) {
	s := newAudioScript(t)
	arm, amd := s.fingerprint("arm64"), s.fingerprint("amd64")
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(arm) {
		t.Fatalf("fingerprint arm64 = %q, want a SHA-256", arm)
	}
	if arm == amd {
		t.Fatalf("both architectures have fingerprint %s", arm)
	}
	if out, err := s.run(nil, "fingerprint", "riscv64"); err == nil {
		t.Fatalf("fingerprint of an unknown architecture succeeded: %s", out)
	}
}

func TestReleaseAudioScript_PlanReusesAndCheckHolds(t *testing.T) {
	s := newAudioScript(t)
	from := s.previousRelease()
	build, reused, out, log := s.plan(from)
	if build != `[]` || reused != `["arm64","amd64"]` {
		t.Fatalf("build=%s reused=%s, want both reused\n%s", build, reused, log)
	}

	// The release job's checksums.txt, and the client's check against it.
	var sums bytes.Buffer
	for _, arch := range audioArches {
		name := audioAsset(arch)
		helper, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		if want := "helper bytes for " + arch; string(helper) != want {
			t.Fatalf("%s = %q, want the previous release's %q", name, helper, want)
		}
		line, err := os.ReadFile(filepath.Join(out, name+".sha256"))
		if err != nil {
			t.Fatal(err)
		}
		if want := sha256Hex(helper) + "  " + name + "\n"; string(line) != want {
			t.Fatalf("%s.sha256 = %q, want %q", name, line, want)
		}
		sums.Write(line)
		fp, err := os.ReadFile(filepath.Join(out, name+".fingerprint"))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&sums, "%s  %s.fingerprint\n", sha256Hex(fp), name)
	}
	sumPath := filepath.Join(t.TempDir(), "checksums.txt")
	s.write(sumPath, sums.String())
	for _, arch := range audioArches {
		if err := verifyChecksum(filepath.Join(out, audioAsset(arch)), sumPath, audioAsset(arch)); err != nil {
			t.Fatalf("a client would refuse the reused %s: %v", audioAsset(arch), err)
		}
	}

	if log, err := s.run(nil, "check", out); err != nil {
		t.Fatalf("check refused what plan reused: %v\n%s", err, log)
	}

	// check is the release job's hard gate: a helper that is not this
	// commit's, or a missing file, must stop it.
	fp := filepath.Join(out, audioAsset("amd64")+".fingerprint")
	s.write(fp, s.fingerprintFile("amd64", strings.Repeat("0", 64), []byte("helper bytes for amd64")))
	if log, err := s.run(nil, "check", out); err == nil || !strings.Contains(log, "is not this commit's") {
		t.Fatalf("check accepted a fingerprint of another commit (err=%v)\n%s", err, log)
	}
	if err := os.Remove(fp); err != nil {
		t.Fatal(err)
	}
	if log, err := s.run(nil, "check", out); err == nil || !strings.Contains(log, "is missing") {
		t.Fatalf("check accepted a set without %s (err=%v)\n%s", filepath.Base(fp), err, log)
	}
}

func TestReleaseAudioScript_PlanBuildsWhatItCannotReuse(t *testing.T) {
	s := newAudioScript(t)
	arm, amd := audioAsset("arm64"), audioAsset("amd64")

	t.Run("inputs changed for one architecture", func(t *testing.T) {
		from := s.previousRelease()
		fp := filepath.Join(from, arm+".fingerprint")
		body, err := os.ReadFile(fp)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(body), "\n")
		for i, line := range lines {
			switch {
			case strings.HasPrefix(line, "fingerprint "):
				lines[i] = "fingerprint " + strings.Repeat("1", 64)
			case strings.HasPrefix(line, "tools/naozhi-audio "):
				lines[i] = "tools/naozhi-audio " + strings.Repeat("2", 40)
			}
		}
		s.write(fp, strings.Join(lines, "\n"))
		s.listChecksums(from)

		build, reused, out, log := s.plan(from)
		if build != `["arm64"]` || reused != `["amd64"]` {
			t.Fatalf("build=%s reused=%s, want arm64 built and amd64 reused\n%s", build, reused, log)
		}
		if want := "building on macOS: changed since " + audioFromTag + ": tools/naozhi-audio"; !strings.Contains(log, want) {
			t.Fatalf("log does not say %q:\n%s", want, log)
		}
		if got, want := s.files(out), amd+" "+amd+".fingerprint "+amd+".sha256"; got != want {
			t.Fatalf("reused files = %q, want %q", got, want)
		}
	})

	// The shape of a release made before fingerprints existed.
	t.Run("previous release has no fingerprints", func(t *testing.T) {
		from := s.previousRelease()
		for _, name := range []string{arm, amd} {
			if err := os.Remove(filepath.Join(from, name+".fingerprint")); err != nil {
				t.Fatal(err)
			}
		}
		s.listChecksums(from)
		build, reused, out, log := s.plan(from)
		if build != `["arm64","amd64"]` || reused != `[]` {
			t.Fatalf("build=%s reused=%s, want both built\n%s", build, reused, log)
		}
		if want := audioFromTag + " publishes no " + arm + ".fingerprint"; !strings.Contains(log, want) {
			t.Fatalf("log does not say %q:\n%s", want, log)
		}
		if got := s.files(out); got != "" {
			t.Fatalf("plan left %q for a release that reuses nothing", got)
		}
	})

	t.Run("helper is not the one checksums.txt lists", func(t *testing.T) {
		from := s.previousRelease()
		s.write(filepath.Join(from, amd), "other bytes")
		build, reused, _, log := s.plan(from)
		if build != `["amd64"]` || reused != `["arm64"]` {
			t.Fatalf("build=%s reused=%s, want amd64 built and arm64 reused\n%s", build, reused, log)
		}
		if want := amd + " of " + audioFromTag + " does not match its checksums.txt"; !strings.Contains(log, want) {
			t.Fatalf("log does not say %q:\n%s", want, log)
		}
	})
}
