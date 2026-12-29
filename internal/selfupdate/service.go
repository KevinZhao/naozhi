package selfupdate

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// resolveTrustedBin returns an absolute path to a system binary, preferring
// canonical locations over exec.LookPath: self-update shells out with
// privilege, and a poisoned PATH could inject a replacement binary (#652).
// Resolution is cached per name.
func resolveTrustedBin(name string) string {
	c := trustedBinCache(name)
	c.once.Do(func() {
		for _, p := range []string{
			"/usr/bin/" + name,
			"/bin/" + name,
			"/usr/sbin/" + name,
			"/sbin/" + name,
		} {
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				c.path = p
				return
			}
		}
		// Last resort for non-standard layouts, at the cost of trusting PATH.
		if p, err := exec.LookPath(name); err == nil {
			c.path = p
			return
		}
		c.path = name // bare name; exec.Command will surface the failure
	})
	return c.path
}

type binCacheEntry struct {
	once sync.Once
	path string
}

var (
	binCacheMu sync.Mutex
	binCache   = map[string]*binCacheEntry{}
)

func trustedBinCache(name string) *binCacheEntry {
	binCacheMu.Lock()
	defer binCacheMu.Unlock()
	if e, ok := binCache[name]; ok {
		return e
	}
	e := &binCacheEntry{}
	binCache[name] = e
	return e
}

// RestartService attempts to restart the naozhi system service after a
// binary replacement. On Linux it calls systemctl; on macOS it reloads
// the launchd plist. A non-running service is a no-op (not an error).
func RestartService(ctx context.Context) error {
	switch runtime.GOOS {
	case "linux":
		return restartSystemd(ctx)
	case "darwin":
		// The external upgrader is not the job, so the label comes from
		// serviceLaunchdLabel, which also finds a job by the binary it runs.
		return relaunchLaunchd(ctx, serviceLaunchdLabel())
	default:
		return fmt.Errorf("service restart not supported on %s — restart manually", runtime.GOOS)
	}
}

// RestartServiceNoWait triggers a restart and returns once the job is accepted,
// WITHOUT polling for active. It is the IN-PROCESS primitive: the caller is
// the process being restarted, so an is-active poll would see us still active,
// falsely confirm, and be killed mid-confirmation; Restart=always brings the
// new binary up. Returns ErrRestartUnsupported when no service manages THIS
// process: a nil there left update.mode auto on PhaseRestarting forever with
// the old binary running. Indirected through restartServiceNoWaitFn so tests
// can refuse the (self-killing) call.
func RestartServiceNoWait(ctx context.Context) error {
	return restartServiceNoWaitFn(ctx)
}

// restartServiceNoWaitFn is the injectable implementation of
// RestartServiceNoWait; tests that swap it must not run in parallel.
var restartServiceNoWaitFn = restartServiceNoWait

func restartServiceNoWait(context.Context) error {
	switch runtime.GOOS {
	case "linux":
		return restartSystemdNoWait()
	case "darwin":
		if !ServiceManagesThisProcess() {
			return ErrRestartUnsupported
		}
		return restartLaunchd()
	default:
		return fmt.Errorf("service restart not supported on %s — restart manually", runtime.GOOS)
	}
}

// restartSystemdNoWait issues `systemctl restart --no-block`. Gated on
// ServiceManagesThisProcess: from a process the unit does NOT run it would
// restart the system service and leave the caller stuck on "restarting".
func restartSystemdNoWait() error {
	if !ServiceManagesThisProcess() {
		return ErrRestartUnsupported
	}
	if out, err := exec.Command(resolveTrustedBin("systemctl"), "restart", "--no-block", "naozhi").CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl restart --no-block naozhi: %w\n%s", err, out)
	}
	return nil
}

// systemdUnitActive reports whether `systemctl is-active --quiet naozhi` exits
// 0. Indirected for tests; mutable package state with no lock, so tests that
// swap or read it MUST NOT call t.Parallel().
var systemdUnitActive = func() bool {
	return exec.Command(resolveTrustedBin("systemctl"), "is-active", "--quiet", "naozhi").Run() == nil
}

// ServiceRunning reports whether A naozhi service is active on this host — the
// EXTERNAL upgrader's question. It says nothing about whether that service
// runs the calling process; in-process callers use ServiceManagesThisProcess.
func ServiceRunning() bool {
	switch runtime.GOOS {
	case "linux":
		return systemdUnitActive()
	case "darwin":
		return serviceLaunchdLabel() != ""
	default:
		return false
	}
}

// systemdMainPID returns the unit's MainPID, or 0 when unknown/inactive.
// ExecStart runs the naozhi binary directly, so MainPID IS the server process.
// Indirected for tests (same no-t.Parallel rule as systemdUnitActive).
var systemdMainPID = func() int {
	out, err := exec.Command(resolveTrustedBin("systemctl"), "show", "naozhi", "-p", "MainPID", "--value").Output()
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

// ServiceManagesThisProcess reports whether the service manager runs THIS
// process — i.e. whether restarting "naozhi" restarts us. A hand-started second
// naozhi on a host with an active unit would otherwise restart the SYSTEM
// service and park itself on "restarting" forever. Linux: unit active AND
// MainPID == our pid; darwin: verifiedLaunchdLabel already checks the executable.
func ServiceManagesThisProcess() bool {
	switch runtime.GOOS {
	case "linux":
		return systemdUnitActive() && systemdMainPID() == os.Getpid()
	case "darwin":
		return verifiedLaunchdLabel() != ""
	default:
		return false
	}
}

// LaunchdLabel is the label `naozhi install` writes into the plist — the
// FALLBACK, not the authority: a hand-written plist can carry any label and
// the running process must honour the one it was launched under.
const LaunchdLabel = "com.naozhi.naozhi"

// xpcServiceNameEnv is set by launchd on every process it spawns to the job label.
const xpcServiceNameEnv = "XPC_SERVICE_NAME"

// launchdServiceLabel returns the label of the launchd job this process runs
// under (XPC_SERVICE_NAME, authoritative and free), falling back to
// LaunchdLabel for a non-launchd context such as `naozhi upgrade` in a shell.
// Assuming the constant made every restart path silently no-op on
// deployments whose plist uses another label.
func launchdServiceLabel() string {
	if l := strings.TrimSpace(os.Getenv(xpcServiceNameEnv)); l != "" {
		return l
	}
	return LaunchdLabel
}

// execCommand is exec.Command behind a var so tests can assert the exact argv
// the launchd restart path builds; production uses exec.Command itself.
//
// This path's failure mode is SILENCE: a label that does not match the running
// job makes `launchctl list` fail, verifiedLaunchdLabel return "", and every
// restart decide there is nothing to restart — no error, no warning, just a
// staged binary that never applies (#2547).
var execCommand = exec.Command

// verifiedLaunchdLabel returns the launchd label managing THIS binary, or ""
// when unconfirmed. XPC_SERVICE_NAME is inherited, so a naozhi started from
// Terminal.app sees com.apple.Terminal; acting on it would kickstart the
// operator's terminal. Hence confirm the job runs our own executable.
func verifiedLaunchdLabel() string {
	self, err := SelfPath()
	if err != nil {
		return ""
	}
	label := launchdServiceLabel()
	if !launchdLabelRunsPath(label, self) {
		return ""
	}
	return label
}

// launchdLabelRunsPath reports whether the job loaded under label runs self,
// asking launchd itself (`launchctl list <label>`), not a plist on disk.
func launchdLabelRunsPath(label, self string) bool {
	out, err := execCommand(resolveTrustedBin("launchctl"), "list", label).Output()
	if err != nil || len(out) == 0 {
		return false
	}
	return launchdJobRunsPath(string(out), self)
}

// serviceLaunchdLabel returns the label of the launchd job running this
// binary as seen from ANY process — the external upgrader's question, where
// verifiedLaunchdLabel only knows the job THIS process runs under. `naozhi
// upgrade` from a shell has no XPC_SERVICE_NAME of ours, and the install-time
// constant misses a plist written under another label (com.naozhi.agent), so
// the upgrade reported "Service not running" and skipped the restart. The
// fallback finds a LaunchAgent whose program is this binary and then holds it
// to the same launchctl check; nothing unconfirmed is ever returned.
func serviceLaunchdLabel() string {
	if l := verifiedLaunchdLabel(); l != "" {
		return l
	}
	self, err := SelfPath()
	if err != nil {
		return ""
	}
	for _, label := range launchAgentLabelsRunning(self) {
		if launchdLabelRunsPath(label, self) {
			return label
		}
	}
	return ""
}

// launchAgentsDir is the per-user LaunchAgents directory `naozhi install`
// writes to; a var so tests can point it at a fixture directory.
var launchAgentsDir = func() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "Library", "LaunchAgents")
}

// launchAgentLabelsRunning lists the labels of the LaunchAgent plists whose
// program is self (symlinks resolved), in file-name order. plutil reads both
// XML and binary plists; a plist it cannot convert is skipped, not guessed at.
func launchAgentLabelsRunning(self string) []string {
	dir := launchAgentsDir()
	if dir == "" {
		return nil
	}
	paths, err := filepath.Glob(filepath.Join(dir, "*.plist"))
	if err != nil {
		return nil
	}
	var labels []string
	for _, p := range paths {
		out, err := execCommand(resolveTrustedBin("plutil"), "-convert", "json", "-o", "-", p).Output()
		if err != nil {
			continue
		}
		var job struct {
			Label            string
			Program          string
			ProgramArguments []string
		}
		if json.Unmarshal(out, &job) != nil || job.Label == "" {
			continue
		}
		prog := job.Program
		if prog == "" && len(job.ProgramArguments) > 0 {
			prog = job.ProgramArguments[0]
		}
		if prog == "" {
			continue
		}
		if prog == self {
			labels = append(labels, job.Label)
			continue
		}
		if resolved, err := filepath.EvalSymlinks(prog); err == nil && resolved == self {
			labels = append(labels, job.Label)
		}
	}
	return labels
}

// LaunchdServiceTarget returns the `gui/<uid>/<label>` target of the launchd
// job running this binary, or "" when none is confirmed (or not on darwin),
// for the recovery commands `naozhi upgrade` prints.
func LaunchdServiceTarget() string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	label := serviceLaunchdLabel()
	if label == "" {
		return ""
	}
	return launchdTarget(label)
}

// launchdTarget is the gui/<uid> domain target for label: the LaunchAgent
// domain `naozhi install` writes to; a LaunchDaemon would need `system/`.
func launchdTarget(label string) string {
	return launchdDomain() + "/" + label
}

// launchdJobPathRe / launchdJobArgv0Re pull the executable out of `launchctl
// list <label>` output: `"Program" = "/path";` or the first ProgramArguments
// entry (`naozhi install` writes only ProgramArguments).
var launchdJobPathRe = regexp.MustCompile(`"Program"\s*=\s*"([^"]+)"`)

var launchdJobArgv0Re = regexp.MustCompile(`"ProgramArguments"\s*=\s*\(\s*\n?\s*"([^"]+)"`)

// launchdJobRunsPath reports whether the job description refers to selfPath
// (symlink-resolved on both sides; the plist may not be).
func launchdJobRunsPath(listOutput, selfPath string) bool {
	candidates := make([]string, 0, 2)
	if m := launchdJobPathRe.FindStringSubmatch(listOutput); len(m) == 2 {
		candidates = append(candidates, m[1])
	}
	if m := launchdJobArgv0Re.FindStringSubmatch(listOutput); len(m) == 2 {
		candidates = append(candidates, m[1])
	}
	if len(candidates) == 0 {
		// Fail closed: failing open could restart something else entirely.
		return false
	}
	for _, c := range candidates {
		if c == selfPath {
			return true
		}
		if resolved, err := filepath.EvalSymlinks(c); err == nil && resolved == selfPath {
			return true
		}
	}
	return false
}

// restartConfirmTimeout bounds how long restartSystemd waits for the
// Type=notify unit to report active again (READY=1 after a possibly slow
// cold-start replay); it bounds the confirmation only, not the restart.
var restartConfirmTimeout = 3 * time.Minute

// restartConfirmInterval is how often waitServiceActive polls is-active.
var restartConfirmInterval = 2 * time.Second

func restartSystemd(ctx context.Context) error {
	// Never start a stopped service as an upgrade side-effect.
	if !ServiceRunning() {
		return nil
	}
	// --no-block: a synchronous restart waits for READY=1 up to
	// TimeoutStartSec and reports a spurious failure on a slow cold start;
	// liveness is confirmed below instead.
	if out, err := exec.Command(resolveTrustedBin("systemctl"), "restart", "--no-block", "naozhi").CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl restart --no-block naozhi: %w\n%s", err, out)
	}
	return waitServiceActive(ctx, restartConfirmTimeout)
}

// waitServiceActive polls is-active until active, timeout or ctx cancel. A
// timeout is an error to surface but MUST NOT trigger a binary rollback: the
// binary is verified and Restart=always keeps bringing it up.
func waitServiceActive(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		// is-active exits 0 only for "active" ("activating" and "failed" do not).
		if systemdUnitActive() {
			return nil
		}
		// Clamp so a large interval never overshoots the deadline.
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return fmt.Errorf("service did not become active within %s after restart (it may still be starting; check `systemctl status naozhi`)", timeout)
		}
		sleep := restartConfirmInterval
		if sleep > remaining {
			sleep = remaining
		}
		t := time.NewTimer(sleep)
		select {
		case <-ctx.Done():
			t.Stop()
			return fmt.Errorf("restart confirmation interrupted: %w", ctx.Err())
		case <-t.C:
		}
	}
}

// restartLaunchd restarts the launchd job THIS process runs under (the
// in-process path). The job is booted out and bootstrapped again rather than
// kickstarted (see relaunchLaunchd), and the caller IS the job, so the two
// steps run in a helper outside its process group that outlives this process:
// launchd's bootout SIGTERMs us and the helper goes on to load the job again.
func restartLaunchd() error {
	// Must be the VERIFIED label — see verifiedLaunchdLabel.
	label := verifiedLaunchdLabel()
	if label == "" {
		return nil
	}
	target := launchdTarget(label)
	plist := launchdPlistPath(target)
	if plist == "" {
		return kickstartLaunchd(target)
	}
	lc := resolveTrustedBin("launchctl")
	cmd := execCommand(resolveTrustedBin("sh"), "-c", relaunchScript, "naozhi-relaunch",
		lc, target, launchdDomain(), plist,
		strconv.Itoa(launchdBootstrapAttempts), strconv.FormatFloat(launchdBootstrapInterval.Seconds(), 'f', -1, 64))
	detach(cmd)
	// The helper's output goes where ours does: under launchd that is the
	// plist's StandardErrorPath, still open after this process is gone, and
	// the only trace left should the bootstrap fail.
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start launchd relaunch helper: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// relaunchScript is the helper restartLaunchd starts: $1 launchctl, $2 the
// job target, $3 its domain, $4 the plist, $5 bootstrap attempts, $6 seconds
// between them. bootout may return before launchd has let go of the job, when
// bootstrap answers "service already loaded", hence the retries.
const relaunchScript = `l=$1 t=$2 d=$3 p=$4 n=$5 w=$6
"$l" bootout "$t"
i=0
while [ "$i" -lt "$n" ]; do
	"$l" bootstrap "$d" "$p" && exit 0
	i=$((i+1))
	[ "$i" -lt "$n" ] && sleep "$w"
done
echo "naozhi: launchctl bootstrap $d $p failed $n times; the service is unloaded, load it with: launchctl bootstrap $d $p" >&2
exit 1`

// launchdBootstrapAttempts / launchdBootstrapInterval bound the retries of
// bootstrap after bootout: launchd waits up to the job's exit timeout (5s by
// default) for naozhi to stop before it lets the label be loaded again.
var (
	launchdBootstrapAttempts = 30
	launchdBootstrapInterval = time.Second
)

// relaunchLaunchd restarts the job from a process that is not the job (the
// external upgrader) by booting it out and bootstrapping it from its plist.
//
// Not `kickstart -k`: with an ad-hoc signed binary the job's launch constraint
// (the LWCR launchd keeps with the job's background-item record) holds the
// cdhash of the binary it was loaded with. Once the binary is replaced, a
// kickstart, or KeepAlive bringing the job back, fails with "Unable to get
// updated LWCR … error 0x3" and exit code 78, every 10 seconds, with nothing
// in naozhi's log; loading the job again records the new binary.
//
// A job whose plist launchd does not name is kickstarted as before: without
// the plist a bootout could not be undone.
func relaunchLaunchd(ctx context.Context, label string) error {
	if label == "" {
		return nil
	}
	target := launchdTarget(label)
	plist := launchdPlistPath(target)
	if plist == "" {
		return kickstartLaunchd(target)
	}
	lc := resolveTrustedBin("launchctl")
	if out, err := execCommand(lc, "bootout", target).CombinedOutput(); err != nil {
		return fmt.Errorf("launchctl bootout %s: %w\n%s", target, err, out)
	}
	domain := launchdDomain()
	var lastErr error
	for i := 0; i < launchdBootstrapAttempts; i++ {
		if i > 0 {
			t := time.NewTimer(launchdBootstrapInterval)
			select {
			case <-ctx.Done():
				t.Stop()
				return fmt.Errorf("launchctl bootstrap %s %s interrupted, the service is unloaded (%w); load it with: launchctl bootstrap %s %s", domain, plist, ctx.Err(), domain, plist)
			case <-t.C:
			}
		}
		out, err := execCommand(lc, "bootstrap", domain, plist).CombinedOutput()
		if err == nil {
			return nil
		}
		lastErr = fmt.Errorf("%w\n%s", err, out)
	}
	return fmt.Errorf("launchctl bootstrap %s %s failed, the service is unloaded; load it with: launchctl bootstrap %s %s: %w", domain, plist, domain, plist, lastErr)
}

// kickstartLaunchd restarts target via `launchctl kickstart -k`, the fallback
// when the job's plist is unknown. kickstart returns once launchd took the
// request; it does not wait for the new process.
func kickstartLaunchd(target string) error {
	if out, err := execCommand(resolveTrustedBin("launchctl"), "kickstart", "-k", target).CombinedOutput(); err != nil {
		return fmt.Errorf("launchctl kickstart -k %s: %w\n%s", target, err, out)
	}
	return nil
}

// launchdPrintPathRe is the job's own `path = …` line in `launchctl print`
// output, one tab in; deeper lines with that name belong to nested blocks.
var launchdPrintPathRe = regexp.MustCompile(`(?m)^\tpath = (/.+\.plist)$`)

// launchdPlistPath returns the plist launchd loaded target from, asking
// launchd itself, or "" when it does not say.
func launchdPlistPath(target string) string {
	out, err := execCommand(resolveTrustedBin("launchctl"), "print", target).Output()
	if err != nil {
		return ""
	}
	m := launchdPrintPathRe.FindSubmatch(out)
	if m == nil {
		return ""
	}
	return string(m[1])
}

// LaunchdRestartCommand is the shell command an operator runs to restart the
// job target: bootout + bootstrap from the plist launchd names, for the reason
// relaunchLaunchd gives; `kickstart -k` when the plist is unknown. bootstrap is
// retried as in relaunchScript: right after bootout launchd usually still holds
// the job, and a single failed bootstrap leaves the service unloaded. The steps
// are joined by `;` — wrap the command before chaining it after `&&`.
func LaunchdRestartCommand(target string) string {
	if plist := launchdPlistPath(target); plist != "" {
		return fmt.Sprintf("launchctl bootout %s; for i in $(seq %d); do launchctl bootstrap %s %s && break; sleep %g; done",
			target, launchdBootstrapAttempts, launchdDomain(), plist, launchdBootstrapInterval.Seconds())
	}
	return "launchctl kickstart -k " + target
}

// launchdDomain is the gui/<uid> domain launchdTarget's jobs live in.
func launchdDomain() string {
	return fmt.Sprintf("gui/%d", os.Getuid())
}
