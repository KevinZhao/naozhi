// Package agent runs the Planner's two sessions (docs/rfc/planner.md §15.1
// P3a, §4.1, §15.24 D148): its launch spec, keeping each alive, the change of
// shift, and the entry messages take to them. The front, planner:main, takes
// the user's messages with a deterministic snapshot before each and a receipt
// within a second, on the tools any session of the user's has (D149); the
// back, planner:bg, everything else the gateway and the sessions bring in
// (Pair routes by source), on read tools alone. Each is a Claude CLI session;
// nothing here calls a model directly.
package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/naozhi/naozhi/internal/apierr"
	"github.com/naozhi/naozhi/internal/claudefs"
	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/datadir"
	"github.com/naozhi/naozhi/internal/osutil"
	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/journal"
	"github.com/naozhi/naozhi/internal/planner/parked"
	"github.com/naozhi/naozhi/internal/planner/workspace"
	"github.com/naozhi/naozhi/internal/session/sessionview"
	"github.com/naozhi/naozhi/internal/sessionkey"
	"github.com/naozhi/naozhi/internal/textutil"
)

// Launch spec (§15.1, §4.1).
const (
	Model  = "claude-opus-5-6[1m]"
	Effort = "medium"
	// PromptCacheTTL keeps the Planner's prompt cache an hour (§5.2): its
	// turns are often more than the default 5 minutes apart, and each miss
	// rewrites a context of 100k+ tokens.
	PromptCacheTTL = "1h"
	// backendClaude is the backend both sessions run on: their launch spec
	// is the claude CLI's.
	backendClaude = "claude"
)

// NameFor is the front Planner's --name for the state root root: "planner-"
// and a short hash of the root's absolute path. Every naozhi on a machine
// shares CC's cross-session channel, so a fixed name would take another
// instance's reports; the hash keeps the name the same across restarts and
// shift changes (D92).
func NameFor(root string) string { return "planner-" + rootHash(root) }

// BackNameFor is the back Planner's: the name the sessions it dispatched are
// told to report to. It differs from the front's, so a cross-session message
// finds the one session meant (Router.SessionKeyForCLIName takes the smallest
// key on a name two sessions share).
func BackNameFor(root string) string { return "planner-bg-" + rootHash(root) }

func rootHash(root string) string {
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	sum := sha256.Sum256([]byte(root))
	return hex.EncodeToString(sum[:3])
}

// ReceiptText is the gateway's receipt for a user message (§4.1 先回执再干活).
const ReceiptText = "收到，正在看"

// Timing.
const (
	// interval is the reconcile period: revival and the shift-change check.
	interval = time.Minute
	// shiftHour:shiftMinute local is where a shift's day starts (shiftDay),
	// the morning brief's time. The shift itself changes only by size or by
	// prompt version (D130).
	shiftHour, shiftMinute = 8, 30
	// handoffWait is how long the outgoing session has to write its summary.
	handoffWait = 3 * time.Minute
	// A change of shift whose summary could not be written is put off
	// handoffRetry and tried again, the conversation kept. While the model
	// cannot be reached (handoffUnreachable) that goes on however long: a
	// credential expired overnight comes back in the morning. A turn that
	// failed, timed out or said nothing waits handoffRetry longer each time,
	// and the handoffTries-th in a row changes the shift with none, so a
	// conversation that cannot answer at all is still replaced.
	handoffRetry = 10 * time.Minute
	handoffTries = 3
	// handoffMaxRunes caps a stored summary. The prompt asks for 2,000 字
	// (§15.12 ⑧); a little over it is kept whole rather than cut mid-line.
	handoffMaxRunes = 3000
	// The front's conversation whose last call was sent more than
	// sizeShiftTokens (input + cache_read + cache_creation) changes shift
	// once the Planner has been idle sizeShiftIdle, at most once per
	// sizeShiftGap since the conversation started (§15.12 ⑧, D106).
	sizeShiftTokens = 250_000
	sizeShiftIdle   = 5 * time.Minute
	sizeShiftGap    = 2 * time.Hour
	// The back's holds nothing that is not in a file (ledger, digests, logs,
	// sidecars), so it starts over, with no summary, once it grew backGrowTokens,
	// is a day old, or its prompt cache expired with more than backColdGrow on
	// it, and nothing runs or waits (§15.24, D148). The growth is counted from
	// the conversation's first call, whose size is the prompt's and the tools'
	// and says nothing of how much was talked since.
	backGrowTokens = 60_000
	backSizeIdle   = time.Minute
	backSizeGap    = 15 * time.Minute
	backMaxAge     = 24 * time.Hour
	// backCacheIdle is PromptCacheTTL as a duration: a conversation quiet for
	// as long is written to the cache whole by its next call, at the dearest
	// rate, where a new one writes only what every conversation begins with.
	// Under backColdGrow a new one saves too little to be worth it.
	backCacheIdle = time.Hour
	backColdGrow  = 15_000
	// reviveBackoff doubles from its base after each failed revival, up to
	// its cap.
	reviveBackoffBase = time.Minute
	reviveBackoffMax  = 30 * time.Minute
	// maxMessageBytes caps a user message, the dashboard send's cap.
	maxMessageBytes = 1 << 20
)

// policy is how a session's conversation is kept: the front's is long, with a
// handoff summary when it is replaced; the back's is short and starts over
// with none (§15.24, D148).
type policy struct {
	// handoff: a change of shift asks the outgoing session for a summary.
	handoff bool
	// A conversation whose last call was sent more than sizeTokens changes
	// shift once its transcript has been quiet sizeIdle, at most once per
	// sizeGap since it started; maxAge (0 for none) is how old one may get.
	// With fromStart the tokens are those past the conversation's first call.
	sizeTokens int64
	fromStart  bool
	sizeIdle   time.Duration
	sizeGap    time.Duration
	maxAge     time.Duration
	// inbound is the session's crossSessionInbound: the front only notes a
	// cross-session message ("hold"), the back runs it as a turn.
	inbound string
}

var (
	frontPolicy = policy{handoff: true, sizeTokens: sizeShiftTokens, sizeIdle: sizeShiftIdle, sizeGap: sizeShiftGap, inbound: "hold"}
	backPolicy  = policy{sizeTokens: backGrowTokens, fromStart: true, sizeIdle: backSizeIdle, sizeGap: backSizeGap, maxAge: backMaxAge, inbound: "accept"}
)

// Errors Send and SetStopped report; the HTTP layer maps them to statuses.
var (
	ErrOff      = errors.New("未开启 Planner（planner.enabled）")
	ErrStopped  = errors.New("已停用 Planner")
	ErrNotReady = errors.New("正在启动 Planner，请稍后再试")
	ErrEmpty    = errors.New("消息为空")
	ErrTooLong  = errors.New("消息太长")
	ErrNoRef    = errors.New("没有这个会话")
)

// SessionState is what the router knows of one Planner session.
type SessionState struct {
	Exists bool
	// Alive is a running process; a suspended session only has an ID.
	Alive bool
	// Running is a turn in flight.
	Running   bool
	SessionID string
}

// Sessions is the session router as the Planner's lifecycle uses it.
type Sessions interface {
	State(key string) SessionState
	// Ensure creates key's session, or revives it (resuming its
	// conversation), with opts.
	Ensure(ctx context.Context, key string, opts sessionview.AgentOpts) error
	// Recreate replaces key's session with a fresh conversation.
	Recreate(ctx context.Context, key string, opts sessionview.AgentOpts) error
	// Release stops key's process and keeps the session for a later resume;
	// false while a turn runs.
	Release(key string) bool
	// Background reports whether key's process still runs something in the
	// background (a shell command, a Monitor, a sub-agent): a Release would
	// end it with the process.
	Background(key string) bool
	// Label is a session's title, "" when unknown.
	Label(key string) string
	// Name is a session's cross-session name, "" when unknown.
	Name(key string) string
	// CompactedSince reports whether key's conversation may have been
	// compacted since t, so what it was told then may be summarised away.
	CompactedSince(key string, t time.Time) bool
}

// Turns is the gateway's turn entry for the Planner.
type Turns interface {
	// SubmitPlanner runs text and images (nil for none) from src as a turn
	// on key, spawning it with opts; said (nil for none) is the user's own
	// words in it, recorded with the request; done (nil for none) gets the
	// reply, or the error the turn ended with, the CLI's text of it as the
	// reply when an API error ended it. queued is text waiting behind
	// a turn already running.
	SubmitPlanner(key string, src Source, said *Words, text string, images []clievent.Attachment, opts sessionview.AgentOpts, done func(reply string, err error)) (queued bool, err error)
	// PlannerTurnSources is the sources of key's requests in flight,
	// sorted (TurnSources); none between turns.
	PlannerTurnSources(key string) []Source
	// PlannerTurnWords is the user's words of key's requests in flight,
	// oldest first (TurnWords); none between turns.
	PlannerTurnWords(key string) []Words
	// PlannerPending is how many requests on key were submitted and have
	// neither finished nor been dropped, running or queued; a request not
	// begun is in no PlannerTurnSources.
	PlannerPending(key string) int
	// PlannerReceipt shows text in key's conversation as a system event,
	// never sent to the CLI.
	PlannerReceipt(key, text string)
	// PlannerNote writes text into key's conversation history as a system
	// event, never sent to the CLI; the history is in memory.
	PlannerNote(key, text string)
	// DropPlannerQueue discards the messages queued for key's next turn.
	DropPlannerQueue(key string)
}

// Config wires an Agent.
type Config struct {
	// Key is the session this Agent keeps: sessionkey.PlannerMainKey, or with
	// Back sessionkey.PlannerBgKey; "" is the role's own.
	Key string
	// Back makes the Agent the back Planner: it keeps no handoff (a change of
	// shift starts over with no summary, by size or age), takes no stop
	// switch of its own (Leader's) and its state is Layout.PlannerBgAgentPath.
	Back bool
	// Leader is the front Agent whose stop switch governs a back one.
	Leader *Agent
	// Enabled is planner.enabled.
	Enabled bool
	// Layout is the session store's data layout; the state root, the
	// Planner's working directory and its own state live under it.
	Layout datadir.Layout
	// Home is the user's home directory (auto-memory, credential rules).
	Home string
	// DenyPaths are more absolute paths the Planner must not read (the
	// config file, a shim state directory outside the data root).
	DenyPaths []string
	Sessions  Sessions
	// Base is the options a session the user opens starts with (the general
	// agent's): the front's tools are those (D149), so it starts from them and
	// keeps the Planner's own model, name, prompt and credential deny rules.
	// The back takes none of it.
	Base sessionview.AgentOpts
	// Workspaces are the registered workspaces: their directories and aliases
	// shape the read rules, their names the status; nil is none.
	Workspaces *workspace.Registry
	// Journal keeps the gateway's notes in the conversation (Note) across
	// restarts; nil keeps them in memory only.
	Journal *journal.Journal
	// Promises feeds the front's snapshot the open promises; nil leaves the
	// section out.
	Promises func() []Promise
	// Fronts feeds the snapshot the lines of work in progress (§15.17); nil
	// leaves the section out.
	Fronts func() []front.Front
	// Items feeds the snapshot the ledger's open items, each under its line
	// (front.Store.Items, §15.23); nil counts none.
	Items func() []front.Item
	// MCPConfig is cli.mcp_config's absolute path: the back gets the read
	// tools of the servers in it that it knows (tools.go). "" gives it none.
	// The front starts on the router-wide one, as any session.
	MCPConfig string
	// OwnSettings is whether the session spawns on the naozhi-owned settings
	// file (naozhi_settings.enabled): only then are the back's allow rules
	// its whole grant, and only then does it get Bash for gh's reads. With
	// the CLI loading ~/.claude/settings.json itself, an allow rule there
	// (Bash(aws *)) would open with it.
	OwnSettings bool
	// ClaudeDir is the Claude CLI's directory: the Planner's transcript (its
	// context size, for the change of shift by size) and the auto-memory the
	// remember block writes. "" turns both off.
	ClaudeDir string
	// PromptFresh is whether the claude CLI on this machine knows
	// --system-prompt-snapshot (promptFresh), asked once per run: the front
	// then passes it and takes a new prompt on its conversation. A CLI
	// without it exits on the flag, so the front starts without and a new
	// prompt changes its shift.
	PromptFresh bool
	// Now is the wall clock; nil is time.Now.
	Now func() time.Time
}

// Status is the Planner's state as GET /api/planner reports it.
type Status struct {
	Enabled bool   `json:"enabled"`
	Stopped bool   `json:"stopped"`
	Key     string `json:"key"`
	Alive   bool   `json:"alive"`
	// Running is a turn of this session in flight, a turn cut off without
	// a result included.
	Running bool `json:"running"`
	// Back is how many requests the back session has under way, the one
	// running and the ones waiting behind it; 0 while it is idle. The page
	// says 后台在处理 N 件 (§15.24 第 2 期): what the gateway and the
	// sessions bring in is worked on out of the conversation's sight.
	Back int `json:"back,omitempty"`
	// Shift is the day of the current conversation's shift (YYYY-MM-DD).
	Shift string `json:"shift,omitempty"`
	// Workspaces names the registered workspaces by ID, for the page to
	// show a workspace the Planner wrote by its ID by name.
	Workspaces map[string]string `json:"workspaces,omitempty"`
}

// persisted is agent.json, and the back's agent-bg.json.
type persisted struct {
	V       int    `json:"v"`
	Stopped bool   `json:"stopped"`
	Shift   string `json:"shift,omitempty"`
	// Prompt is the prompt version the session runs on: the one its live
	// process started with, or where a resume keeps a conversation's first
	// prompt (the back's, the front's on a CLI without promptFresh) the one
	// its conversation began with. A newer one restarts the front on its
	// conversation, or changes its shift on such a CLI; the back starts over.
	Prompt int `json:"prompt,omitempty"`
	// Handoff names a stored summary not yet handed to a new conversation
	// (its restart failed, or the send did): the shift day, or the day and
	// prompt version for a change forced by an upgrade.
	Handoff string `json:"handoff,omitempty"`
	// ShiftAt is when the current conversation started its shift: a change
	// by size waits sizeShiftGap from it.
	ShiftAt time.Time `json:"shift_at,omitzero"`
	// Scope fingerprints the scope the live process started with (scope.sum).
	// Kept here because a restart of naozhi keeps a process a shim holds:
	// what it started with is not what this binary would start it with after
	// an upgrade that moved the tools or the rules.
	Scope string `json:"scope,omitempty"`
	// Held is the lines waiting to ride on a receipt and the watched
	// sessions' turn ends waiting (held.go), kept so a restart loses none.
	Held []heldReceipt `json:"held,omitempty"`
	// Owed is the user's answers whose turn failed, to be sent again
	// (owed.go).
	Owed []owedAnswer `json:"owed,omitempty"`
	// Dispatched are the sessions the front dispatched that no snapshot it
	// ran with listed yet (RecordDispatched).
	Dispatched []Dispatched `json:"dispatched,omitempty"`
}

// Agent keeps one Planner session running: planner:main for the user, or
// with Config.Back planner:bg for everything else.
type Agent struct {
	cfg  Config
	wake chan struct{}
	// key is the session kept, name its --name (NameFor, BackNameFor).
	key, name string
	// promptVersion is the version of the system prompt it spawns with, and
	// pol how its conversation is kept (frontPolicy, backPolicy).
	promptVersion int
	pol           policy
	// followers are the back Agents this front's stop switch governs.
	followers []*Agent

	mu    sync.Mutex
	state persisted
	opts  sessionview.AgentOpts
	turns Turns
	// done is closed as this run of naozhi ends (carriedOver); nil until
	// Start.
	done <-chan struct{}
	// failures and retryAt pace revival after failed spawns.
	failures int
	retryAt  time.Time
	// lastSnap is the last full snapshot a turn of the current
	// conversation ran with (nextSnapshot); zero once the conversation may
	// not hold it. snapGen counts the forgets: a turn submitted before one
	// records nothing at its end.
	lastSnap sentSnapshot
	snapGen  uint64
	// shifting is set through a shift change: from the handoff turn's end
	// until the new conversation starts, an idle Planner on the old
	// session ID is not where a message goes.
	shifting bool
	// cur is the scope the spawn options carry; state.Scope fingerprints the
	// one the running process started with. Once the workspace registry or
	// cli.mcp_config moves cur, an idle Planner restarts on its conversation
	// to take it (§15.12 ⑧).
	cur scope
	// handoffFails counts the changes of shift put off in a row for want of
	// a summary; until shiftRetryAt none is tried again.
	handoffFails int
	shiftRetryAt time.Time
	// ctxSeen caches the context size of the transcript as last read, by its
	// size and modification time, so an idle Planner's tail is read once.
	ctxSeen ctxReading
	// tasks lists the 任务 for the handoff's index (SetTaskIndex); nil
	// leaves the index out.
	tasks func() []TaskLine
	// routines lists the standing tasks for the snapshot (SetRoutines); nil
	// leaves the section out.
	routines func() []Routine
	// topics lists the topics lately dispatched for the snapshot
	// (SetTopics); nil leaves the line out.
	topics func() []Topic
	// parked is the 搁置区 the handoff check and the park block move the
	// "等你定" items into (§15.14 ⑤).
	parked *parked.Store
	// tellMu serializes Tell, from the lines waiting read to their drop.
	tellMu sync.Mutex
	// watchSent is, per watched session, when a turn last went with its
	// line (flushWatch): the next waits watchEvery from it. watchNow checks
	// a waiting line as it goes out (SetWatchNow); nil sends it as held.
	// Neither is kept across a restart: the first line after one goes afresh.
	watchSent map[string]time.Time
	watchNow  func(key, line string) (fresh string, ok bool)
}

// ctxReading is one read of the Planner transcript's context size: tokens is
// its last call's, base what the policy counts from (the first call's with
// fromStart, else 0). present is false when either could not be read.
type ctxReading struct {
	path         string
	size         int64
	mod          time.Time
	tokens, base int64
	present      bool
}

// sentSnapshot is a full snapshot as a turn ran with it: its body (the
// block without its times, renderSnapshotKey), when it was rendered, and in
// which conversation ("" when the CLI had not named it).
type sentSnapshot struct {
	body string
	at   time.Time
	sid  string
}

// New loads the Planner's state. It starts nothing: Start does, once the
// gateway's turn entry and the health monitor exist.
func New(cfg Config) *Agent {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Enabled && cfg.Layout.PlannerRoot() == "" {
		slog.Warn("planner: no state root (session.store_path); planner.enabled ignored")
		cfg.Enabled = false
	}
	if cfg.Key == "" {
		cfg.Key = sessionkey.PlannerMainKey
		if cfg.Back {
			cfg.Key = sessionkey.PlannerBgKey
		}
	}
	a := &Agent{cfg: cfg, wake: make(chan struct{}, 1), key: cfg.Key, name: NameFor(cfg.Layout.PlannerRoot()),
		promptVersion: PromptVersionFront, pol: frontPolicy,
		parked: parked.New(cfg.Layout.PlannerParkedPath(), cfg.Layout.PlannerDecidePath(), cfg.Now)}
	if cfg.Back {
		a.name, a.promptVersion, a.pol = BackNameFor(cfg.Layout.PlannerRoot()), PromptVersionBack, backPolicy
		if cfg.Leader != nil {
			cfg.Leader.mu.Lock()
			cfg.Leader.followers = append(cfg.Leader.followers, a)
			cfg.Leader.mu.Unlock()
		}
	}
	a.state = loadState(a.statePath(), cfg.Back)
	a.opts = a.buildOpts()
	return a
}

// statePath is where this session's state is kept.
func (a *Agent) statePath() string {
	if a.cfg.Back {
		return a.cfg.Layout.PlannerBgAgentPath()
	}
	return a.cfg.Layout.PlannerAgentPath()
}

// workDir is this session's working directory.
func (a *Agent) workDir() string {
	if a.cfg.Back {
		return a.cfg.Layout.PlannerBgWorkDir()
	}
	return a.cfg.Layout.PlannerWorkDir()
}

// stopped reports the runtime switch: the front's own, which the back reads.
func (a *Agent) stopped() bool {
	if l := a.cfg.Leader; l != nil {
		return l.stopped()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state.Stopped
}

func loadState(path string, back bool) persisted {
	st := persisted{V: 1}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return st
	case err == nil:
		if err = json.Unmarshal(data, &st); err == nil {
			return st
		}
	}
	if back {
		// The stop switch is the front's: what an unreadable file loses here
		// is the lines waiting, which the sessions' next turn ends tell again.
		slog.Warn("planner: back state unreadable; starting afresh", "path", path, "err", err)
		return st
	}
	// An unreadable file may hold a stop: fail closed, the switch turns it
	// back on.
	slog.Warn("planner: state unreadable; starting stopped", "path", path, "err", err)
	return persisted{V: 1, Stopped: true}
}

func (a *Agent) saveLocked() {
	path := a.statePath()
	data, err := json.MarshalIndent(a.state, "", "  ")
	if err == nil {
		if err = datadir.EnsureDir(filepath.Dir(path)); err == nil {
			err = osutil.WriteFileAtomic(path, data, 0o600)
		}
	}
	if err != nil {
		slog.Warn("planner: save state", "path", path, "err", err)
	}
}

// Name is the session's cross-session name. The back's is the one the
// sessions the Planner dispatches report to.
func (a *Agent) Name() string { return a.name }

// Busy reports whether a turn of this session is running.
func (a *Agent) Busy() bool { return a.cfg.Sessions.State(a.key).Running }

// Opts is the session's spawn options. Every argv-bearing field rides in
// the shim's SpawnOverlay, so a restart rebuilds the same argv.
func (a *Agent) Opts() sessionview.AgentOpts {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.opts
}

// promptFresh has the CLI send the system prompt it was started with rather
// than the one recorded at the conversation's first request, which a resume
// otherwise reuses whatever text it passes (checked 2026-11-30, CLI 2.1.330:
// with it a resume answers by the new text, and the cache still hits between
// launches on the same text). The front keeps its conversation across a
// prompt upgrade (D148), so without it a new prompt would reach it only
// after a compaction.
var promptFresh = []string{"--system-prompt-snapshot", "off"}

// PromptFreshFlag is the flag of promptFresh, for the one who asks the CLI
// whether it knows it (Config.PromptFresh).
const PromptFreshFlag = "--system-prompt-snapshot"

// frontArgs are the front's extra arguments: the general agent's, and
// promptFresh where the CLI knows it. What Config.PromptFresh says holds for
// the run, so every spawn of it builds the same argv; a CLI upgraded since
// moves the scope's fingerprint at the next start of naozhi, and the front
// restarts on its conversation once idle (refreshScope).
func (a *Agent) frontArgs() []string {
	if !a.cfg.PromptFresh {
		return a.baseArgs()
	}
	return slices.Concat(a.baseArgs(), promptFresh)
}

// keepsFirstPrompt reports whether a resume of this session's conversation
// runs on the prompt the conversation began with, whatever the process is
// started with: the back's always (it starts over instead), the front's on a
// CLI without promptFresh.
func (a *Agent) keepsFirstPrompt() bool { return a.cfg.Back || !a.cfg.PromptFresh }

// buildOpts is the launch spec with the scope as it is now, which becomes
// a.cur. The caller holds a.mu or is New.
func (a *Agent) buildOpts() sessionview.AgentOpts {
	root := a.cfg.Layout.PlannerRoot()
	var opts sessionview.AgentOpts
	if a.cfg.Back {
		opts = sessionview.AgentOpts{
			// Rendered as --append-system-prompt.
			SystemPrompt:   backPrompt(a.promptVersion, root, a.name, memoryIndexes(a.cfg.Home)),
			PermissionMode: "dontAsk",
			// Only the servers of the scope's own --mcp-config, never the
			// router-wide cli.mcp_config with its write tools' servers whole.
			StrictMCPConfig: true,
		}
	} else {
		// A session of the user's own, as the dashboard would start one: the
		// router-wide permission mode and MCP servers, every built-in tool.
		opts = a.cfg.Base
		opts.DefaultBackend = ""
		opts.ExtraArgs = a.frontArgs()
		opts.SystemPrompt = strings.TrimSpace(opts.SystemPrompt + "\n\n" + frontPrompt(a.promptVersion, root))
	}
	opts.Model, opts.Effort, opts.Backend = Model, Effort, backendClaude
	opts.Workspace, opts.Exempt, opts.Name = a.workDir(), true, a.name
	opts.CrossSessionInbound, opts.PromptCacheTTL = a.pol.inbound, PromptCacheTTL
	a.cur = a.scope()
	a.cur.apply(&opts)
	return opts
}

// absRule is the permission-rule form of a path made absolute
// ("//abs/path").
func absRule(tool, path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return tool + "(/" + filepath.ToSlash(path) + ")"
}

// ReadRules are the back Planner's read scope as permission rules, allow then
// deny: the meeting summary session reads the same projects and clues with the
// same credentials kept out (docs/rfc/meeting-notes.md §4).
func (a *Agent) ReadRules() (allow, deny []string) { return a.readRules() }

// readRules are the back's allow and deny rules, both built on one read of
// the workspace aliases so a spelling the allow rules open is one the deny
// rules close. The front has the deny rules alone (frontScope).
func (a *Agent) readRules() (allow, deny []string) {
	aliases := a.cfg.Workspaces.LocalAliases()
	allow = allowRules(a.cfg.Layout.PlannerRoot(), a.cfg.Layout.EventsRoot(), a.cfg.Workspaces.LocalPaths(), aliases)
	return allow, a.denyRules(aliases)
}

// allowRules are what the Planner may read outside its working directory:
// the user's home (D129: a project not registered as a workspace, the
// transcripts, the "懂你" sources), its state root and the event logs
// index.json points at, and the registered workspaces on this node, which
// may lie outside home (RFC §4.1; Read rules also cover Grep and Glob).
// Under dontAsk anything else is refused; denyRules still win inside these
// trees. A workspace registered later is picked up once the Planner is next
// idle (refreshScope). A read through a symlink is not allowed by the rule
// for the resolved directory alone (the CLI checks the spelling as written),
// so a workspace's aliases (the spellings sessions reached it by, as the
// snapshot and reports give it) get rules of their own, after the paths and
// sorted, keeping the list stable between refreshes.
func allowRules(root, events string, workspaces []string, aliases map[string]string) []string {
	rules := []string{
		absRule("Read", filepath.Join(root, "**")),
		absRule("Read", filepath.Join(events, "**")),
		"Read(~/**)",
	}
	for _, ws := range workspaces {
		if r := absRule("Read", filepath.Join(ws, "**")); !slices.Contains(rules, r) {
			rules = append(rules, r)
		}
	}
	for _, alias := range slices.Sorted(maps.Keys(aliases)) {
		if r := absRule("Read", filepath.Join(alias, "**")); !slices.Contains(rules, r) {
			rules = append(rules, r)
		}
	}
	return rules
}

// spellings are the paths the Planner may name dir by: dir made absolute,
// dir with its symlinks resolved, and dir under each workspace alias whose
// directory holds it. A deny rule written for one spelling would leave the
// file readable by another an allow rule covers, so each gets one. dir need
// not exist yet: the part that does is resolved and the rest kept, so the
// rules do not change (and restart the Planner) once it is created.
func spellings(dir string, aliases map[string]string) []string {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	out := []string{dir}
	if real := resolveExisting(dir); real != dir {
		out = append(out, real)
	}
	for _, alias := range slices.Sorted(maps.Keys(aliases)) {
		target := aliases[alias]
		for _, p := range out[:min(len(out), 2)] {
			var s string
			if p == target {
				s = alias
			} else if rest, ok := strings.CutPrefix(p, target+string(filepath.Separator)); ok {
				s = filepath.Join(alias, rest)
			}
			if s != "" && !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	return out
}

// resolveExisting resolves the symlinks of p's longest existing ancestor
// and keeps the components below it.
func resolveExisting(p string) string {
	var rest []string
	for cur := p; ; {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(append([]string{real}, rest...)...)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		rest = append([]string{filepath.Base(cur)}, rest...)
		cur = parent
	}
}

// insideRules carry deny rules rooted at dir (pats relative to it, "" for
// dir itself) to the aliases whose directory lies inside dir. A file
// reached through such an alias is matched only by the alias's spelling,
// which is no spelling of dir, so spellings misses it. An alias gets what
// the pattern still matches below its directory, or all of it when the
// pattern names a tree the directory sits in.
func insideRules(dir string, pats []string, aliases map[string]string) []string {
	bases := spellings(dir, nil)
	var rules []string
	for _, alias := range slices.Sorted(maps.Keys(aliases)) {
		for _, b := range bases {
			rel, ok := strings.CutPrefix(aliases[alias], b+string(filepath.Separator))
			if !ok {
				continue
			}
			for _, p := range pats {
				if tail, ok := patternBelow(p, rel); ok {
					if r := absRule("Read", filepath.Join(alias, tail)); !slices.Contains(rules, r) {
						rules = append(rules, r)
					}
				}
			}
			break
		}
	}
	return rules
}

// patternBelow is what pat, relative to a directory, matches below its
// subdirectory rel: the rest of pat once its leading components matched
// rel's, "**" when pat names rel or one of its ancestors (a denied
// directory covers what is in it), the pattern from a "**" on since that
// spans any depth. ok is false when pat matches nothing below rel.
func patternBelow(pat, rel string) (string, bool) {
	var pc []string
	if pat != "" {
		pc = strings.Split(filepath.ToSlash(pat), "/")
	}
	rc := strings.Split(filepath.ToSlash(rel), "/")
	for i, r := range rc {
		if i == len(pc) {
			return "**", true
		}
		if pc[i] == "**" {
			return filepath.FromSlash(path.Join(pc[i:]...)), true
		}
		if m, err := path.Match(pc[i], r); err != nil || !m {
			return "", false
		}
	}
	if len(pc) == len(rc) {
		return "**", true
	}
	return filepath.FromSlash(path.Join(pc[len(rc):]...)), true
}

// spelledRules deny pats, relative to dir, under every spelling of dir and
// inside every alias that lies within it.
func spelledRules(dir string, pats []string, aliases map[string]string) []string {
	var rules []string
	for _, s := range spellings(dir, aliases) {
		for _, p := range pats {
			rules = append(rules, absRule("Read", filepath.Join(s, p)))
		}
	}
	return append(rules, insideRules(dir, pats, aliases)...)
}

// homeDeny are the home-relative credential paths §15.1 lists, and, with
// the whole home readable (D129), the other places a login keeps secrets:
// the Midway cookie, the keychains and browser profiles under Library, the
// tools' config directories, the shell's history and startup files.
var homeDeny = []string{
	".aws/**", ".ssh/**",
	".naozhi/*.yaml", ".naozhi/**/*.yaml", ".naozhi/*.json", ".naozhi/shims/**", ".naozhi/access-profile-secrets/**",
	".gnupg/**", ".config/**", ".docker/config.json", ".kube/**",
	".netrc", ".git-credentials", ".npmrc",
	".claude.json", ".claude/.credentials.json", ".claude/settings*.json",
	".midway/**", ".ada/**", "Library/**", ".password-store/**",
	".zsh_history", ".bash_history", ".zshenv", ".zshrc", ".zprofile", ".bashrc", ".bash_profile", ".profile",
}

// secretDeny keeps the files that hold credentials by their name unread
// wherever they lie, a repository's working tree included.
var secretDeny = []string{
	"Read(//**/.env)",
	"Read(//**/.env.*)",
	"Read(//**/*.pem)",
	"Read(//**/*.key)",
	"Read(//**/id_rsa*)",
	"Read(//**/id_ed25519*)",
}

// ReadRule is the allow rule for reading path, an absolute path or a
// pattern below one.
func ReadRule(path string) string { return absRule("Read", path) }

// denyRules keep credentials out of reach even inside an allowed tree: the
// home-relative ones (homeDeny), the name-bound ones (secretDeny), the data
// root's secret-bearing files (its config-shaped files, shim state with
// auth tokens, profile secrets, debug captures with API keys) and the extra
// paths, each under every spelling
// (spelledRules). The CLI expands "~" to the one home spelling it was
// given, so the other spellings of home get absolute rules.
func denyRules(home, dataRoot string, extra []string, aliases map[string]string) []string {
	var rules []string
	for _, p := range homeDeny {
		rules = append(rules, "Read(~/"+p+")")
	}
	rules = append(rules, secretDeny...)
	if home != "" {
		pats := make([]string, len(homeDeny))
		for i, p := range homeDeny {
			pats[i] = filepath.FromSlash(p)
		}
		// The first spelling is home as given, which "~" already covers.
		for _, s := range spellings(home, aliases)[1:] {
			for _, p := range pats {
				rules = append(rules, absRule("Read", filepath.Join(s, p)))
			}
		}
		rules = append(rules, insideRules(home, pats, aliases)...)
	}
	if dataRoot != "" {
		rules = append(rules, spelledRules(dataRoot, []string{"*.yaml", filepath.Join("**", "*.yaml"), "*.json", filepath.Join("shims", "**"),
			filepath.Join("access-profile-secrets", "**"), filepath.Join("session-settings", "**"), filepath.Join("cli-debug", "**")}, aliases)...)
	}
	for _, p := range extra {
		if p == "" {
			continue
		}
		pats := []string{""}
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			pats = append(pats, "**")
		}
		rules = append(rules, spelledRules(p, pats, aliases)...)
	}
	return rules
}

// denyRules is the Planner's deny rules: the credentials (denyRules),
// under the spellings aliases adds. A session marked as having read web
// pages or mail keeps its mark on its digest; its event log is no longer
// denied, the Planner reading such sources itself (D129).
func (a *Agent) denyRules(aliases map[string]string) []string {
	return denyRules(a.cfg.Home, a.cfg.Layout.Root(), a.cfg.DenyPaths, aliases)
}

// ReadDeny is the Planner's deny rules as they stand now, for another
// restricted session that reads the user's files (the project patrol's deep
// check): what the Planner may not read, it may not either.
func (a *Agent) ReadDeny() []string {
	return a.denyRules(a.cfg.Workspaces.LocalAliases())
}

// maxMemoryIndexes caps the auto-memory indexes listed in the prompt.
const maxMemoryIndexes = 30

// memoryIndexes lists the auto-memory indexes under home, home-relative.
func memoryIndexes(home string) []string {
	if home == "" {
		return nil
	}
	matches, _ := filepath.Glob(filepath.Join(home, ".claude", "projects", "*", "memory", "MEMORY.md"))
	slices.Sort(matches)
	if len(matches) > maxMemoryIndexes {
		matches = matches[:maxMemoryIndexes]
	}
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		if rel, err := filepath.Rel(home, m); err == nil {
			out = append(out, "~/"+filepath.ToSlash(rel))
		}
	}
	return out
}

// Start runs the lifecycle until ctx ends: it keeps the session alive and
// changes its shift when the conversation grew too large (the back's also
// when it got old or its prompt changed; the front takes a new prompt on its
// conversation, where the CLI knows promptFresh). With planner.enabled off it
// only stops a Planner an earlier run left alive.
func (a *Agent) Start(ctx context.Context, turns Turns) {
	if !a.cfg.Enabled {
		if st := a.cfg.Sessions.State(a.key); st.Alive && a.cfg.Sessions.Release(a.key) {
			slog.Info("planner: disabled; stopped the running Planner")
		}
		return
	}
	if err := datadir.EnsureDir(a.workDir()); err != nil {
		slog.Warn("planner: working directory unusable; not starting", "err", err)
		return
	}
	a.mu.Lock()
	a.turns, a.done = turns, ctx.Done()
	a.mu.Unlock()
	go a.loop(ctx)
}

func (a *Agent) loop(ctx context.Context) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		a.reconcile(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-a.wake:
		}
	}
}

func (a *Agent) poke() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

// reconcile is one lifecycle step: stop when stopped, else revive a dead
// Planner (with backoff) and change the shift when it is due.
func (a *Agent) reconcile(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("planner: reconcile panicked", "panic", r)
		}
	}()
	now := a.cfg.Now()
	stopped := a.stopped()
	a.mu.Lock()
	opts := a.opts
	if stopped && a.cfg.Back {
		// The front drops its stopped Planner's lines at the switch; the back
		// was not there to.
		a.dropWatchLocked()
	}
	a.mu.Unlock()
	if stopped {
		if a.cfg.Sessions.State(a.key).Alive {
			a.cfg.Sessions.Release(a.key)
		}
		return
	}
	st := a.cfg.Sessions.State(a.key)
	if !st.Alive {
		// A revival may not resume the conversation (its resume target
		// lost): the next message carries a full snapshot.
		a.forgetSnapshot()
		if !a.revive(ctx, now, opts) {
			return
		}
		if st.SessionID == "" {
			// A fresh conversation is today's shift already.
			a.markShift(now)
		}
	}
	a.mu.Lock()
	shift, pending, prompt := a.state.Shift, a.state.Handoff, a.state.Prompt
	// A busy Planner changes at a later reconcile, so the handoff request
	// runs at once rather than queued behind a turn; one whose summary
	// failed waits out its retry.
	due := !st.Running && !now.Before(a.shiftRetryAt)
	a.mu.Unlock()
	switch {
	case shift == "":
		a.markShift(now)
	case a.cfg.Back:
		// Its conversation is the gateway's working memory and nothing more:
		// replaced, with no summary, once idle and past a limit.
		if due && a.idle(st) && a.backStale(now, st.SessionID, prompt) {
			a.changeShift(ctx, now, "")
			return
		}
		a.refreshScope(st)
		a.sendOwed(now)
		a.flushWatch(now)
	case a.keepsFirstPrompt() && prompt != a.promptVersion:
		// The front on a CLI without promptFresh: a resume would run on the
		// old prompt, and the gateway no longer acts by it (the blocks it
		// runs, the receipts it sends), so the shift changes as soon as the
		// front is idle rather than when the conversation next grows too
		// large. A fresh conversation was marked above, so this is one begun
		// on the old prompt, even when its session ID is unknown (a shim
		// adopted before its first turn).
		if due {
			a.changeShift(ctx, now, fmt.Sprintf("%s-v%d", shiftDay(now), a.promptVersion))
		}
	case pending != "":
		a.sendHandoff(pending, nil, opts)
	case due && a.oversized(now, st.SessionID):
		a.changeShift(ctx, now, a.sizeShiftName(now))
	default:
		// A new prompt is taken on the conversation (D148): the process
		// restarts with it (promptFresh), a shift change only by size.
		a.refreshScope(st)
		a.sendOwed(now)
		a.flushWatch(now)
	}
}

// idle reports whether the session has nothing in flight or queued: no turn
// running, no request submitted and unfinished (a queued one would run on the
// new conversation without the one it was meant for), no turn the last run
// carried over.
func (a *Agent) idle(st SessionState) bool {
	a.mu.Lock()
	turns := a.turns
	a.mu.Unlock()
	if st.Running || turns == nil {
		return false
	}
	return turns.PlannerPending(a.key) == 0 && len(turns.PlannerTurnSources(a.key)) == 0
}

// backStale reports whether the back's conversation is due to start over: its
// prompt version is not the current one, it is a day old, its context grew
// backGrowTokens, or its cache expired (backCacheIdle). One that has said
// nothing yet (no session ID) has nothing to start over from.
func (a *Agent) backStale(now time.Time, sessionID string, prompt int) bool {
	if sessionID == "" {
		return false
	}
	a.mu.Lock()
	since := a.state.ShiftAt
	a.mu.Unlock()
	switch {
	case prompt != a.promptVersion:
		slog.Info("planner: back prompt changed; starting a new conversation", "from", prompt, "to", a.promptVersion)
		return true
	case a.pol.maxAge > 0 && !since.IsZero() && now.Sub(since) >= a.pol.maxAge:
		slog.Info("planner: back conversation a day old; starting a new one")
		return true
	}
	if r, ok := a.quietContext(now, sessionID); ok && now.Sub(r.mod) >= backCacheIdle && r.tokens-r.base > backColdGrow {
		slog.Info("planner: back conversation's cache expired; starting a new one", "tokens", r.tokens, "from", r.base)
		return true
	}
	return a.oversized(now, sessionID)
}

// oversized reports whether the conversation sessionID is due a change of
// shift by size: its last call's context past the policy's sizeTokens (counted
// from its first call's with fromStart).
func (a *Agent) oversized(now time.Time, sessionID string) bool {
	r, ok := a.quietContext(now, sessionID)
	if !ok || r.tokens-r.base <= a.pol.sizeTokens {
		return false
	}
	slog.Info("planner: context past the size limit; changing shift", "key", a.key, "tokens", r.tokens, "from", r.base)
	return true
}

// quietContext is the context size of the conversation sessionID; false when
// it cannot be read, its transcript was written within sizeIdle or its shift
// began within sizeGap.
func (a *Agent) quietContext(now time.Time, sessionID string) (ctxReading, bool) {
	if sessionID == "" || a.cfg.ClaudeDir == "" {
		return ctxReading{}, false
	}
	a.mu.Lock()
	since := a.state.ShiftAt
	a.mu.Unlock()
	if !since.IsZero() && now.Sub(since) < a.pol.sizeGap {
		return ctxReading{}, false
	}
	path := claudefs.LocateSessionJSONL(a.cfg.ClaudeDir, a.workDir(), sessionID)
	fi, err := os.Stat(path)
	if err != nil || now.Sub(fi.ModTime()) < a.pol.sizeIdle {
		return ctxReading{}, false
	}
	a.mu.Lock()
	seen := a.ctxSeen
	a.mu.Unlock()
	if seen.path != path || seen.size != fi.Size() || !seen.mod.Equal(fi.ModTime()) {
		tokens, found, err := claudefs.LastContextTokens(path)
		if err != nil {
			slog.Warn("planner: read context size", "path", path, "err", err)
			return ctxReading{}, false
		}
		seen = ctxReading{path: path, size: fi.Size(), mod: fi.ModTime(), tokens: tokens, present: found}
		if found && a.pol.fromStart {
			// A first call out of reach leaves nothing to count from: the
			// conversation is kept, and replaced when it is a day old.
			if seen.base, seen.present, err = claudefs.FirstContextTokens(path); err != nil {
				slog.Warn("planner: read the conversation's first context size", "path", path, "err", err)
				return ctxReading{}, false
			}
		}
		a.mu.Lock()
		a.ctxSeen = seen
		a.mu.Unlock()
	}
	return seen, seen.present
}

// sizeShiftName names a change by size: the shift day and the first
// "-c<n>" no stored summary has.
func (a *Agent) sizeShiftName(now time.Time) string {
	day := shiftDay(now)
	for n := 1; ; n++ {
		name := fmt.Sprintf("%s-c%d", day, n)
		if _, err := os.Stat(a.handoffPath(name)); errors.Is(err, os.ErrNotExist) || n >= 99 {
			return name
		}
	}
}

// refreshScope keeps the Planner's scope and prompt in step with what is
// configured: a new scope goes into the spawn options at once, and a live
// process started on another scope, or on an older prompt (the front's
// where the CLI knows promptFresh: any other changes its shift instead), is
// released while idle, to be resumed on its conversation with the new ones
// at the next reconcile.
func (a *Agent) refreshScope(st SessionState) {
	want := a.scope()
	a.mu.Lock()
	a.cur = want
	want.apply(&a.opts)
	stale := a.state.Scope != want.sum() || !a.keepsFirstPrompt() && a.state.Prompt != a.promptVersion
	shifting := a.shifting
	a.mu.Unlock()
	// What the process runs in the background would end with it: the front
	// has a shell, and its rules move with the workspaces' aliases. The next
	// reconcile looks again; bgtask's quiet limits bound the wait.
	if !stale || !st.Alive || st.Running || shifting || a.cfg.Sessions.Background(a.key) {
		return
	}
	if a.cfg.Sessions.Release(a.key) {
		slog.Info("planner: scope or prompt changed; restarting on the conversation with the new one", "key", a.key,
			"tools", len(want.tools), "allow", len(want.allow), "deny", len(want.deny))
		a.poke()
	}
}

// markScopeLocked records that the process just started runs on a.cur, and
// the front's on the current prompt. Where a resume keeps the conversation's
// first prompt (keepsFirstPrompt) the prompt is recorded only with a
// conversation begun (markShift): one resumed still runs on the prompt it
// began with, and is the one backStale, or the front's change of shift,
// replaces.
func (a *Agent) markScopeLocked() {
	sum, prompt := a.cur.sum(), a.promptVersion
	if a.keepsFirstPrompt() {
		prompt = a.state.Prompt
	}
	if a.state.Scope != sum || a.state.Prompt != prompt {
		a.state.Scope, a.state.Prompt = sum, prompt
		a.saveLocked()
	}
}

// revive spawns or resumes the session, pacing retries after failures.
func (a *Agent) revive(ctx context.Context, now time.Time, opts sessionview.AgentOpts) bool {
	a.mu.Lock()
	wait := now.Before(a.retryAt)
	a.mu.Unlock()
	if wait {
		return false
	}
	if err := a.cfg.Sessions.Ensure(ctx, a.key, opts); err != nil {
		a.failed(now, "planner: start failed", err)
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.markScopeLocked()
	if a.failures > 0 {
		slog.Info("planner: started after failures", "failures", a.failures)
	}
	a.failures, a.retryAt = 0, time.Time{}
	return true
}

// failed records a failed spawn and backs the next revival off.
func (a *Agent) failed(now time.Time, msg string, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.failures++
	backoff := min(reviveBackoffBase<<min(a.failures-1, 5), reviveBackoffMax)
	a.retryAt = now.Add(backoff)
	slog.Warn(msg, "err", err, "failures", a.failures, "retry_in", backoff)
}

// shiftDay is the day a shift starting at t is named by: a day starts at
// 08:30 local, so before then t is still in the previous one.
func shiftDay(t time.Time) string {
	start := time.Date(t.Year(), t.Month(), t.Day(), shiftHour, shiftMinute, 0, 0, t.Location())
	if t.Before(start) {
		t = t.AddDate(0, 0, -1)
	}
	return t.Format(time.DateOnly)
}

// markShift records that the current conversation is now's shift and runs
// on the current system prompt.
func (a *Agent) markShift(now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state.Shift = shiftDay(now)
	a.state.Prompt = a.promptVersion
	a.state.ShiftAt = now
	a.saveLocked()
}

func (a *Agent) handoffPath(day string) string {
	return filepath.Join(a.cfg.Layout.PlannerHandoffRoot(), day+".md")
}

// changeShift has the outgoing session write a handoff summary, retires it,
// and starts a fresh conversation whose first message carries the summary
// and the 任务 index. day names the summary: day and prompt version for a
// change an upgrade forces, or day and "-c<n>" for one by size. A summary
// already stored under that name is reused rather than asked for again. It
// stays pending until sent, so after a failed restart the conversation
// revival starts still gets it. A session that could not write one keeps
// its conversation and is asked again later (deferShift): the summary is
// all the new conversation knows of the old.
func (a *Agent) changeShift(ctx context.Context, now time.Time, day string) {
	// From here every message carries a full snapshot: once the handoff
	// turn ends the Planner is idle on the old session ID, while a message
	// queued then runs in the new conversation. What a turn on the old
	// session ran with is not in the new one, and a turn submitted before
	// may end only after, its conversation named by the new one's ID: the
	// forget at the end makes those record nothing.
	a.mu.Lock()
	a.shifting = true
	a.mu.Unlock()
	a.forgetSnapshot()
	defer func() {
		a.forgetSnapshot()
		a.mu.Lock()
		a.shifting = false
		a.mu.Unlock()
	}()
	var summary []byte
	// The back keeps no summary: what it held is in the files it reads.
	if a.pol.handoff {
		path := a.handoffPath(day)
		var err error
		if summary, err = os.ReadFile(path); err != nil {
			var ok bool
			if summary, ok = a.writeHandoff(ctx, now, day, path); !ok {
				return
			}
		}
	}
	a.mu.Lock()
	a.handoffFails, a.shiftRetryAt = 0, time.Time{}
	// The memory indexes and prompt are re-read for the new conversation.
	a.opts = a.buildOpts()
	opts := a.opts
	a.state.Handoff = ""
	if len(summary) > 0 {
		a.state.Handoff = day
	}
	a.saveLocked()
	a.mu.Unlock()
	if err := a.cfg.Sessions.Recreate(ctx, a.key, opts); err != nil {
		// The old session is gone: revival starts the new one, and the
		// pending summary follows it.
		a.failed(now, "planner: shift change: start new session failed", err)
		return
	}
	a.mu.Lock()
	a.markScopeLocked()
	a.mu.Unlock()
	a.markShift(now)
	slog.Info("planner: shift changed", "key", a.key, "day", day, "handoff_bytes", len(summary))
	if len(summary) > 0 {
		a.sendHandoff(day, summary, opts)
	}
}

// writeHandoff asks the outgoing session for its summary and stores it at
// path. ok is false when the change of shift is put off or the run is ending;
// a summary that is empty with ok true changes the shift with none.
func (a *Agent) writeHandoff(ctx context.Context, now time.Time, day, path string) (summary []byte, ok bool) {
	text, res := a.askHandoff(ctx)
	if ctx.Err() != nil {
		return nil, false // shutting down: the next start changes the shift
	}
	if a.deferShift(now, res) {
		return nil, false
	}
	if text != "" {
		// Checked once, before it is stored: a stored summary handed over
		// again after a failed restart is not swept twice.
		text = a.checkHandoff(day, text)
	}
	summary = []byte(text)
	if text != "" {
		if err := datadir.EnsureDir(filepath.Dir(path)); err != nil {
			slog.Warn("planner: handoff directory", "err", err)
		} else if err := osutil.WriteFileAtomic(path, summary, 0o600); err != nil {
			slog.Warn("planner: save handoff", "path", path, "err", err)
		}
	}
	return summary, true
}

// sendHandoff hands day's summary to the current conversation, reading it
// from its file when summary is nil, and clears it as pending once
// submitted.
func (a *Agent) sendHandoff(day string, summary []byte, opts sessionview.AgentOpts) {
	if summary == nil {
		var err error
		if summary, err = os.ReadFile(a.handoffPath(day)); err != nil {
			slog.Warn("planner: pending handoff unreadable; dropped", "day", day, "err", err)
		}
	}
	if len(summary) > 0 {
		a.mu.Lock()
		turns := a.turns
		a.mu.Unlock()
		if _, err := turns.SubmitPlanner(a.key, SourceShift, nil, handoffMessage(day, string(summary), a.taskIndex()), nil, opts, nil); err != nil {
			slog.Warn("planner: send handoff to new session", "err", err)
			return
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state.Handoff == day {
		a.state.Handoff = ""
		a.saveLocked()
	}
}

// handoffResult is how asking for the handoff summary went.
type handoffResult int

const (
	// handoffWritten: the reply is the summary.
	handoffWritten handoffResult = iota
	// handoffNothing: nothing was said in the conversation; it changes with
	// no summary.
	handoffNothing
	// handoffUnreachable: the model could not be called (the CLI answers
	// such a turn with the API error as the reply's text; a credential
	// expired overnight was once stored as the summary).
	handoffUnreachable
	// handoffFailed: the turn failed, timed out or said nothing.
	handoffFailed
	// handoffBroken: the conversation is past the model's context; no later
	// turn of it can answer, so it changes with no summary now.
	handoffBroken
)

// deferShift reports whether the change of shift is put off after res, and
// until when it is not tried again (shiftRetryAt): always while the model is
// unreachable, up to handoffTries times in a row for a failed turn.
func (a *Agent) deferShift(now time.Time, res handoffResult) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch res {
	case handoffUnreachable:
		a.shiftRetryAt = now.Add(handoffRetry)
		slog.Warn("planner: model unreachable for the handoff summary; keeping the conversation", "retry_in", handoffRetry)
		return true
	case handoffFailed:
		a.handoffFails++
		if a.handoffFails >= handoffTries {
			slog.Warn("planner: no handoff summary; changing shift without one", "failures", a.handoffFails)
			return false
		}
		wait := handoffRetry * time.Duration(a.handoffFails)
		a.shiftRetryAt = now.Add(wait)
		slog.Warn("planner: no handoff summary; keeping the conversation", "failures", a.handoffFails, "retry_in", wait)
		return true
	case handoffBroken:
		slog.Warn("planner: conversation past the model's context; changing shift without a summary")
	}
	return false
}

// askHandoff asks the outgoing session for its summary and waits up to
// handoffWait; text is the summary when res is handoffWritten.
func (a *Agent) askHandoff(ctx context.Context) (text string, res handoffResult) {
	if a.cfg.Sessions.State(a.key).SessionID == "" {
		return "", handoffNothing
	}
	a.mu.Lock()
	turns, opts := a.turns, a.opts
	a.mu.Unlock()
	type reply struct {
		text string
		err  error
	}
	ch := make(chan reply, 1)
	queued, err := turns.SubmitPlanner(a.key, SourceShift, nil, handoffPrompt, nil, opts, func(text string, err error) {
		ch <- reply{text, err}
	})
	if err != nil {
		slog.Warn("planner: ask for handoff", "err", err)
		return "", handoffFailed
	}
	t := time.NewTimer(handoffWait)
	defer t.Stop()
	select {
	case r := <-ch:
		text := strings.TrimSpace(r.text)
		switch {
		// Before the error: a turn an API error ended carries both, and which
		// one it was decides what becomes of the conversation.
		case apierr.IsEnvelope(text):
			if kind, _ := apierr.ClassifyError(text); kind == apierr.KindContextLength {
				return "", handoffBroken
			}
			return "", handoffUnreachable
		case r.err != nil:
			slog.Warn("planner: handoff turn failed", "err", r.err)
		case text == "":
			slog.Warn("planner: handoff turn answered with no summary")
		default:
			return textutil.TruncateRunes(text, handoffMaxRunes), handoffWritten
		}
		return "", handoffFailed
	case <-t.C:
		slog.Warn("planner: handoff timed out")
	case <-ctx.Done():
	}
	// A request that never started would otherwise run first on the new
	// conversation once the restart frees the queue.
	if queued {
		turns.DropPlannerQueue(a.key)
	}
	return "", handoffFailed
}

// Send takes a user message to the Planner: it puts the snapshot before the
// text, submits the turn and shows the receipt. ref is a session the user
// hands over with it (交给 Planner), "" for none; its block goes before the
// snapshot, and with one the text may be empty. images are the pictures
// sent with it, which also make an empty text a message; they ride the turn
// as the CLI's content blocks, so the Planner sees them without a tool.
func (a *Agent) Send(text, ref string, images []clievent.Attachment) error {
	return a.send(text, images, func() (string, Source, error) {
		if ref == "" {
			return "", SourceUser, nil
		}
		if sessionkey.IsPlannerNSKey(ref) || !a.cfg.Sessions.State(ref).Exists {
			return "", "", ErrNoRef
		}
		return sessionRef(ref, a.cfg.Sessions.Name(ref), a.cfg.Sessions.Label(ref)), SourceHandover, nil
	})
}

// FrontRef names the line of work a message to the Planner is about.
type FrontRef struct {
	ID   string
	Name string
}

// SendFront takes to the Planner what the user said in the conversation of
// line of work f when none of the line's sessions can take it (§15.24 ②):
// the user's own message, as Send's is, so the Planner may dispatch on it,
// led by the block naming the line. The Planner dispatches a session under
// the line with what the ledger knows of it, or answers itself.
func (a *Agent) SendFront(text string, f FrontRef, images []clievent.Attachment) error {
	return a.send(text, images, func() (string, Source, error) {
		return frontRef(f), SourceUser, nil
	})
}

// droppedQuoteRunes is how much of a message dropped from the queue its note
// quotes.
const droppedQuoteRunes = 100

// send is Send with what leads the message: lead gives the block ("" for
// none, with which the text may not be empty unless pictures go with it)
// and what the turn is from, or why the message is refused; it is asked
// only of a Planner that takes messages.
func (a *Agent) send(text string, images []clievent.Attachment, lead func() (block string, src Source, err error)) error {
	if !a.cfg.Enabled {
		return ErrOff
	}
	stopped := a.stopped()
	a.mu.Lock()
	turns, opts := a.turns, a.opts
	a.mu.Unlock()
	text = strings.TrimSpace(text)
	switch {
	case stopped:
		return ErrStopped
	case turns == nil:
		return ErrNotReady
	}
	head, src, err := lead()
	switch {
	case err != nil:
		return err
	case text == "" && len(images) == 0 && (head == "" || src == SourceUser):
		return ErrEmpty
	case len(text) > maxMessageBytes:
		return ErrTooLong
	}
	// What leads goes before the snapshot: the logged user bubble keeps
	// only the first EventDetailMaxRunes of the message, which the snapshot
	// alone may fill.
	if head != "" {
		head += "\n"
	}
	// The words are the user's own, without the snapshot or the block: what
	// a relay quotes (D98).
	var said *Words
	if text != "" {
		said = &Words{Text: text, At: time.Now()}
	}
	snap, ran := a.nextSnapshot()
	done := func(reply string, err error) {
		if ran != nil {
			ran(reply, err)
		}
		// The page was told it was received; the note is journaled, so it is
		// there after the restart that emptied the queue.
		if errors.Is(err, ErrDropped) {
			switch {
			case text != "":
				a.Note("你说的「" + textutil.TruncateRunes(text, droppedQuoteRunes) + "」没有被处理，请再说一次。")
			case len(images) > 0:
				a.Note("你发的图片没有被处理，请再说一次。")
			default:
				a.Note("你交给 Planner 的会话没有被处理，请再交一次。")
			}
		}
	}
	if _, err := turns.SubmitPlanner(a.key, src, said, strings.TrimSpace(head+snap+"\n\n"+text), images, opts, done); err != nil {
		return err
	}
	turns.PlannerReceipt(a.key, ReceiptText)
	return nil
}

// Tell sends the gateway's own message to the Planner: the outcome of an
// action block (a dispatch, the user's answer). It carries no snapshot and
// gets no receipt. The lines waiting to ride on a receipt (TellAlong) go in
// the same turn, ahead of text; an empty text sends nothing.
// Tells run one at a time (tellMu), so two cannot both send the lines
// waiting, and drop only what they sent: one held meanwhile stays.
func (a *Agent) Tell(text string) error { return a.tellHeld(text, false) }

// TellPatrol is Tell for a receipt about a session dispatched to fix a
// patrol finding: its turn is from SourcePatrolReceipt.
func (a *Agent) TellPatrol(text string) error { return a.tellHeld(text, true) }

// tellHeld is Tell; patrol says text is about a task of the patrol's. The
// turn is from SourcePatrolReceipt when text is, or any receipt going with
// it: one turn answers them all, so it is held to the stricter limits.
func (a *Agent) tellHeld(text string, patrol bool) error {
	a.tellMu.Lock()
	defer a.tellMu.Unlock()
	text, sent := a.withHeld(text)
	if strings.TrimSpace(text) == "" {
		return nil
	}
	src := SourceReceipt
	if patrol || slices.ContainsFunc(sent, func(h heldReceipt) bool { return h.Patrol }) {
		src = SourcePatrolReceipt
	}
	if err := a.tell(src, text); err != nil {
		return err
	}
	a.dropHeld(sent)
	return nil
}

// TellRefused is Tell for the receipt of action blocks the gateway refused
// in a turn outside content brought in: the receipt's own turn answers that
// content, so it is from SourceRefusal and is held to the same limits.
func (a *Agent) TellRefused(text string) error { return a.tell(SourceRefusal, text) }

// TellUnrun is Tell for the receipt of the action blocks a reply's turn did
// not run, from SourceUnrun so the receipt's own turn is known (UnrunTurn).
func (a *Agent) TellUnrun(text string) error { return a.tell(SourceUnrun, text) }

// TellWatchRefused is Tell for the receipt of the action blocks a watch
// turn did not run: from SourceWatch, so its turn is a watch turn itself
// and runs none of them either.
func (a *Agent) TellWatchRefused(text string) error { return a.tell(SourceWatch, text) }

// TellPatrolRefused is Tell for the receipt of the action blocks a patrol
// turn did not run: from SourcePatrolRefusal, whose turn is held to the
// same limits.
func (a *Agent) TellPatrolRefused(text string) error { return a.tell(SourcePatrolRefusal, text) }

func (a *Agent) tell(src Source, text string) error {
	return a.submit(src, nil, receiptBlock(text), nil)
}

func receiptBlock(text string) string {
	return "<naozhi-receipt>\n" + strings.TrimSpace(text) + "\n</naozhi-receipt>"
}

// submit runs block, the gateway's own message, as a Planner turn from src:
// no snapshot, no receipt shown. done (nil for none) is told the turn's end.
func (a *Agent) submit(src Source, said *Words, block string, done func(reply string, err error)) error {
	if !a.cfg.Enabled {
		return ErrOff
	}
	stopped := a.stopped()
	a.mu.Lock()
	turns, opts := a.turns, a.opts
	a.mu.Unlock()
	switch {
	case stopped:
		return ErrStopped
	case turns == nil:
		return ErrNotReady
	}
	_, err := turns.SubmitPlanner(a.key, src, said, block, nil, opts, done)
	return err
}

// nextSnapshot is the snapshot block the next message carries: the full
// one, or only a mark when what the last full one of this conversation said
// still holds. ran, the message's turn's end (nil with the mark), records a
// full one once its turn ran: a message dropped from the queue, or whose
// turn failed, may never have reached the CLI.
func (a *Agent) nextSnapshot() (text string, ran func(string, error)) {
	in := a.snapshotInput()
	full, body := renderSnapshotKey(in)
	st := a.cfg.Sessions.State(a.key)
	now := in.Now
	a.mu.Lock()
	prev, gen, shifting := a.lastSnap, a.snapGen, a.shifting
	a.mu.Unlock()
	// The mark goes only to a Planner idle in the conversation the last
	// full one went to, so the message goes in as it is decided: one queued
	// behind a turn may reach a conversation a shift change or a revival
	// started by then. A dead process's spawn may not resume; an unnamed
	// conversation cannot be told from another; a compaction may have
	// summarised the last one away.
	if !shifting && st.Alive && !st.Running && prev.body == body && prev.sid != "" && prev.sid == st.SessionID &&
		!a.cfg.Sessions.CompactedSince(a.key, prev.at) {
		return unchangedSnapshot(prev.at.In(now.Location()), now), nil
	}
	return full, func(_ string, err error) {
		if err != nil {
			return
		}
		a.takeDispatched(listedDispatched(full, in.Dispatched))
		sid := a.cfg.Sessions.State(a.key).SessionID
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.snapGen == gen {
			a.lastSnap = sentSnapshot{body: body, at: now, sid: sid}
		}
	}
}

// forgetSnapshot makes the next message carry a full snapshot, and the
// turns in flight record none.
func (a *Agent) forgetSnapshot() {
	a.mu.Lock()
	a.lastSnap = sentSnapshot{}
	a.snapGen++
	a.mu.Unlock()
}

// Snapshot renders the full snapshot the next message would carry.
func (a *Agent) Snapshot() string { return renderSnapshot(a.snapshotInput()) }

// snapshotInput is what this session's snapshot is rendered from. The
// back's wakes carry the time (its only clock) and the lines of work, whose
// IDs its front and dispatch blocks name; a promise comes with its own
// reminder, a standing task is the user's turn to change, and what the back
// dispatched it hears of in a receipt.
func (a *Agent) snapshotInput() snapshotInput {
	in := snapshotInput{Now: a.cfg.Now()}
	if a.cfg.Fronts != nil {
		in.Fronts = a.cfg.Fronts()
	}
	if a.cfg.Items != nil {
		in.Items = a.cfg.Items()
	}
	if a.cfg.Back {
		return in
	}
	a.mu.Lock()
	routines, topics := a.routines, a.topics
	a.mu.Unlock()
	if a.cfg.Promises != nil {
		in.Promises = a.cfg.Promises()
	}
	if routines != nil {
		in.Routines = routines()
	}
	if topics != nil {
		in.Topics = topics()
	}
	in.Dispatched = a.pendingDispatched()
	return in
}

// workspaceNames maps the registered workspaces' IDs to their names, nil
// without a registry.
func (a *Agent) workspaceNames() map[string]string {
	reg := a.cfg.Workspaces
	if reg == nil {
		return nil
	}
	names := map[string]string{}
	for _, w := range reg.List() {
		names[w.ID] = w.Name
	}
	return names
}

// Enabled reports whether planner.enabled turned the Planner on; a runtime
// stop leaves it enabled.
func (a *Agent) Enabled() bool { return a != nil && a.cfg.Enabled }

// Status reports the switch and the session.
func (a *Agent) Status() Status {
	st := Status{Enabled: a.cfg.Enabled, Stopped: a.stopped(), Key: a.key}
	a.mu.Lock()
	st.Shift = a.state.Shift
	turns, backs := a.turns, slices.Clone(a.followers)
	a.mu.Unlock()
	ss := a.cfg.Sessions.State(a.key)
	st.Alive, st.Running = ss.Alive, ss.Running
	for _, b := range backs {
		n := 0
		if turns != nil {
			n = turns.PlannerPending(b.key)
		}
		// A turn carried over a restart is in no count of this run's.
		if n == 0 && a.cfg.Sessions.State(b.key).Running {
			n = 1
		}
		st.Back += n
	}
	st.Workspaces = a.workspaceNames()
	return st
}

// SetStopped is the runtime switch, persisted in the state root. Stopping
// ends an idle process at once, a busy one once its turn is over, and keeps
// the conversation; resuming revives it at once.
//
// There is one switch for both sessions: the front's, which the back reads.
func (a *Agent) SetStopped(stopped bool) error {
	if !a.cfg.Enabled {
		return ErrOff
	}
	a.mu.Lock()
	a.state.Stopped = stopped
	a.failures, a.retryAt = 0, time.Time{}
	if stopped {
		a.dropWatchLocked()
	}
	a.saveLocked()
	followers := slices.Clone(a.followers)
	a.mu.Unlock()
	slog.Info("planner: switched", "key", a.key, "stopped", stopped)
	// Released here so the Status the switch answers with is its outcome.
	if stopped && a.cfg.Sessions.State(a.key).Alive {
		a.cfg.Sessions.Release(a.key)
	}
	a.poke()
	for _, f := range followers {
		f.followStop(stopped)
	}
	return nil
}

// followStop is the front's switch turning: the back drops what it held for
// a stopped Planner, and stops or starts its process with it.
func (f *Agent) followStop(stopped bool) {
	f.mu.Lock()
	f.failures, f.retryAt = 0, time.Time{}
	if stopped {
		f.dropWatchLocked()
		f.saveLocked()
	}
	f.mu.Unlock()
	if stopped && f.cfg.Sessions.State(f.key).Alive {
		f.cfg.Sessions.Release(f.key)
	}
	f.poke()
}

// Note sizes: a note's cap (a promise's text is at most 500 runes), and how
// far back and how many Notes returns.
const (
	noteBytes     = 2048
	notesLookback = 7 * 24 * time.Hour
	notesMax      = 200
)

// Note is a line the gateway wrote into the Planner conversation for the
// user: a due reminder, a dispatch's outcome, a refused action block.
type Note struct {
	Time time.Time `json:"time"`
	Text string    `json:"text"`
}

type noteData struct {
	Text string `json:"text"`
}

// Note shows text in the conversation, never sent to the CLI, and journals
// it: the conversation's history is in memory, so the Planner page merges
// the journaled notes back in (Notes) after a restart. The back's go to the
// front's conversation: a note is for the user, who reads that one.
func (a *Agent) Note(text string) {
	if l := a.cfg.Leader; l != nil {
		l.Note(text)
		return
	}
	text = osutil.SanitizeForLog(text, noteBytes)
	if text == "" {
		return
	}
	if j := a.cfg.Journal; j != nil {
		data, err := json.Marshal(noteData{Text: text})
		if err == nil {
			err = j.Append(journal.Entry{TS: a.cfg.Now(), Kind: journal.KindDialog, Unit: a.key, Data: data})
		}
		if err != nil {
			slog.Warn("planner: journal a note", "err", err)
		}
	}
	a.mu.Lock()
	turns := a.turns
	a.mu.Unlock()
	if turns != nil {
		turns.PlannerNote(a.key, text)
	}
}

// Notes returns the journaled notes of the last notesLookback, oldest first,
// at most notesMax.
func (a *Agent) Notes() ([]Note, error) {
	out := []Note{}
	if a.cfg.Journal == nil {
		return out, nil
	}
	now := a.cfg.Now()
	entries, err := a.cfg.Journal.Read(now.Add(-notesLookback), now.Add(time.Minute), journal.KindDialog)
	for _, e := range entries {
		var d noteData
		if e.Kind != journal.KindDialog || e.Unit != a.key || json.Unmarshal(e.Data, &d) != nil || d.Text == "" {
			continue
		}
		out = append(out, Note{Time: e.TS, Text: d.Text})
	}
	if len(out) > notesMax {
		out = out[len(out)-notesMax:]
	}
	return out, err
}
