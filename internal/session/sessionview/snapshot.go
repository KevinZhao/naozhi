package sessionview

import (
	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/cli/workflow"
	"github.com/naozhi/naozhi/internal/eventlog/ring"
	"github.com/naozhi/naozhi/internal/spawndiag"
)

// SessionSnapshot is a point-in-time view of a session for the dashboard API.
type SessionSnapshot struct {
	Key        string `json:"key"`
	Platform   string `json:"platform"`
	Agent      string `json:"agent"`
	SessionID  string `json:"session_id"`
	State      string `json:"state"`
	Protocol   string `json:"protocol"`
	Backend    string `json:"backend,omitempty"`     // "claude", "kiro", ...
	CLIName    string `json:"cli_name,omitempty"`    // "claude-code", "kiro"
	CLIVersion string `json:"cli_version,omitempty"` // e.g. "2.1.92"
	// AccessProfile is the access-profile ID this session spawned under
	// ("" = global default). Label/colour live in the /api/access-profiles
	// registry, NOT here — the snapshot never carries env values or secrets
	// (RFC project-access-profile §8.3).
	AccessProfile string `json:"access_profile,omitempty"`
	// Model is the CLI model identifier (live process value, else the
	// persisted spawn-time value). Empty when the operator did not configure
	// one; the dashboard renders "(模型未配置)". For ACP backends the runtime
	// model from session/new is not read back, so this
	// reflects the configured value.
	Model string `json:"model,omitempty"`
	// TuningModel / TuningEffort are the per-session overrides recorded by
	// SetSessionTuning ("" = the config chain applies). Model already
	// reflects TuningModel once it is in force; these say that it is an
	// override, which the IM /model and /effort commands report.
	TuningModel  string `json:"tuning_model,omitempty"`
	TuningEffort string `json:"tuning_effort,omitempty"`
	LastActive   int64  `json:"last_active"` // unix ms
	// TurnAt is when a turn last started or ended (unix ms), without the
	// events between that move LastActive: a health verdict is older than
	// the session's activity only past a turn, not past a background task's
	// event. 0 when never set.
	TurnAt int64 `json:"turn_at,omitempty"`
	// CreatedAt anchors sidebar order (ascending, so new rows land at the
	// bottom and rows never shift on activity). unix ms; 0 only if loadStore
	// couldn't infer one (treated as "very old").
	CreatedAt    int64   `json:"created_at,omitempty"`
	TotalCost    float64 `json:"total_cost"`
	Workspace    string  `json:"workspace,omitempty"`
	DeathReason  string  `json:"death_reason,omitempty"`
	DeathDetail  string  `json:"death_detail,omitempty"` // stderr line naming a non-zero exit's cause
	ChatType     string  `json:"chat_type,omitempty"`
	ChatID       string  `json:"chat_id,omitempty"`
	Node         string  `json:"node,omitempty"`
	LastPrompt   string  `json:"last_prompt,omitempty"`   // most recent user message
	LastActivity string  `json:"last_activity,omitempty"` // most recent tool/thinking status
	// LastResponse is the truncated summary of the most recent assistant text
	// reply for the sidebar preview: live proc.LastResponseSummary, falling
	// back to the s.lastResponse cache for suspended/dead sessions.
	LastResponse string `json:"last_response,omitempty"`
	// LastTurnFailed is whether the last turn's result was an error the CLI
	// reported (not an abort), LastTurnError that result's text: health and
	// custody classify the failure by it, not by LastResponse, which a failed
	// turn writing no assistant text leaves at an older reply.
	LastTurnFailed bool   `json:"-"`
	LastTurnError  string `json:"-"`
	// LastTurnAborted is whether the last turn was stopped instead: no
	// failure, nor a turn that ended normally.
	LastTurnAborted bool   `json:"-"`
	UserLabel       string `json:"user_label,omitempty"` // operator-set override for sidebar/header title
	// LabelOrigin records who set UserLabel: "" / "user" (human) or "auto"
	// (sysession daemon); drives the bot icon and "restore auto naming"
	// action (docs/rfc/system-session.md §7.3 / §9.3).
	LabelOrigin     string `json:"label_origin,omitempty"`
	Project         string `json:"project,omitempty"`          // project name (filled by server)
	ProjectFallback bool   `json:"project_fallback,omitempty"` // true when Project is a workspace-basename fallback, not a registered project
	IsPlanner       bool   `json:"is_planner,omitempty"`       // true for project planner sessions
	// Purpose is the session's purpose from its Planner sidecar ("task": the
	// Planner dispatched it); filled by server, "" without one.
	Purpose string `json:"purpose,omitempty"`
	// PurposeTitle is what the sidecar says the session was dispatched for
	// (the dispatch's title), the sidebar's second line for it.
	PurposeTitle string `json:"purpose_title,omitempty"`
	// Health is the health machine's verdict on the session (filled by
	// server); nil before its first reconcile.
	Health    *SessionHealth      `json:"health,omitempty"`
	Subagents []ring.SubagentInfo `json:"subagents,omitempty"` // active sub-agent types in current turn
	// MessageCount is the cumulative "user" turn count: from the live Process
	// event log since spawn, else the persistedHistory count. Not persisted;
	// InjectHistory → EventLog.AppendBatch rebuilds it on reconnect.
	MessageCount int64 `json:"message_count,omitempty"`

	// Normalized cross-backend status fields (docs/rfc/multi-backend.md §8.8)
	// so dashboard / IM / cron never parse backend-private events.
	//
	// CostUnit is "USD" for claude-class backends and the backend-reported
	// unit for ACP-class (kiro: "credits"). Empty when no known backend.
	CostUnit string `json:"cost_unit,omitempty"`
	// ContextUsagePercent is 0-100 context utilisation (kiro only; claude 0).
	ContextUsagePercent float64 `json:"context_usage_percent,omitempty"`
	// TurnDurationMs is the last completed turn's duration (kiro only; claude 0).
	TurnDurationMs int64 `json:"turn_duration_ms,omitempty"`
	// MeteringUsage carries backend-reported per-turn billing rows (kiro).
	// READ-ONLY, shared across snapshots: while MeteringGen is unchanged
	// every Snapshot returns the same backing array (#2345). Consumers,
	// SnapshotEnricher hooks included, must copy before mutating.
	MeteringUsage []clievent.MeteringEntry `json:"metering_usage,omitempty"`
	// Effort is the backend's thinking-effort tier for the latest turn
	// (low/medium/high/xhigh/max on kiro). Empty for backends that report
	// none, evicted sessions, and before the first metadata frame; the
	// dashboard hides the tag. Not persisted, so it resets across restarts
	// (docs/rfc/kiro-effort-visibility.md).
	Effort string `json:"effort,omitempty"`
	// CodeChanges is the PRs the session published or touched, newest last
	// (system/code_change_published, persisted). The CLI scrapes them from
	// command output: display-only links. READ-ONLY, shared with the session.
	CodeChanges []clievent.CodeChange `json:"code_changes,omitempty"`
	// Workflows summarizes the session's Workflow tool runs: every unsettled
	// one and the latest terminal ones. READ-ONLY, shared with the session's
	// workflow board.
	Workflows []workflow.Summary `json:"workflows,omitempty"`
	// StartupFailure is what the next send to a dead session will do about
	// its CLI's failures at startup; nil when it just resumes.
	StartupFailure *StartupFailureView `json:"startup_failure,omitempty"`
	// SpawnDiags is what the spawn gates dropped/ignored for the live process
	// (#2532). Always serialised — an empty array, not undefined, so the
	// dashboard can index it unconditionally. Runtime observation like
	// Effort: empty for evicted sessions and across restarts.
	SpawnDiags []spawndiag.Diag `json:"spawn_diags"`
	// OverlayDrift lists the argv-bearing fields whose live value differs
	// from what a fresh spawn under the current config would use (#2543);
	// remedy is restarting the session. Same always-an-array contract as
	// SpawnDiags.
	OverlayDrift []OverlayFieldDrift `json:"overlay_drift"`
}

// SessionHealth is a session's health unit (monitor/health) as the session
// list shows it. A failure keeps its death reason here across a restart,
// which the session's own DeathReason does not survive.
type SessionHealth struct {
	State string `json:"state"`
	// Since is when the unit entered State (unix ms) and Seen the
	// session's turn time (SessionSnapshot.TurnAt) the verdict took in: a
	// verdict that saw neither the session's last turn is one a later
	// send has moved past. A failure custody retried in vain keeps its
	// Since.
	Since       int64  `json:"since"`
	Seen        int64  `json:"seen,omitempty"`
	DeathReason string `json:"death_reason,omitempty"`
	ErrClass    string `json:"error_class,omitempty"`
	// Background names a background task that has run past
	// health.LongTask and BackgroundSince is when it started (unix ms), for
	// "后台任务 · 已跑 N 分钟"; both empty before that.
	Background      string `json:"background,omitempty"`
	BackgroundSince int64  `json:"background_since,omitempty"`
	// BackgroundN is how many background tasks the session has open
	// (bgtask, D109), BackgroundTasks the first of their summaries (the
	// session's own text) and BackgroundProgress their latest progress
	// (unix ms), for the row's "后台中 · N 个任务"; set from the first task.
	BackgroundN        int      `json:"background_n,omitempty"`
	BackgroundTasks    []string `json:"background_tasks,omitempty"`
	BackgroundProgress int64    `json:"background_progress,omitempty"`
}

// StartupFailureView is a dead session's run of CLI startup failures, for the
// dashboard's exit chip.
type StartupFailureView struct {
	// Class is the latest failure's clierr.ExitClass wire name, Streak the
	// failures in a row; both empty when only NewSession is set.
	Class  string `json:"class,omitempty"`
	Streak int32  `json:"streak,omitempty"`
	// RetryAt is when the startup breaker lets the next spawn run (unix ms);
	// 0 when it does not pause the key.
	RetryAt int64 `json:"retry_at,omitempty"`
	// NewSession: the next send starts a new conversation, not the resume.
	NewSession bool `json:"new_session,omitempty"`
}

// OverlayFieldDrift is one argv-bearing field whose live value (the argv the
// surviving shim was spawned with) differs from what a fresh spawn under the
// CURRENT config would use (#2543). Surfaced per session on /api/sessions as
// overlay_drift; the remedy is restarting the session — a live session is
// never auto-restarted over drift.
type OverlayFieldDrift struct {
	// Field is "model" | "effort" | "append_system_prompt", or "args" when
	// the argv differs without any of the named tokens differing (codex-class
	// backends render model/effort without dedicated flags).
	Field string `json:"field"`
	// Stored is the value in the shim's recorded argv ("" = absent).
	Stored string `json:"stored"`
	// Current is the value a fresh spawn would use now ("" = absent).
	Current string `json:"current"`
}
