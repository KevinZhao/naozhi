// ServerOptions: the resolved-config view the Server constructor consumes.
package server

import (
	"context"
	"github.com/naozhi/naozhi/internal/apiwatch"
	"log/slog"
	"time"

	"github.com/naozhi/naozhi/internal/budget"
	"github.com/naozhi/naozhi/internal/cron"
	dashsession "github.com/naozhi/naozhi/internal/dashboard/session"
	"github.com/naozhi/naozhi/internal/dispatch"
	"github.com/naozhi/naozhi/internal/imauth"
	"github.com/naozhi/naozhi/internal/meeting"
	"github.com/naozhi/naozhi/internal/monitor/beat"
	"github.com/naozhi/naozhi/internal/monitor/health"
	"github.com/naozhi/naozhi/internal/node"
	"github.com/naozhi/naozhi/internal/notify"
	"github.com/naozhi/naozhi/internal/planner/activity"
	"github.com/naozhi/naozhi/internal/planner/agent"
	"github.com/naozhi/naozhi/internal/planner/brief"
	"github.com/naozhi/naozhi/internal/planner/custody"
	"github.com/naozhi/naozhi/internal/planner/digest"
	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/note"
	"github.com/naozhi/naozhi/internal/planner/patrol"
	"github.com/naozhi/naozhi/internal/planner/reader"
	"github.com/naozhi/naozhi/internal/planner/scout"
	"github.com/naozhi/naozhi/internal/planner/task"
	"github.com/naozhi/naozhi/internal/planner/workspace"
	"github.com/naozhi/naozhi/internal/platform"
	"github.com/naozhi/naozhi/internal/project"
	"github.com/naozhi/naozhi/internal/routerrelay"
	"github.com/naozhi/naozhi/internal/runtelemetry"
	"github.com/naozhi/naozhi/internal/selfupdate"
	"github.com/naozhi/naozhi/internal/session"
	"github.com/naozhi/naozhi/internal/sysession"
	transcribepkg "github.com/naozhi/naozhi/internal/transcribe"
)

// ServerOptions holds optional configuration for a Server.
// All fields have zero-value defaults (empty string, nil, zero duration = disabled/unset).
//
// Resolution boundary: every field is the post-Resolve view of config. The
// caller (cmd/naozhi/main.go) parses config.yaml, expands env vars, validates
// and materialises derived state before constructing this; Server.New never
// re-reads config or re-validates. New fields needing a derived value must
// take the derived form here, not the raw yaml shape (#681).
type ServerOptions struct {
	// Identity groups what the server reports about itself (S8, #2987).
	Identity    IdentityOptions
	AllowedRoot string // restricts /cd to paths under this root
	// IMAccess is the IM sender policy the dispatcher enforces; nil allows
	// every sender.
	IMAccess *imauth.Policy
	// IMRateLimit caps each IM sender's message rate; zero is unlimited.
	IMRateLimit dispatch.RateLimit
	// IMBudget refuses IM turns past cost.budget and answers /api/cost/budget;
	// nil admits every turn.
	IMBudget *budget.Gate
	// IMGroupScope is what one IM group-chat session covers; zero is per thread.
	IMGroupScope dispatch.GroupScope
	// IMThreadAutoOpen answers a group @mention outside any thread in a new
	// thread under it.
	IMThreadAutoOpen bool
	// StateDir is the only state directory the constructor owns end-to-end
	// (cookie_secret 0700/0600, retired-key ledger, size warning). Other state
	// dirs (~/.claude, workspace cwd, attachments, cron runs/shims) are owned
	// elsewhere (#407). Empty is legal: cookie secret becomes in-memory and
	// the retired-key store degrades to no-op.
	StateDir string
	// Watchdog groups the per-turn kill timeouts (S8, #2987).
	Watchdog WatchdogOptions
	// Queue groups the dispatch-queue knobs (#2553).
	Queue QueueOptions
	// Update groups the self-update surface (#2553).
	Update UpdateOptions
	// Sysession groups the system-daemon wiring (#2553).
	Sysession SysessionOptions
	// ImageOrient groups the image auto-orientation feature (#2553).
	ImageOrient ImageOrientOptions
	// Config groups the loaded-config identity and the paths derived from it
	// (#2553).
	Config ConfigOptions

	DashboardToken string // optional bearer token for dashboard API
	TrustedProxy   bool   // trust X-Forwarded-For for client IP
	ProjectManager *project.Manager
	// Remote groups the remote-node connections (S8, #2987).
	Remote      RemoteOptions
	Transcriber transcribepkg.Service
	// Lifecycle groups the startup hooks (S8, #2987).
	Lifecycle LifecycleOptions

	// === Core dependencies ===
	//
	// The legacy New(addr, router, ..., opts) wrapper *overrides* matching
	// fields in opts with its positional args.
	Addr   string
	Router *session.Router
	// Relays groups the construction-cycle relays the server binds (S7/S8).
	Relays    RelayOptions
	Platforms map[string]platform.Platform
	// Routing groups the agent maps and the key resolver built over them.
	Routing   RoutingOptions
	Scheduler *cron.Scheduler
	Backend   string // "claude" | "kiro" | "" (empty → "claude")
	// Beats holds the critical-loop heartbeats /health degrades on; nil
	// keeps /health at "ok".
	Beats *beat.Registry
	// Outputs is the outputs index /api/sessions/outputs lists; nil lists
	// none.
	Outputs *activity.Recorder
	// Notes are the session side notes /api/sessions/notes lists; the
	// server binds the Hub to them for the new ones. nil lists none.
	Notes *note.Notes
	// Digests are the session digests /api/sessions/digest reads; nil has
	// none.
	Digests *digest.Writer
	// Planner is the global Planner behind /api/planner; nil answers those
	// routes as planner.enabled off.
	Planner *agent.Agent
	// Scout is the Planner's patrol behind POST /api/scout/run; nil answers
	// it as off.
	Scout *scout.Scout
	// Lookups are the Planner's web lookups behind GET /api/planner/lookup
	// (the query card); nil answers it as not found.
	Lookups *reader.Reader
	// PutAway reads the record of a dispatched session put away, for
	// /api/sessions/events (wireup.PutAwayRecord); nil serves none.
	PutAway dashsession.PutAwaySource
	// Fronts is the ledger of the user's lines of work behind
	// /api/planner/fronts (docs/rfc/planner.md §15.19); nil lists none.
	Fronts *front.Store
	// Patrol is the project patrol behind POST /api/planner/patrol/run
	// (§15.23 ②); nil answers it as off.
	Patrol *patrol.Patrol
	// Briefs are the morning briefs /api/planner/briefs lists; nil lists
	// none.
	Briefs *brief.Briefer
	// Health is the session health table /api/system/health serves and
	// /api/sessions/detail reads, called per request; nil serves an empty
	// one (and leaves the detail's health unit out). Workspaces names their
	// workspaces, UnitName their units (a cron job's title).
	Health func() health.Snapshot
	// APIWatch is what /api/system/apiwatch reports; nil reports empty.
	APIWatch   *apiwatch.Store
	Workspaces *workspace.Registry
	UnitName   func(unit string) string
	// Notify is the "等你" inbox /api/inbox serves; the server binds the
	// Hub to it as its dashboard push exit. nil serves an empty inbox.
	Notify *notify.Notifier
	// Meetings is the meeting recorder /api/meetings serves
	// (docs/rfc/meeting-notes.md); nil serves none.
	Meetings *meeting.Manager
	// Tasks are the Planner page's 任务 /api/tasks serves; nil lists none.
	Tasks *task.Board
	// Reopen puts a session put away back under its key
	// (planner/reap.Reaper.Reopen), for a message the user sends a line of
	// work whose latest session was put away (POST
	// /api/planner/fronts/send); nil leaves those unreachable.
	Reopen func(ctx context.Context, key string) error
	// Custody is what /api/custody serves (planner/custody); nil lists none.
	Custody *custody.Engine
	// Purpose is a session's purpose from its sidecar file (task: a session
	// the Planner dispatched) and the dispatch's title, stamped on
	// /api/sessions; nil stamps none.
	Purpose func(key string) (purpose, title string)
	// TaskOpts rebuilds a task: session's spawn options (the Planner's
	// dispatch spec) when it respawns from the dashboard; nil, or false, falls
	// back to the general agent's.
	TaskOpts func(key string) (session.AgentOpts, bool)

	// Logger is the component logger the Server derives its structured logging
	// from. nil falls back to slog.Default() (#620).
	Logger *slog.Logger
}

// RoutingOptions are the agent maps and the KeyResolver the dispatcher, the
// Hub and the handlers share.
type RoutingOptions struct {
	Agents        map[string]session.AgentOpts
	AgentCommands map[string]string
	// Resolver is the process's shared resolver (wireup.KeyResolver), carrying
	// the cron access-profile lookup the remote gate needs. nil falls back to
	// a plain resolver over Agents and ProjectManager, with no cron lookup.
	Resolver *session.KeyResolver
}

// IdentityOptions is what the server reports about itself.
type IdentityOptions struct {
	WorkspaceID   string
	WorkspaceName string
	// Version is the build version string (the `-X main.version=...` ldflag).
	// Surfaced only on the authenticated part of /health and as `version_tag`
	// in /api/sessions stats; empty means unknown and /health omits the field.
	Version string
}

// WatchdogOptions are the per-turn kill timeouts the dispatcher enforces.
type WatchdogOptions struct {
	NoOutput time.Duration
	Total    time.Duration
}

// LifecycleOptions are the startup hooks.
type LifecycleOptions struct {
	// OnReady is called after the listener is bound and serving.
	OnReady func()
	// StartupCtx, when set, is threaded into blocking init probes (e.g. the
	// --version subprocess) so SIGTERM during startup aborts them promptly.
	// Nil is equivalent to context.Background().
	StartupCtx context.Context
}

// RemoteOptions are the remote-node connections.
type RemoteOptions struct {
	Nodes         map[string]node.Conn
	ReverseServer *node.ReverseServer
}

// RelayOptions are the relays the router, cron and sysession were built with;
// the server binds its consumers to them once they exist. nil leaves a relay
// unbound.
type RelayOptions struct {
	// Router is the relay Router was built with as its observer; the server
	// binds the dashboard's session-list and key-retirement consumers to it.
	Router *routerrelay.Relay
	// RunTelemetry is the relay the server binds the Hub's run-event
	// broadcaster to: the one cron and sysession were built with, or the inner
	// side of wireup.RunTelemetryRelays when outbound webhooks sit in front.
	RunTelemetry *runtelemetry.Relay
}

// QueueOptions are the turn-queue knobs. Grouped out of the flat
// ServerOptions in #2553: they are set together from one config block and read
// only into turn.QueueOptions, which turn.New builds the queue from.
type QueueOptions struct {
	MaxDepth     int
	CollectDelay time.Duration
	Mode         string // "collect" (default) or "interrupt"; see turn.ParseMode
}

// UpdateOptions is the self-update surface behind /api/system/update.
type UpdateOptions struct {
	// Status is the shared self-update state the background selfupdate.Checker
	// writes into, surfaced by GET /api/system/update. Nil makes that endpoint
	// report only the running version.
	Status *selfupdate.Status
	// Checker owns Status; held so GET /api/system/update can trigger an
	// on-demand check during the cold-start window. Nil disables that
	// fallback; Status is still served.
	Checker *selfupdate.Checker
	// DashboardInstall gates POST /api/system/update/apply. nil defaults to
	// TRUE; an explicit false makes the endpoint 403 while the read-only GET
	// keeps working.
	DashboardInstall *bool
}

// SysessionOptions is the system-daemon wiring (docs/rfc/system-session.md).
type SysessionOptions struct {
	// Manager nil disables /api/system/* endpoints; the caller must
	// Manager.Start it before the server serves.
	Manager *sysession.Manager
	// WorkDir is the cwd sysession's Runner uses for transient `claude -p`
	// subprocesses. Session JSONLs under it are hidden from the catch-all
	// history panel (else AutoTitler prompts leak into "recent sessions").
	// Empty disables the filter.
	WorkDir string
}

// ImageOrientOptions is the image auto-orientation feature (docs: image_orient
// config).
type ImageOrientOptions struct {
	// Enabled gates the feature. Effective only when Runner is also non-nil;
	// otherwise POST /api/sessions/orient is a no-op returning rotated:false.
	Enabled bool
	// Model overrides --model on the side vision call. Empty uses the CLI
	// default; validated by config.validateModelString upstream.
	Model string
	// Runner is the image-capable one-off runner. nil disables the feature
	// regardless of Enabled.
	Runner VisionOrienter
}

// ConfigOptions is the loaded config's identity plus the paths derived from it.
type ConfigOptions struct {
	// SHA256 / LoadedAt are the loaded config's fingerprint
	// (config.Fingerprint, #2538), surfaced auth-only on /health so doctor and
	// the deploy playbook can detect "disk config changed after load — restart
	// required". Empty/zero when the caller built the config programmatically.
	SHA256   string
	LoadedAt time.Time
	// Live, when set, supersedes SHA256/LoadedAt on /health so a hot reload
	// is reflected without a restart (docs/rfc/config-hot-reload.md).
	Live *ConfigFingerprint
	// Reload re-reads the file and applies its hot sections; nil leaves
	// POST /api/system/config/reload answering 501.
	Reload ConfigReloadFunc
	// Path is the resolved path to config.yaml. Non-empty enables the
	// POST /api/access-profiles create endpoint (appends via yaml.Node
	// surgery); empty makes it return 400.
	Path string
	// AccessProfileSecretsDir is the trusted directory where the create
	// endpoint writes *_FILE token files (0600) as <dir>/<profileID>.token.
	// The id is charset-validated so the path cannot escape this dir. Empty
	// disables secret-file creation.
	AccessProfileSecretsDir string
	// ModelSettingsPath is naozhi's own Claude settings file, the model
	// editor's target (/api/settings/models); "" disables the editor.
	ModelSettingsPath string
}
