package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/naozhi/naozhi/internal/apiwatch"
	"github.com/naozhi/naozhi/internal/cli/clierr"
	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/cliinfo"
	"github.com/naozhi/naozhi/internal/osutil"
	"github.com/naozhi/naozhi/internal/shim"
)

// SpawnOptions configures how a CLI process is spawned.
type SpawnOptions struct {
	Key   string // session key (used for shim naming)
	Model string
	// Effort is the thinking-effort tier to spawn under (kiro: low/medium/high/
	// xhigh/max); empty passes no flag. Only protocols advertising Caps.EffortTier
	// consume it. The tier binds to the PROCESS, not the session: a kiro resume
	// spawned without the flag silently reverts to the global default (verified
	// on 2.16.0), so every spawn path must keep passing it. docs/rfc/kiro-effort-control.md
	Effort          string
	ResumeID        string   // session ID to resume (empty = new session)
	ExtraArgs       []string // additional CLI args
	WorkingDir      string
	NoOutputTimeout time.Duration // kill process if no output for this long
	TotalTimeout    time.Duration // kill process if total turn exceeds this

	// PermissionMode controls Claude CLI tool permissions. The zero value passes
	// `--dangerously-skip-permissions` — required by the headless long-lived
	// process model where nobody can approve a prompt mid-turn; untrusted-caller
	// deployments opt out via PermissionModeStandard (#531), and cli.permission_mode
	// "auto" selects PermissionModeAuto. Claude-only.
	PermissionMode PermissionMode

	// DebugFile, when non-empty, is passed as the Claude CLI's `--debug-file`
	// (implicitly enabling debug) so raw HTTP/retry diagnostics — Bedrock status
	// codes that never surface in stream-json — land in that file. Empty omits
	// the flag. Opt-in via NAOZHI_CLI_DEBUG, which the router turns into a
	// per-session path under <dataDir>/cli-debug. Claude-only.
	DebugFile string

	// EnvOverlay is the per-spawn access-profile env overlay (RFC
	// project-access-profile §4): resolved "KEY"→"value" pairs that override the
	// shim's baseline for THIS session only; nil keeps the global baseline. The
	// shim re-gates every entry through filterShimEnv, so this is a value override
	// on already-allowed keys, not a whitelist bypass. Protocol-agnostic.
	EnvOverlay map[string]string

	// SettingsFile, when non-empty, points the Claude CLI at a naozhi-owned
	// settings file (RFC naozhi-owned-settings-v3): BuildArgs switches from
	// `--setting-sources user` to `--setting-sources "" --settings <file>`,
	// isolating naozhi's config from the operator's interactive claude. Must be
	// absolute; non-absolute / leading-dash values are dropped. Claude-only.
	SettingsFile string

	// MCPConfigFile, when non-empty, is passed as `--mcp-config` (RFC
	// cli-mcp-config). Dedicated field because the flag is in deniedExtraFlags
	// (stdio servers = arbitrary command execution); the value comes from
	// config.yaml, never a prompt. Needed because `--setting-sources ""` drops
	// ~/.claude.json's mcpServers and on cc 2.1.235 this flag is the ONLY way in.
	// Must be absolute and not '-'-prefixed (dropped otherwise) and pre-validated
	// (exists, JSON, has `mcpServers`) — cc REFUSES TO START otherwise. Claude-only.
	MCPConfigFile string

	// SpawnOverlay is the per-request layer (agents[].model / .effort /
	// .extra_args, access profile) the router merged into Model/Effort/ExtraArgs.
	// BuildArgs never reads it; it is recorded in the shim state file so the
	// router can re-merge against current config on restart instead of misreading
	// agent overrides as arg-drift (#2494). Non-nil-but-empty means "known and empty".
	SpawnOverlay *shim.SpawnOverlay

	// AppendSystemPrompt, when non-empty, is rendered as `--append-system-prompt`
	// — the ONLY sanctioned channel for naozhi's own prompts (agents[].system_prompt,
	// planner, scratch context); the flag is in deniedExtraFlags so ExtraArgs cannot
	// smuggle it (#2493). Single string: layered prompts are joined with "\n\n", base
	// first (session.JoinSystemPrompts). Must not start with '-', contain NUL, or
	// exceed MaxAppendSystemPromptBytes; a failing value is dropped with a Warn,
	// never truncated — callers truncate at their own layer. Claude-only.
	AppendSystemPrompt string

	// Per-session launch spec (shim.SpawnOverlay). Each flag is denylisted in
	// ExtraArgs, so these fields are its only argv site. Claude-only.
	//
	// Tools renders `--tools a,b,c`; empty keeps the CLI's default set.
	Tools []string
	// Name renders `--name`, the display name other CC sessions see in
	// ListAgents. A leading '-' or a NUL drops it.
	Name            string
	StrictMCPConfig bool
	// SessionSettingsFile, when usable, goes to `--settings` in place of
	// SettingsFile: the CLI takes one --settings, so this per-session file
	// already holds SettingsFile's content plus the session's overrides.
	// SettingsFile still picks the setting sources and the model manifest.
	SessionSettingsFile string
	// ProjectSettings adds the project and local setting sources, so the
	// session reads its workspace's CLAUDE.md and .claude/ as a terminal
	// claude does.
	ProjectSettings bool
}

// MaxAppendSystemPromptBytes is cliinfo.MaxAppendSystemPromptBytes.
const MaxAppendSystemPromptBytes = cliinfo.MaxAppendSystemPromptBytes

// PermissionMode selects how a Claude-CLI spawn handles tool permissions.
type PermissionMode uint8

const (
	// PermissionModeDefault keeps --dangerously-skip-permissions on the argv —
	// the only mode compatible with the headless `-p` process model, where a
	// permission prompt would stall the turn. Zero value: no caller migration.
	PermissionModeDefault PermissionMode = 0
	// PermissionModeStandard omits the flag, deferring to the CLI's prompts;
	// for untrusted deployments that accept the stalled-turn cost.
	PermissionModeStandard PermissionMode = 1
	// PermissionModeAuto renders `--permission-mode auto` instead of the skip
	// flag: the CLI's classifier model approves or blocks each tool call, so no
	// human prompt is needed. The classifier reads `autoMode.environment` from
	// the settings the CLI loads to decide which repos and domains are trusted.
	PermissionModeAuto PermissionMode = 2
	// PermissionModeDontAsk renders `--permission-mode dontAsk`: a tool call
	// the settings do not pre-allow is denied instead of prompting.
	PermissionModeDontAsk PermissionMode = 3
)

// PermissionModeByName maps a per-session mode name
// (shim.SpawnOverlay.PermissionMode) to its PermissionMode. An unknown name
// maps to PermissionModeStandard — no skip flag — so a typo fails closed on
// the CLI's own prompts instead of open on bypass.
func PermissionModeByName(name string) PermissionMode {
	switch name {
	case "bypass":
		return PermissionModeDefault
	case "auto":
		return PermissionModeAuto
	case "dontAsk":
		return PermissionModeDontAsk
	}
	return PermissionModeStandard
}

// Wrapper manages spawning CLI processes via shim.
//
// ShimManager is the only transport (nil disables Spawn). Wrapper is
// otherwise immutable after NewWrapper.
type Wrapper struct {
	BackendID   string // "claude" | "kiro" | future backends
	CLIPath     string
	CLIName     string // display name: "claude-code", "kiro"
	CLIVersion  string // semver from --version, e.g. "2.1.92" (spawn-time, immutable)
	Protocol    Protocol
	ShimManager *shim.Manager
	// StateDir is the session store's directory (datadir root); its processes
	// keep the originals of tool-returned images under its planner/attachments.
	// Empty keeps thumbnails only.
	StateDir string

	// liveVersion is the CLI version self-reported by a spawned process (system/
	// init claude_code_version). CLIVersion goes stale after a host claude upgrade
	// under a long-lived naozhi; EffectiveVersion prefers this once set. The one
	// mutable field on the Wrapper — lock-free via atomic.Pointer.
	liveVersion atomic.Pointer[string]

	// APIWatch is where this backend's processes book their API retries, turn
	// timings and watchdog kills; nil records nothing. Set before the first spawn.
	APIWatch *apiwatch.Store

	// History factories are looked up by BackendID on every NewHistorySource call,
	// never cached here: caching would let a backend init() registration that
	// lands after NewWrapper silently no-op (tests re-register per-t.Run).
}

// ObserveLiveVersion records a CLI version self-reported by a spawned process.
// The Process side change-gates, so the store is rare. Lock-free.
func (w *Wrapper) ObserveLiveVersion(v string) {
	if v == "" {
		return
	}
	s := v
	w.liveVersion.Store(&s)
}

// EffectiveVersion returns the live version observed from a spawned process,
// falling back to the spawn-time CLIVersion (what the dashboard banner shows).
func (w *Wrapper) EffectiveVersion() string {
	if v := w.liveVersion.Load(); v != nil && *v != "" {
		return *v
	}
	return w.CLIVersion
}

// NewWrapperLazy constructs the Wrapper with the given CLI path and protocol
// (empty path auto-detects) without running `<cli> --version`; CLIVersion
// stays "" until Probe(ctx).
func NewWrapperLazy(cliPath string, proto Protocol, backend string) *Wrapper {
	return newWrapperCommon(cliPath, proto, backend)
}

// Probe runs `<cli> --version` under the caller's context (still capped at 5s
// internally) and stores the parsed result in w.CLIVersion, also returning it.
// Safe to call repeatedly; intended for NewWrapperLazy callers once a stopCtx
// is available.
func (w *Wrapper) Probe(ctx context.Context) string {
	if w == nil || w.CLIPath == "" {
		return ""
	}
	v := detectVersionCtx(ctx, w.CLIPath)
	w.CLIVersion = v
	return v
}

// ResolveCLIPath is the binary a Wrapper built from (cliPath, backend) would
// spawn; "" means nothing was found. A bare name (`path: "claude"`) is resolved
// here, once, because enforceCLIPathSafe refuses it at spawn; one that is not
// found stays as written, so the errors name what the config says.
func ResolveCLIPath(cliPath, backend string) string {
	if cliPath == "" {
		cliPath = detectCLI(backend)
	} else if !strings.ContainsRune(cliPath, filepath.Separator) {
		if p := findBinary(cliPath); p != "" {
			return p
		}
	}
	return osutil.ExpandHome(cliPath)
}

// newWrapperCommon is the constructor body behind NewWrapperLazy.
func newWrapperCommon(cliPath string, proto Protocol, backend string) *Wrapper {
	cliPath = ResolveCLIPath(cliPath, backend)
	id := normalizeBackendID(backend)
	// Warn on unrecognised ids (a typo like "claud" would otherwise only fail at
	// spawn); warn-only so test fixtures / experimental backends still construct.
	if !isKnownBackendID(id) {
		slog.Warn("cli: unknown backend id, may fail at spawn",
			"backend", osutil.SanitizeForLog(id, 64),
			"raw", osutil.SanitizeForLog(backend, 64))
	}
	return &Wrapper{
		BackendID: id,
		CLIPath:   cliPath,
		// Canonical id so "Kiro" / "KIRO" resolve to the same display name.
		CLIName:  backendDisplayName(id),
		Protocol: proto,
	}
}

// isKnownBackendID reports whether id is in detect.go's knownBackends table.
func isKnownBackendID(id string) bool {
	_, ok := lookupBackend(id)
	return ok
}

// backendDisplayName maps a backend config value to its user-facing name via
// detect.go's knownBackends, not a parallel switch that drifts (#907). Input is
// normalized first; unknown ids fall back to the normalized value.
func backendDisplayName(backend string) string {
	id := normalizeBackendID(backend)
	if b, ok := lookupBackend(id); ok {
		return b.DisplayName
	}
	return id
}

// normalizeBackendID collapses empty/legacy aliases to "claude" and case-folds
// so "Claude" / "KIRO" hit the canonical key; otherwise the backend lookup fails
// silently behind a post-normalisation log line that looks correct.
func normalizeBackendID(backend string) string {
	backend = strings.ToLower(strings.TrimSpace(backend))
	switch backend {
	case "", "claude":
		return "claude"
	default:
		return backend
	}
}

// enforceCLIPathSafe is the spawn-time hard gate on cliPath: it errors iff
// cliPath is non-absolute or a dangerous file type (FIFO, device,
// socket, directory). By now an attacker-controllable IM session key has
// triggered the spawn, and a relative name would be re-resolved against the
// live PATH / CWD by exec.Command — a PATH-poisoning vector. Empty path and
// ENOENT pass through; the downstream shim spawn surfaces those.
func enforceCLIPathSafe(cliPath string) error {
	if cliPath == "" {
		return nil
	}
	if !filepath.IsAbs(cliPath) {
		return fmt.Errorf("cliPath must be absolute, got %q (PATH-injection guard)", cliPath)
	}
	fi, err := os.Lstat(cliPath)
	if err != nil {
		// ENOENT / EACCES: let the shim spawn surface the diagnostic message.
		return nil
	}
	mode := fi.Mode()
	// Regular file is canonical. Symlinks pass through — resolved at exec time,
	// and if the target is a FIFO/device the kernel refuses to exec it, which is
	// the strongest defense short of re-implementing symlink-walk semantics.
	if mode.IsRegular() || mode&os.ModeSymlink != 0 {
		return nil
	}
	// FIFO / char / block / socket / directory would make exec.Command fail late
	// (FIFO blocks on open) or silently succeed with file-type confusion.
	return fmt.Errorf("not a regular file or symlink (mode=%s)", mode.String())
}

// detectVersionCtx runs "<cli> --version" under the caller's ctx chained with
// a hard 5s subprocess timeout, whichever fires first.
func detectVersionCtx(parent context.Context, cliPath string) string {
	// Already-cancelled ctx: don't fork a subprocess just to SIGKILL it.
	if err := parent.Err(); err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cliPath, "--version")
	// Anchor CWD to "/" so a relative binary name cannot resolve to a file in
	// naozhi's working directory.
	cmd.Dir = "/"
	// A launcher's child that outlives the kill still holds the pipe.
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return ""
	}
	return parseVersionOutput(string(out))
}

// KnowsFlag reports whether `<cli> --help` lists flag among its options. The
// CLI exits on a flag it does not know, so a caller about to pass one that
// only newer CLIs have asks first. The version is no guide: a vendor build
// numbers its own. A probe that fails or runs past the 5s cap answers false,
// the side on which the session still starts.
func (w *Wrapper) KnowsFlag(ctx context.Context, flag string) bool {
	if w == nil || w.CLIPath == "" || ctx.Err() != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, w.CLIPath, "--help")
	// As detectVersionCtx: a relative binary name must not resolve to a file
	// in naozhi's working directory.
	cmd.Dir = "/"
	// A launcher's child that outlives the kill still holds the pipe.
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	return err == nil && helpListsFlag(string(out), flag)
}

// helpListsFlag reports whether help names flag as a word of its own, as the
// line defining an option does ("--flag <value>  …"). A longer flag it is
// the prefix of is another word.
func helpListsFlag(help, flag string) bool {
	return slices.Contains(strings.Fields(help), flag)
}

// detectCLI finds the CLI binary via known install paths then PATH (binary
// name from knownBackends; unknown ids fall back to "claude"). When nothing
// resolves it returns "" rather than the bare basename: a bare name would be
// re-resolved through the live PATH at exec.Command time — a PATH-poisoning
// vector (#920) — whereas "" makes exec.Command fail clearly at spawn.
func detectCLI(backend string) string {
	name, ok := knownBackendBinary(backend)
	if !ok || name == "" {
		name = "claude"
	}
	return findBinary(name)
}

// findBinary looks name up in candidatePaths, then in $PATH; "" when absent.
func findBinary(name string) string {
	for _, p := range candidatePaths(name) {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}

	if p, err := exec.LookPath(name); err == nil {
		return p
	}

	return ""
}

// candidatePaths returns OS-specific install locations to probe.
func candidatePaths(name string) []string {
	home, _ := os.UserHomeDir()
	if home == "" {
		return nil
	}

	var paths []string
	paths = append(paths, filepath.Join(home, ".local", "bin", name))

	switch runtime.GOOS {
	case "darwin":
		paths = append(paths, filepath.Join("/opt/homebrew/bin", name))
		paths = append(paths, filepath.Join("/usr/local/bin", name))
	case "linux":
		paths = append(paths, filepath.Join("/usr/local/bin", name))
	}

	// npm-global backends (codex; gemini-cli) live in node version-manager bin
	// dirs that a bare systemd unit's $PATH often lacks, so exec.LookPath misses
	// them; probe those dirs directly (each os.Stat-guarded by the caller).
	for _, dir := range npmGlobalBinDirs(home) {
		paths = append(paths, filepath.Join(dir, name))
	}

	return paths
}

// npmGlobalBinDirs returns dirs where an npm-global CLI launcher may live
// (may not exist; caller stats each). Env-derived dirs first, then static
// fallbacks; without NVM_BIN we glob every ~/.nvm/versions/node/*/bin.
func npmGlobalBinDirs(home string) []string {
	var dirs []string
	seen := map[string]bool{}
	add := func(d string) {
		if d == "" || seen[d] {
			return
		}
		seen[d] = true
		dirs = append(dirs, d)
	}

	// Exact, from the environment naozhi inherited.
	add(os.Getenv("NVM_BIN")) // nvm exports the active node's bin dir verbatim
	if p := os.Getenv("NPM_CONFIG_PREFIX"); p != "" {
		add(filepath.Join(p, "bin")) // user-set npm prefix (e.g. ~/.npm-global)
	}
	if p := os.Getenv("N_PREFIX"); p != "" { // tj/n version manager
		add(filepath.Join(p, "bin"))
	}
	if p := os.Getenv("VOLTA_HOME"); p != "" {
		add(filepath.Join(p, "bin"))
	}

	if home != "" {
		// Common user-level npm prefixes that don't export an env var.
		add(filepath.Join(home, ".npm-global", "bin"))
		add(filepath.Join(home, ".npm-packages", "bin"))
		add(filepath.Join(home, ".volta", "bin"))
		// nvm without NVM_BIN: every installed node version's bin (Glob errors → empty).
		if matches, _ := filepath.Glob(filepath.Join(home, ".nvm", "versions", "node", "*", "bin")); len(matches) > 0 {
			for _, m := range matches {
				add(m)
			}
		}
	}

	return dirs
}

// Spawn starts a new CLI process via shim and returns a connected Process.
func (w *Wrapper) Spawn(ctx context.Context, opts SpawnOptions) (*Process, error) {
	if w.ShimManager == nil {
		return nil, fmt.Errorf("shim manager not configured")
	}

	// NUL in cwd: the OS truncates at it, redirecting the working directory.
	if strings.ContainsRune(opts.WorkingDir, 0) {
		return nil, fmt.Errorf("cwd contains NUL byte")
	}

	// Spawn-time argv hygiene: refuse relative paths and FIFO / device / socket /
	// dir. ENOENT and empty path pass — the shim spawn gives the better error.
	if err := enforceCLIPathSafe(w.CLIPath); err != nil {
		return nil, fmt.Errorf("cli path unsafe: %w", err)
	}

	proto := w.Protocol.Clone()
	cliArgs := proto.BuildArgs(opts)
	// Gate decisions of this argv derivation: emitted (log + metrics) with the
	// session key as dedup scope, and kept for the session snapshot below.
	spawnDiags := SpawnDiagsFor(opts, ProtocolCaps(proto))
	EmitSpawnDiags(opts.Key, spawnDiags)

	cwd := opts.WorkingDir
	if cwd == "" {
		cwd = os.TempDir()
	}

	// Start shim → connect → auth → hello, with the wrapper-owned CLI path and
	// backend ID so the shim records its backend for post-restart reconnect routing.
	handle, err := w.ShimManager.StartShimWithBackend(ctx, opts.Key, w.CLIPath, w.BackendID, cliArgs, cwd, opts.EnvOverlay, opts.SpawnOverlay)
	if err != nil {
		return nil, fmt.Errorf("start shim: %w", err)
	}

	// Drain replay messages (for fresh shim this is empty)
	_, err = handle.DrainReplay(ctx)
	if err != nil {
		handle.Close()
		return nil, fmt.Errorf("drain replay: %w", err)
	}

	cliPID := 0
	if handle.Hello.CLIPID > 0 {
		cliPID = handle.Hello.CLIPID
	}
	shimPID := 0
	if handle.Hello.ShimPID > 0 {
		shimPID = handle.Hello.ShimPID
	}

	proc := newShimProcess(
		handle.Conn, handle.Reader, handle.Writer,
		proto, cliPID, shimPID,
		opts.NoOutputTimeout, opts.TotalTimeout,
	)
	proc.SetSlogKey(opts.Key)
	proc.InitLinker(cwd)
	// Spawn-time model for the dashboard header; opts.Model is resolved at
	// SpawnOptions assembly (cli.backends[].model, then cli.model), "" = unset.
	proc.setModel(opts.Model)
	// The launch-time tier: argv's `--effort`, else the settings files argv
	// names. Seeded before readLoop so a kiro metadata report can only
	// overwrite, never race.
	proc.seedEffort(effortFromSpawn(cliArgs, cwd))
	proc.setSpawnDiags(spawnDiags)
	// Push the self-reported binary version (init frame) up for the global banner.
	proc.SetOnLiveVersion(w.ObserveLiveVersion)
	proc.setAPIWatch(w.APIWatch, opts.Key, w.BackendID)
	proc.stateDir = w.StateDir

	// Protocol init handshake (stream-json: no-op; ACP: initialize + session/new)
	sessionID, err := initHandshake(proto, proc, opts.ResumeID, opts.WorkingDir)
	if err != nil {
		// proc.Kill() signals the shim but does NOT close the net connection owned by
		// handle (readLoop hasn't started, so nobody notices killCh). Close it so the
		// socket fd is freed now instead of at the shim's idle timeout (default 4h).
		proc.Kill()
		handle.Close()
		return nil, err
	}
	if sessionID != "" {
		proc.turn.sessionID = sessionID
	}

	// If shim already captured session_id from init event during startup
	if handle.Hello.SessionID != "" && proc.turn.sessionID == "" {
		proc.turn.sessionID = handle.Hello.SessionID
	}

	proc.startReadLoop()
	return proc, nil
}

// ReconnectHooks lend SpawnReconnect what only the session layer knows. Every
// field is optional; a struct so a new hook does not change the signature.
type ReconnectHooks struct {
	// ResolveUnknown settles a backlog the replay cannot (turn-neutral frames
	// only, ring wrapped): idle=true means the turn had ended. Called
	// synchronously before the read loop starts, with the shim hello's session
	// id ("" when it has none). nil → mid-turn.
	ResolveUnknown func(helloSessionID string) (idle bool)
	// KnownWorkflowTasks are the task ids the session already knows as
	// workflows; the replay seed builds their entries even when the ring no
	// longer holds their task_started or launch frame.
	KnownWorkflowTasks []string
	// OnResult is SetOnResult's callback, bound before the read loop starts:
	// the turn in flight at reconnect may answer with the loop's first frame.
	OnResult func(clievent.SendResult)
}

// SpawnReconnect creates a Process by reconnecting to an existing shim after a naozhi restart.
func (w *Wrapper) SpawnReconnect(ctx context.Context, key string, lastSeq int64, proto Protocol, noOutputTimeout, totalTimeout time.Duration, hooks ReconnectHooks) (*Process, []shim.ServerMsg, error) {
	if w.ShimManager == nil {
		return nil, nil, fmt.Errorf("shim manager not configured")
	}

	handle, err := w.ShimManager.Reconnect(ctx, key, lastSeq)
	if err != nil {
		return nil, nil, fmt.Errorf("reconnect shim: %w", err)
	}
	return w.attachReconnected(ctx, handle, key, lastSeq, proto, noOutputTimeout, totalTimeout, hooks)
}

// sessionReattacher is a Protocol whose requests name the CLI's session (ACP's
// sessionId, Codex's threadId). Init records it on a spawn; a process
// reattached through its shim skips Init, so the ID comes from the shim's
// hello, or every prompt names no session and the CLI refuses it.
type sessionReattacher interface {
	reattachSession(id string)
}

// attachReconnected is SpawnReconnect past the dial: drain the backlog, build
// the Process, arm the turn verdict, start the read loop.
func (w *Wrapper) attachReconnected(ctx context.Context, handle *shim.ShimHandle, key string, lastSeq int64, proto Protocol, noOutputTimeout, totalTimeout time.Duration, hooks ReconnectHooks) (*Process, []shim.ServerMsg, error) {
	// Drain replay
	replays, err := handle.DrainReplay(ctx)
	if err != nil {
		handle.Close()
		return nil, nil, fmt.Errorf("drain replay: %w", err)
	}

	cliPID := 0
	if handle.Hello.CLIPID > 0 {
		cliPID = handle.Hello.CLIPID
	}
	shimPID := 0
	if handle.Hello.ShimPID > 0 {
		shimPID = handle.Hello.ShimPID
	}

	reproto := proto.Clone()
	if r, ok := reproto.(sessionReattacher); ok && handle.Hello.SessionID != "" {
		r.reattachSession(handle.Hello.SessionID)
	}
	proc := newShimProcess(
		handle.Conn, handle.Reader, handle.Writer,
		reproto, cliPID, shimPID,
		noOutputTimeout, totalTimeout,
	)
	proc.SetSlogKey(key)
	// cwd is unavailable on reconnect (the shim owns it); SessionRouter supplies it
	// via SetCwdForLinker. Until then Resolve bails out and the dashboard shows a tombstone.
	proc.InitLinker("")
	// Mirror the fresh-spawn wiring so a re-attached process also feeds its live version.
	proc.SetOnLiveVersion(w.ObserveLiveVersion)
	proc.setAPIWatch(w.APIWatch, key, w.BackendID)
	proc.stateDir = w.StateDir

	if handle.Hello.SessionID != "" {
		proc.turn.sessionID = handle.Hello.SessionID
	}
	// Before the read loop, so no live frame of a workflow precedes its replay.
	proc.seedWorkflows(replays, lastSeq, proto, hooks.KnownWorkflowTasks)

	// Mid-turn detection: a last replayed event that is not a result means the CLI
	// is still processing → StateRunning, with reconnectedMidTurn letting readLoop's
	// stray-result handler flip back to Ready. Arm BEFORE startReadLoop, else the
	// result could be consumed first and park the session in StateRunning (#1778).
	// The adopted-turn latch is armed on the same decision and for the same
	// reason: startReadLoop can deliver the late result before this function even
	// returns, so nothing may be attached to that turn after this point.
	// An unknown verdict is settled here, synchronously, for the same reason.
	var verdict replayVerdict
	if _, ok := reproto.(sessionReattacher); ok {
		verdict, _ = replayTurn(replays, lastSeq, reproto)
	} else {
		verdict = reconnectVerdict(replays, lastSeq, proto)
	}
	proc.applyReconnectVerdict(verdict.settle(hooks.ResolveUnknown, handle.Hello.SessionID))
	// The replayed frames were received too, and readLoop stores live seqs from
	// here on: seed it now, or LastSeq reads 0 until the first live frame and a
	// TurnWatermark taken then places every replayed result after it.
	proc.link.lastSeq.Store(max(lastSeq, lastReplayedSeq(replays)))
	if hooks.OnResult != nil {
		proc.SetOnResult(hooks.OnResult)
	}

	proc.startReadLoop()

	return proc, replays, nil
}

// WaitSocketGoneForKey blocks until the shim socket for the session key
// disappears or maxWait elapses; true when gone, false on timeout, true
// immediately for an empty key. Wraps shim.SocketPath / KeyHash /
// WaitSocketGone so session need not import internal/shim (#711). Reset paths
// use it so the previous shim has released its socket before a fresh
// StartShim binds the same path; otherwise shim/server.go's dial-first
// "refusing to clobber" guard rejects the bind and the reset stalls.
func WaitSocketGoneForKey(key string, maxWait time.Duration) bool {
	if key == "" {
		return true
	}
	socketPath := shim.SocketPath(shim.KeyHash(key))
	return shim.WaitSocketGone(socketPath, maxWait)
}

// reconnectVerdict classifies what the replayed backlog says about the turn that
// was in flight when this process reconnected (see replayVerdict): the last
// semantic event decides — a result is a finished turn, anything else one still
// running, none at all an idle session. Turn-neutral frames are skipped, those
// a line prefix identifies without decoding them (a long background workflow
// fills the ring with them). When only neutral frames survive a wrapped ring
// the tool_use that started the turn may have been evicted, so the verdict is
// unknown rather than idle.
//
// One reverse walk yields both the state and the result because they are one
// fact: the walk that decides "the last meaningful event is a result" is
// holding that result, and the caller needs it (adopted_turn.go — the backlog
// is drained once per Reconnect, so there is no second pass to recover it).
func reconnectVerdict(replays []shim.ServerMsg, lastSeq int64, proto Protocol) replayVerdict {
	for i := len(replays) - 1; i >= 0; i-- {
		if replays[i].Type != "replay" || isTurnNeutralLine(replays[i].Line) {
			continue
		}
		// done is intentionally discarded: turn-end is read off the emitted
		// events' Type below, not the advisory bool (#2303).
		events, _, err := proto.ReadEvent(replays[i].Line)
		if err != nil || len(events) == 0 {
			continue
		}
		// Reverse walk so the last semantic event in the frame wins (ACP turn-end
		// emits assistant+result; only the result settles the question).
		for j := len(events) - 1; j >= 0; j-- {
			ev := events[j]
			if ev.Type == "" || isTurnNeutralEvent(ev) {
				continue
			}
			if ev.Type == "result" {
				return replayVerdict{kind: verdictFinished, finished: &ev, finishedSeq: replays[i].Seq}
			}
			return replayVerdict{kind: verdictMidTurn}
		}
	}
	if replayWrapped(replays, lastSeq) {
		return replayVerdict{kind: verdictUnknown}
	}
	return replayVerdict{kind: verdictIdle}
}

// replayTurn is reconnectVerdict for a protocol that gathers a turn's text
// itself (ACP, codex): it feeds proto the whole backlog in order, so the turn
// in flight goes on with the text and turn id it had before the restart, and
// its result is the full reply. The events themselves are dropped: the naozhi
// that ran before logged them. texts are the last turn's text segments that
// ended within the backlog, for a caller to log those it had not.
func replayTurn(replays []shim.ServerMsg, lastSeq int64, proto Protocol) (v replayVerdict, texts []string) {
	c, codex := proto.(*CodexProtocol)
	for i := range replays {
		if replays[i].Type != "replay" {
			continue
		}
		events, _, err := proto.ReadEvent(replays[i].Line)
		if rejected, ok := rpcErrorTurnEnd(err); ok {
			events = append(events, rejected.resultEvent())
		} else if err != nil {
			continue
		}
		for _, ev := range events {
			if ev.Type == "" || isTurnNeutralEvent(ev) || codex && c.subAgentThread(ev.SessionID) {
				continue
			}
			if v.kind == verdictFinished {
				texts = nil
			}
			if ev.Type != "result" {
				v = replayVerdict{kind: verdictMidTurn}
				if ev.Message != nil {
					for _, b := range ev.Message.Content {
						if b.Type == "text" {
							texts = append(texts, b.Text)
						}
					}
				}
				continue
			}
			// ACP's session/load answer reads as a result too, and the CLI
			// streams the old conversation before it; unlike a turn's answer
			// it names no stop reason.
			if _, acp := proto.(*ACPProtocol); acp && ev.SubType == "" {
				ev.Result, texts = "", nil
			}
			v = replayVerdict{kind: verdictFinished, finished: &ev, finishedSeq: replays[i].Seq}
		}
	}
	if v.kind == verdictIdle && replayWrapped(replays, lastSeq) {
		v.kind = verdictUnknown
	}
	return v, texts
}

// ReplayedTurnTexts returns the text segments of the last turn in session
// sessionID's shim replay, and whether that turn ended in it. nil for a backend that writes
// each text as a frame of its own (claude).
func ReplayedTurnTexts(proto Protocol, sessionID string, replays []shim.ServerMsg) (texts []string, ended bool) {
	p := proto.Clone()
	r, ok := p.(sessionReattacher)
	if !ok {
		return nil, false
	}
	r.reattachSession(sessionID)
	v, texts := replayTurn(replays, 0, p)
	return texts, v.kind == verdictFinished
}

// replayWrapped reports whether the shim ring evicted frames this replay
// should have started with: its first frame sits past lastSeq+1.
func replayWrapped(replays []shim.ServerMsg, lastSeq int64) bool {
	for i := range replays {
		if replays[i].Type == "replay" {
			return replays[i].Seq > lastSeq+1
		}
	}
	return false
}

// lastReplayedSeq is the highest shim seq among the replayed frames.
func lastReplayedSeq(replays []shim.ServerMsg) int64 {
	var last int64
	for i := range replays {
		if replays[i].Type == "replay" && replays[i].Seq > last {
			last = replays[i].Seq
		}
	}
	return last
}

// turnNeutralSystemSubtypes are the claude system frames a background task
// emits with or without a turn in flight. task_started is not among them: it
// belongs to the turn whose tool call launched the task. session_title_changed
// is session metadata: --name writes one at spawn, before any turn, so a
// session that never had a turn holds only it. peer_message_hold reports a
// cross-session message held, released or dropped, often after the turn's
// result; a released one is followed by its user replay, which decides.
var turnNeutralSystemSubtypes = [...]string{"task_progress", "task_updated", "task_notification", "background_tasks_changed", "session_title_changed", "peer_message_hold"}

// commandLifecycleType is the frame the CLI brackets every input command with
// (queued / started / completed). "completed" lands after the turn's result,
// so it would read as a turn still running; the user replay and result
// between the brackets already decide.
const commandLifecycleType = "command_lifecycle"

// turnNeutralLinePrefixes are those frames' line heads as the CLI writes them.
var turnNeutralLinePrefixes = func() (p [len(turnNeutralSystemSubtypes)]string) {
	for i, st := range turnNeutralSystemSubtypes {
		p[i] = `{"type":"system","subtype":"` + st + `"`
	}
	return p
}()

// isTurnNeutralLine reports whether line is a turn-neutral frame recognisable
// without decoding it. A miss (other key order) is caught by isTurnNeutralEvent.
func isTurnNeutralLine(line string) bool {
	if strings.HasPrefix(line, `{"type":"`+commandLifecycleType+`"`) {
		return true
	}
	for _, p := range turnNeutralLinePrefixes {
		if strings.HasPrefix(line, p) {
			return true
		}
	}
	return false
}

// isTurnNeutralEvent reports whether ev carries no turn state, so
// reconnectVerdict must skip it. Besides the background-task frames this is
// control_ack, the receipt for a naozhi-originated control RPC (ModelSetter):
// an idle session that switched models leaves it as the LAST buffered line,
// and counting it would park the session in StateRunning after a restart. So
// would metadata, a usage report kiro also writes after a turn it failed.
func isTurnNeutralEvent(ev clievent.Event) bool {
	if ev.Type == "control_ack" || ev.Type == "metadata" || ev.Type == commandLifecycleType {
		return true
	}
	return ev.Type == "system" && slices.Contains(turnNeutralSystemSubtypes[:], ev.SubType)
}

// shimLineReader adapts the shim connection to LineReader for the Init handshake.
type shimLineReader struct {
	proc *Process
}

// shimLineReaderMaxSkips caps the non-stdout frames the Init handshake swallows
// before bailing, so a buggy/hostile shim streaming stderr / pong forever cannot
// wedge proto.Init — LineReader has no ctx (#633), so this is the structural
// timeout. 4096 absorbs a realistic startup burst while bounding DoS surface.
const shimLineReaderMaxSkips = 4096

// ReadLine returns the next CLI stdout line from the shim transport, blocking
// until a stdout frame arrives or the shim signals CLI exit. Every frame is a
// JSON shimMsg envelope; `stdout` carries one CLI line (trailing \n stripped),
// `cli_exited` returns a descriptive terminal error, and other / unparseable
// frames are skipped, bounded by shimLineReaderMaxSkips. eof==true means no
// more lines will arrive and excludes non-nil data (LineReader contract).
func (r *shimLineReader) ReadLine() ([]byte, bool, error) {
	// LineReader has no ctx (widening it is breaking across both backends), so
	// the skip counter bounds the loop; overflow returns eof=true + error (#633).
	skipped := 0
	for {
		// Bound the per-line read: bufio.Reader.ReadBytes grows without limit, so a
		// giant newline-less line from a hostile shim could OOM the handshake.
		// Accumulate ReadSlice chunks under maxScannerBufBytes (#2183).
		var rawLine []byte
		for {
			chunk, err := r.proc.link.r.ReadSlice('\n')
			if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
				// A partial chunk on a terminal error is useless; the connection is going away.
				return nil, true, err
			}
			if len(rawLine)+len(chunk) > maxScannerBufBytes {
				return nil, true, fmt.Errorf("shim init line exceeds %d bytes", maxScannerBufBytes)
			}
			rawLine = append(rawLine, chunk...)
			if err == nil {
				break // terminator found
			}
			// ErrBufferFull: keep reading until newline or cap.
		}
		var msg shimMsg
		if json.Unmarshal(rawLine, &msg) != nil {
			skipped++
			if skipped > shimLineReaderMaxSkips {
				return nil, true, fmt.Errorf("shim sent %d unparseable frames during init without stdout", skipped)
			}
			continue
		}
		if msg.Type == "stdout" {
			r.proc.sawOutput.Store(true)
			return []byte(msg.Line), false, nil
		}
		if msg.Type == "cli_exited" {
			return nil, true, initExitError(msg, r.proc.adoptExitStderrTail(msg.StderrTail))
		}
		if msg.Type == "stderr" {
			r.proc.recordStderrLine(sanitizeStderrLine(msg.Line))
		}
		// Skip other frame types (stderr, kept for the tail above; pong, ...)
		// but bound the loop.
		skipped++
		if skipped > shimLineReaderMaxSkips {
			return nil, true, fmt.Errorf("shim sent %d non-stdout frames during init without stdout (last type=%q)", skipped, msg.Type)
		}
	}
}

// errInitCLIExited is the cause of an Init handshake the CLI exited during.
var errInitCLIExited = errors.New("cli exited during init")

// initExitedError is the Init handshake's error for a CLI that exited before
// answering. It matches errInitCLIExited and clierr.ErrProcessExited; for a
// non-zero code errors.As yields a *clierr.ProcessExitedError with the class
// the stderr names. The CLI is still starting, so output it wrote to the
// handshake does not void the class. Error() quotes the first stderr line.
type initExitedError struct {
	code  int64
	exit  error // *clierr.ProcessExitedError, or the bare sentinel for code <= 0
	cause string
}

func (e *initExitedError) Error() string {
	if e.cause != "" {
		return fmt.Sprintf("%s (code %d): %s", errInitCLIExited, e.code, e.cause)
	}
	return fmt.Sprintf("%s (code %d)", errInitCLIExited, e.code)
}

func (e *initExitedError) Unwrap() []error { return []error{errInitCLIExited, e.exit} }

// initExitError is the initExitedError for the cli_exited frame msg.
func initExitError(msg shimMsg, tail []string) error {
	e := &initExitedError{exit: clierr.ErrProcessExited, cause: stderrTailSummary(tail)}
	if msg.Code.Present {
		e.code = msg.Code.Value
	}
	if e.code > 0 {
		e.exit = &clierr.ProcessExitedError{Code: e.code, Class: classifyExit(e.code, tail)}
	}
	return e
}

// initHandshake runs proto's Init handshake over proc's shim link, before
// readLoop owns it; a failure is a *spawnInitError.
func initHandshake(proto Protocol, proc *Process, resumeID, cwd string) (string, error) {
	rw := &JSONRW{W: proc.link.stdinWriter(), R: &shimLineReader{proc: proc}}
	sessionID, err := proto.Init(rw, resumeID, cwd)
	if err != nil {
		return "", &spawnInitError{err}
	}
	return sessionID, nil
}

// spawnInitError is Spawn's error for a failed Init handshake: it reads
// "protocol init: <cause>" and matches clierr.ErrSpawnInit and the cause.
type spawnInitError struct{ err error }

func (e *spawnInitError) Error() string   { return "protocol init: " + e.err.Error() }
func (e *spawnInitError) Unwrap() []error { return []error{clierr.ErrSpawnInit, e.err} }

// resumeRejected marks err, from the resume step of an Init handshake, as
// clierr.ErrResumeRejected when the backend answered it with an RPC error or
// exited on it; a timeout or a broken connection says nothing about the
// session. Nor does an exit whose stderr names auth, MCP config or a missing
// runtime: a fresh spawn fails the same way, so it stays a startup failure
// and the resume is kept for the retry after the operator's fix, as for
// claude's (session's startupFailure.dropsResume).
func resumeRejected(err error) error {
	if errors.Is(err, ErrACPRPC) || errors.Is(err, ErrCodexRPC) || errors.Is(err, errInitCLIExited) && exitNamesSession(err) {
		return fmt.Errorf("%w: %w", clierr.ErrResumeRejected, err)
	}
	return err
}

// exitNamesSession reports whether the exit err carries may be the resumed
// session's own: a stale id, a cause stderr does not name, or no code to
// classify.
func exitNamesSession(err error) bool {
	var pe *clierr.ProcessExitedError
	return !errors.As(err, &pe) || pe.Class == clierr.ExitResumeNotFound || pe.Class == clierr.ExitUnknown
}
