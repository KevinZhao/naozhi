package server

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	dashsession "github.com/naozhi/naozhi/internal/dashboard/session"
	"github.com/naozhi/naozhi/internal/discovery"

	"github.com/naozhi/naozhi/internal/claudefs"
	"github.com/naozhi/naozhi/internal/dashboard/auth"
	"github.com/naozhi/naozhi/internal/dashboard/ext/accessprofile"
	"github.com/naozhi/naozhi/internal/dashboard/ext/agentevents"
	"github.com/naozhi/naozhi/internal/dashboard/ext/cli"
	"github.com/naozhi/naozhi/internal/dashboard/ext/meetings"
	"github.com/naozhi/naozhi/internal/dashboard/ext/memory"
	dashplanner "github.com/naozhi/naozhi/internal/dashboard/ext/planner"
	"github.com/naozhi/naozhi/internal/dashboard/ext/uisettings"
	"github.com/naozhi/naozhi/internal/dashboard/ext/workflows"
	"github.com/naozhi/naozhi/internal/datadir"
	"github.com/naozhi/naozhi/internal/node"
	"github.com/naozhi/naozhi/internal/platform"
	"github.com/naozhi/naozhi/internal/project"
	"github.com/naozhi/naozhi/internal/session"
	"github.com/naozhi/naozhi/internal/turn"
	"github.com/naozhi/naozhi/internal/uiprefs"
)

// NewWithOptions constructs a Server from a ServerOptions value (the only
// public constructor). Required: opts.Router non-nil; opts.Addr set for the
// listener to bind. Other fields tolerate zero values.
func NewWithOptions(opts ServerOptions) *Server {
	return buildServer(opts)
}

// buildServer is the construction path behind NewWithOptions. Do not add a
// positional `func New(addr string, ...)` constructor (#614; pinned by
// TestServerNew_NotReintroduced).
func buildServer(opts ServerOptions) *Server {
	s, _ := buildServerWithHandlers(opts)
	return s
}

// buildServerWithHandlers is buildServer plus the handlerSet it built. #2553
// made the set a construction local — production discards it after route
// registration — but in-package tests that drive a handler method directly
// (sendH.handleAttachment, scratchH.HandleOpen, …) need the instance the Server
// was actually wired with, and rebuilding those dependencies per test would
// test a different object. This is the seam for that, and the only reason it
// returns two values.
func buildServerWithHandlers(opts ServerOptions) (*Server, *handlerSet) {
	// The one statement of "Router is required" (#3638): nothing below
	// nil-checks the router, so fail here, before any side effect, rather than
	// at the first dereference deep in a build step.
	if opts.Router == nil {
		panic("server: ServerOptions.Router is required")
	}
	// Build the dashboard assets now, so the gateway pays the gzip work at
	// startup rather than on the first request (static_assets.go).
	loadStaticAssets()
	addr := opts.Addr
	router := opts.Router
	platforms := opts.Platforms
	agents := opts.Routing.Agents
	agentCommands := opts.Routing.AgentCommands
	// A nil *cron.Scheduler must become a nil interface, not a non-nil
	// interface wrapping nil, or every `scheduler != nil` guard would fire.
	var scheduler cronScheduler
	if opts.Scheduler != nil {
		scheduler = opts.Scheduler
	}
	defaultBackend := opts.Backend
	// Fallback footer tag for sessions whose Backend() is empty; per-session
	// serverCaps.ReplyFooter reads session.Backend() at reply time.
	defaultTag := replyTagForBackend(defaultBackend)
	tag := defaultTag
	// "" when UserHomeDir fails; downstream sites nil-check claudeDir.
	claudeDir := resolveClaudeDir()

	// Single owner of the live node table; nil opts.Remote.Nodes ⇒ empty table.
	nodes := newNodeRegistry(opts.Remote.Nodes)

	warnUnsetAllowedRoot(opts)

	cookieSecret := loadOrCreateCookieSecret(opts.StateDir)
	// cookieGen is mixed into the auth-cookie HMAC so every restart yields a
	// fresh MAC even on a shared stateDir. CSPRNG-seeded: a time-based seed is
	// reconstructible from /health uptime, letting an attacker holding
	// token+secret forge a cookie valid across restarts (#595, #437).
	cookieGen := auth.RandomCookieGen()

	// One KeyResolver shared by dispatcher, hub and ProjectHandlers. The
	// fallback has no cron access-profile lookup; NewDataSource returns
	// untyped nil when projectMgr is nil.
	resolver := opts.Routing.Resolver
	if resolver == nil {
		resolver = session.NewKeyResolver(agents, project.NewDataSource(opts.ProjectManager))
	}

	// Dependencies only the build steps below read: they reach the dispatcher,
	// the Hub and the handlers through hs.wiring and are not kept on Server.
	w := &wiring{
		router: router,
		dedup:  platform.NewDedup(defaultDedupCapacity),
		queue: turn.QueueOptions{
			MaxDepth:     opts.Queue.MaxDepth,
			CollectDelay: opts.Queue.CollectDelay,
			Mode:         turn.ParseMode(opts.Queue.Mode),
		},
		startedAt:     time.Now(),
		agents:        agents,
		agentCommands: agentCommands,
		allowedRoot:   opts.AllowedRoot,
		taskOpts:      opts.TaskOpts,
		projectsRoot:  claudefs.ResolvedProjectsRoot(claudeDir),
		imAccess:      opts.IMAccess,
		imRateLimit:   opts.IMRateLimit,
		imBudget:      opts.IMBudget,
		imGroupScope:  opts.IMGroupScope,
		imAutoThread:  opts.IMThreadAutoOpen,
		resolver:      resolver,
		sysessionMgr:  opts.Sysession.Manager,
		orient:        buildOrientConfig(opts),
		scheduler:     scheduler,
		routerEvents:  opts.Relays.Router,
		runTelemetry:  opts.Relays.RunTelemetry,
		notify:        opts.Notify,
		meetings:      opts.Meetings,
		notes:         opts.Notes,
		stateDir:      opts.StateDir,
	}
	// A nil *custody.Engine, *notify.Notifier or *task.Board must not
	// become a non-nil interface.
	var sinks viewingSinks
	if opts.Custody != nil {
		sinks = append(sinks, opts.Custody)
	}
	if opts.Notify != nil {
		sinks = append(sinks, opts.Notify)
	}
	if opts.Tasks != nil {
		sinks = append(sinks, opts.Tasks)
	}
	if len(sinks) > 0 {
		w.viewing = sinks
	}

	s := &Server{
		addr:             addr,
		mux:              http.NewServeMux(),
		shutdownComplete: make(chan struct{}),
		platforms:        platforms,
		router:           router,
		logger:           opts.Logger,
		claudeDir:        claudeDir,
		noOutputTimeout:  opts.Watchdog.NoOutput,
		totalTimeout:     opts.Watchdog.Total,
		dashboardToken:   opts.DashboardToken,
		onReady:          opts.Lifecycle.OnReady,
		projectMgr:       opts.ProjectManager,
		nodes:            nodes,

		// auth stays on Server: ccassets wraps through it at runtime.
		// Handler-group literals live in build_handlers.go (limiter rationale there).
		auth: buildAuthHandlers(opts, cookieSecret, cookieGen),
	}

	// hs carries the mount-only handlers from here to route registration and
	// then goes out of scope (#2553, handler_set.go). Only the four lifecycle
	// participants get copied onto Server.
	hs := &handlerSet{
		wiring:  w,
		systemH: buildSystemHandlers(opts, router),
		// Empty StateDir yields an in-memory prefs store (no persistence).
		uiSettingsH: uisettings.New(uiprefs.New(opts.StateDir)),
		// Empty ConfigPath keeps the create endpoint disabled (400).
		accessProfilesH: accessprofile.New(router.Backends(), opts.Config.Path, opts.Config.AccessProfileSecretsDir, opts.Config.ModelSettingsPath),
		cronH:           buildCronHandlers(opts, claudeDir),
		transcribeH:     buildTranscribeHandler(opts),
		inboxH:          buildInboxHandler(opts),
		meetingsH:       meetings.New(opts.Meetings, nil),
		tasksH:          buildTasksHandler(opts),
		custodyH:        buildCustodyHandler(opts),
	}

	// The process-lifetime context is created HERE, not in Start (#2552).
	// Everything downstream (Hub, upload-store cleaner, background loops) hangs
	// off it, so construction no longer has to wait for a Start-time context;
	// Start links its own ctx into appCancel rather than minting a second one.
	s.appCtx, s.appCancel = context.WithCancel(context.Background())

	// Scratch pool ahead of the Hub: the send engine needs it and it
	// only depends on the router. The "scratch:" prefix keeps entries off the
	// sidebar and out of sessions.json; the sweeper goroutine starts in
	// registerDashboard so an early failure does not leak the ticker.
	s.scratchPool = session.NewScratchPool(router, session.DefaultScratchMax, session.DefaultScratchTTL)

	// The 懂你 section reads the Claude directory the Planner agent writes
	// its memories under, so it lists what the Planner reads and remembers.
	hs.memoryH = memory.New(memoryDeps(opts.Planner, opts.Workspaces))

	// Hub + the handlers that depend on it (build_dashboard.go). After this
	// line s.hub is non-nil for the Server's whole life, which is what lets the
	// call sites below drop their `if s.hub != nil` guards.
	s.buildDashboard(hs)

	// After buildDashboard: a message to the Planner takes its uploads from
	// the store the session send uses.
	hs.plannerH = dashplanner.New(opts.Planner, opts.Briefs, opts.Scout, plannerFiles{
		store:        s.uploadStore,
		auth:         s.auth,
		trustedProxy: s.auth.TrustedProxy,
		workspace: func() string {
			if opts.Planner == nil {
				return ""
			}
			return opts.Planner.Opts().Workspace
		},
		imageDir: plannerImageDir(opts.StateDir),
	})
	hs.plannerH.SetLookups(opts.Lookups)
	hs.plannerH.SetFronts(opts.Fronts)
	hs.plannerH.SetPatrol(opts.Patrol)
	// The conversation of a line of work: its sessions read from the
	// router or the records kept, and the user's words sent to one.
	hs.plannerH.SetTasks(opts.Tasks)
	hs.plannerH.SetNotes(opts.Notes)
	hs.plannerH.SetSessions(frontSessions{s: s, putAway: opts.PutAway})
	hs.plannerH.SetReopen(opts.Reopen)
	if router != nil {
		hs.plannerH.SetArchive(func(key string) bool {
			_, ok := router.Archive(key)
			return ok
		})
	}

	// Retired-store load is best-effort (parse error ⇒ empty store); it is
	// persisted only when StateDir is configured.
	retiredStore, retiredErr := buildRetiredStoreWithErr(opts.StateDir)
	if retiredErr != nil {
		slog.Warn("retired store load failed (degrades to last_active sort)", "err", retiredErr)
	}

	s.nodeCache = node.NewCacheManager(
		func() map[string]node.Conn {
			return s.nodes.NodesSnapshot()
		},
		w.bcast.BroadcastSessionsUpdate,
	)

	s.discoveryCache = newDiscoveryCache(claudeDir, router.ManagedExcludeSets, opts.ProjectManager)

	hs.discoveryH = buildDiscoveryHandlers(opts, claudeDir, s.discoveryCache, s.nodes, s.nodeCache, w.bcast.BroadcastSessionsUpdate, s.appCtx)
	hs.projectH = buildProjectHandlers(opts, s.nodes, s.nodeCache)
	agentIDs := agentIDList(agents)
	hs.costH = buildCostHandlers(opts, router)
	hs.sessionH = buildSessionHandlers(opts, s, w, retiredStore, agentIDs, tag)
	hs.agentEventsH = agentevents.New(agentevents.Deps{
		Router:       router,
		NodeAccess:   s.nodes,
		ProjectsRoot: w.projectsRoot,
	})
	hs.workflowsH = workflows.New(workflows.Deps{
		Router: router,
	})

	// StartupCtx lets SIGTERM during startup abort the --version probe.
	startupCtx := opts.Lifecycle.StartupCtx
	if startupCtx == nil {
		startupCtx = context.Background()
	}
	// /api/cli/backends?node=<id> proxies the manifest to a remote node.
	hs.cliH = cli.NewCLIBackendsHandlerCtx(startupCtx, router, s.nodes)

	// Dispatcher is built HERE, not in Start (#2633); see build_dispatch.go.
	// Building it before healthH lets the metrics closure be a constructor
	// argument rather than a field back-filled from Start.
	s.dispatcher = s.buildDispatcher(w)

	hs.healthH = buildHealthHandler(opts, s, w, router)

	s.attachReverseNodeServer(opts.Remote.ReverseServer)

	// Server keeps the handlers that outlive registration (see
	// handler_set.go for why each one does).
	s.sessionH = hs.sessionH
	s.discoveryH = hs.discoveryH
	s.projectFiles = hs.projectH
	s.purpose = opts.Purpose
	if opts.Planner.Enabled() {
		s.nodeAPI = http.NewServeMux()
	}

	// Routes are registered HERE, not in Start (#2553): hs can only be a local
	// if nothing after construction needs it. Start keeps the goroutine starts
	// (startDashboardLoops) and the routes that need the dispatcher.
	s.registerDashboard(hs)

	return s, hs
}

// warnUnsetAllowedRoot reports an unset allowed_root, the one
// directory-traversal guard for dashboard /cd, cron WorkDir and takeover CWD.
// Empty is the legitimate single-user default, so boot is not failed (`naozhi
// doctor` hard-fails instead); token-protected + network-reachable escalates to
// Error so alerting pipelines that ignore Warn still see it (#658).
func warnUnsetAllowedRoot(opts ServerOptions) {
	if opts.AllowedRoot == "" {
		slog.Warn("server.allowed_root is unset; dashboard /cd, cron WorkDir, and takeover CWD accept any absolute path — set allowed_root in config.yaml to restrict")
		if opts.DashboardToken != "" && isPlaintextPublicAddr(opts.Addr) {
			slog.Error("allowed_root unset on a token-protected, network-reachable dashboard — any authenticated user can set cron WorkDir to /etc or other system paths and let the CLI write there. Set server.allowed_root before exposing this listener; `naozhi doctor` will hard-fail this configuration.",
				"addr", opts.Addr,
			)
		}
	}
}

// buildSessionHandlers builds the /api/sessions handlers and registers the
// router hooks that keep them current. The hooks go on once, after the
// handlers exist, so the fan-out is never half-wired while WarmHistoryCache
// runs.
func buildSessionHandlers(opts ServerOptions, s *Server, w *wiring, retiredStore *discovery.RetiredStore, agentIDs []string, tag string) *dashsession.Handlers {
	// Typed-nil unwrap before the interface boxing (#2561). dashsession's Deps
	// fields became consumer-side interfaces, and dashsession nil-guards three
	// of them (projectMgr ×3, retiredStore ×5, router ×1). Assigning a nil
	// *project.Manager straight into an interface field makes `!= nil` read TRUE
	// and the next call dereferences nil — which is exactly what happened when
	// this conversion was first attempted, and it is the same class as the
	// MessageEnqueuer hazard in #377. The concrete type is only visible here, so
	// the unwrap has to live at the wiring site.
	var projectSrc dashsession.ProjectSource
	if opts.ProjectManager != nil {
		projectSrc = opts.ProjectManager
	}
	var retiredReader dashsession.RetiredReader
	if retiredStore != nil {
		retiredReader = retiredStore
	}
	var outputs dashsession.OutputSource
	if opts.Outputs != nil {
		outputs = opts.Outputs
	}
	var notes dashsession.NoteSource
	if opts.Notes != nil {
		notes = opts.Notes
	}
	var digests dashsession.DigestSource
	if opts.Digests != nil {
		digests = opts.Digests
	}
	var workspaces dashsession.WorkspaceLookup
	if opts.Workspaces != nil {
		workspaces = opts.Workspaces
	}
	sessionH := dashsession.New(dashsession.Deps{
		// /api/sessions snapshot enrichment goes through the hub's tailer registry.
		SnapshotEnricher: s.hub.enrichSnapshot,
		Router:           sessionRouterView{w.router},
		ProjectMgr:       projectSrc,
		Scheduler:        w.scheduler,
		CronSessions:     w.scheduler,
		SysWorkDir:       opts.Sysession.WorkDir,
		ScoutWorkDir:     datadir.FromRoot(opts.StateDir).PlannerScoutWorkDir(),
		ClaudeDir:        s.claudeDir,
		AllowedRoot:      opts.AllowedRoot,
		Agents:           w.agents,
		AgentIDs:         agentIDs,
		NodeAccess:       s.nodes,
		NodeCache:        s.nodeCache,
		StartedAt:        w.startedAt,
		BackendTag:       tag,
		WorkspaceID:      opts.Identity.WorkspaceID,
		WorkspaceName:    opts.Identity.WorkspaceName,
		VersionTag:       opts.Identity.Version,
		WatchdogNoOut:    w.watchdog.noOutPtr(),
		WatchdogTotal:    w.watchdog.totalPtr(),
		RetiredStore:     retiredReader,
		ValidateWS:       validateWorkspace,
		Outputs:          outputs,
		Notes:            notes,
		Digests:          digests,
		PutAway:          opts.PutAway,
		Health:           opts.Health,
		Workspaces:       workspaces,
		Purpose:          opts.Purpose,
		Planner:          opts.Planner.Enabled(),
	})
	sessionH.InitStaticStats()
	sessionH.WarmHistoryCache()
	// After the history scan it joins; appCtx ends it on shutdown, before
	// WaitWarmHistory waits for it.
	sessionH.WarmReplySearch(s.appCtx)
	// Router.Reset/Remove hook, fired on the caller's goroutine as the key
	// leaves the table (LRU eviction does not), registered once sessionH exists
	// so the fan-out is never half-wired during WarmHistoryCache: turns.Retire
	// frees the FIFO and tells its senders off-goroutine; RecordRetired stamps
	// the session and makes it visible to the history popover within one poll.
	if opts.Relays.Router != nil {
		retire, appCtx := w.turns.Retire, s.appCtx
		opts.Relays.Router.BindKeyRetired(func(key, sessionID string) {
			retire(appCtx, key)
			sessionH.RecordRetired(sessionID)
		})
	}
	return sessionH
}

// buildHealthHandler builds the server-owned probes (/health, /livez,
// /readyz). The dispatcher exists by now, so its metrics closure is a
// constructor argument (#2633).
func buildHealthHandler(opts ServerOptions, s *Server, w *wiring, router healthRouter) *HealthHandler {
	return &HealthHandler{
		dispatcherMetrics: s.dispatcher.Metrics,
		router:            router,
		auth:              s.auth,
		startedAt:         w.startedAt,
		workspaceID:       opts.Identity.WorkspaceID,
		workspaceName:     opts.Identity.WorkspaceName,
		version:           opts.Identity.Version,
		nodeAccess:        s.nodes,
		configSHA256:      opts.Config.SHA256,
		configLoadedAt:    opts.Config.LoadedAt,
		configLive:        opts.Config.Live,
		configPath:        opts.Config.Path,
		platforms:         s.platforms,
		beats:             opts.Beats,
	}
}
