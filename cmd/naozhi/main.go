package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"github.com/naozhi/naozhi/internal/apiwatch"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/naozhi/naozhi/internal/budget"
	"github.com/naozhi/naozhi/internal/config"
	"github.com/naozhi/naozhi/internal/datadir"
	"github.com/naozhi/naozhi/internal/dispatch"
	"github.com/naozhi/naozhi/internal/eventlog/persist"
	"github.com/naozhi/naozhi/internal/monitor/beat"
	"github.com/naozhi/naozhi/internal/monitor/health"
	"github.com/naozhi/naozhi/internal/monitor/wake"
	"github.com/naozhi/naozhi/internal/node"
	"github.com/naozhi/naozhi/internal/notify"
	"github.com/naozhi/naozhi/internal/osutil"
	"github.com/naozhi/naozhi/internal/planner/action"
	"github.com/naozhi/naozhi/internal/planner/activity"
	"github.com/naozhi/naozhi/internal/planner/agent"
	"github.com/naozhi/naozhi/internal/planner/brief"
	"github.com/naozhi/naozhi/internal/planner/custody"
	"github.com/naozhi/naozhi/internal/planner/digest"
	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/github"
	"github.com/naozhi/naozhi/internal/planner/habit"
	"github.com/naozhi/naozhi/internal/planner/patrol"
	"github.com/naozhi/naozhi/internal/planner/promise"
	"github.com/naozhi/naozhi/internal/planner/reader"
	"github.com/naozhi/naozhi/internal/planner/reap"
	"github.com/naozhi/naozhi/internal/planner/scout"
	"github.com/naozhi/naozhi/internal/planner/sidecar"
	"github.com/naozhi/naozhi/internal/planner/task"
	"github.com/naozhi/naozhi/internal/project"
	"github.com/naozhi/naozhi/internal/routerrelay"
	"github.com/naozhi/naozhi/internal/selfupdate"
	"github.com/naozhi/naozhi/internal/server"
	"github.com/naozhi/naozhi/internal/session"
	"github.com/naozhi/naozhi/internal/sessionkey"
	"github.com/naozhi/naozhi/internal/shim"
	"github.com/naozhi/naozhi/internal/sysession"
	"github.com/naozhi/naozhi/internal/transcribe"
	"github.com/naozhi/naozhi/internal/upstream"
	"github.com/naozhi/naozhi/internal/webhook"

	// Side-effect import: history-source factory registration lives in wireup
	// so internal/session stays backend-agnostic.
	"github.com/naozhi/naozhi/internal/wireup"
)

var version = "dev"

func main() {
	// Subcommand dispatch (before any flag parsing). A word that is not in
	// the registry — and a bare `naozhi` — prints the generated listing and
	// exits non-zero; the server path requires explicit flags (every service
	// unit passes --config), so a typoed subcommand can no longer silently
	// boot a server.
	if len(os.Args) <= 1 {
		printUsage(os.Stderr)
		os.Exit(2)
	}
	if os.Args[1] == "--version" {
		fmt.Println(version)
		return
	}
	if !strings.HasPrefix(os.Args[1], "-") {
		sc := findSubcmd(os.Args[1])
		if sc == nil {
			fmt.Fprintf(os.Stderr, "naozhi: unknown command %q\n\n", os.Args[1])
			printUsage(os.Stderr)
			os.Exit(2)
		}
		sc.run(os.Args[2:])
		return
	}

	fs, configPath := newSubFlagSet("naozhi", "config.yaml")
	fs.Parse(os.Args[1:])

	// Created before applyClaudeEnvSettings so readJSONWithRetry's sleeps
	// honour ctx.Done() from the first use of the settings file.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cfg, settingsErr, err := loadStartupConfig(ctx, *configPath)
	if err != nil {
		slog.Error("load config", "err", err)
		os.Exit(1)
	}

	logLevel := setupLogging(cfg)
	configFP := server.NewConfigFingerprint(cfg.Fingerprint.SHA256, cfg.Fingerprint.LoadedAt)
	reloader := newConfigReloader(absConfigPath(*configPath), cfg, logLevel, configFP)

	if settingsErr != nil {
		switch claudeSettingsErrSeverity(settingsErr) {
		case settingsErrSeverityCancel:
			slog.Warn("apply ~/.claude/settings.json env: aborted by ctx cancel", "err", settingsErr)
		case settingsErrSeverityMissing:
			slog.Warn("apply ~/.claude/settings.json env: file missing", "err", settingsErr)
		default:
			slog.Error("apply ~/.claude/settings.json env: read or parse failed", "err", settingsErr)
		}
	}
	// cc loads ~/.claude/settings.json itself via `--setting-sources user`; the
	// parent-process env injection above mainly feeds transcribe + sysession
	// Runner Bedrock auth (docs/rfc/direct-user-settings.md §7.1); keys the
	// shim column also allows reach spawned CLIs via baselineShimEnv.
	slog.Info("claude settings: loading user settings directly", "mode", "user")

	// Register built-in backend profiles before any consumer looks them up, and
	// install the history thumbnail hook (nil silently drops images in history).
	wireup.RegisterCLIBackends()
	wireup.WireHistoryThumbnails()

	// Fail-soft: error-level diags do NOT abort startup (docs/rfc/multi-backend.md §11.1).
	logConfigValidationDiagnostics(cfg)

	// One shim manager for all backends — each shim records its Backend in
	// state, so reconnect routing needs no per-backend state directories.
	shimMgr, err := shim.NewManager(shimManagerConfig(cfg))
	if err != nil {
		slog.Error("init shim manager", "err", err)
		os.Exit(1)
	}

	bws, ok := initBackendWrappers(ctx, cfg, shimMgr)
	if !ok {
		if bws.Default == nil {
			slog.Error("no usable cli backend configured")
		} else {
			// Default backend's --version probe failed: point the operator at
			// the config field instead of "spawn failed" on the first message.
			slog.Error("default cli backend is unavailable",
				"id", bws.Default.BackendID, "path", bws.Default.CLIPath,
				"hint", "fix the binary path in cli.backends or set cli.backend to an available backend")
		}
		os.Exit(1)
	}
	backendRuntimes := bws.Runtimes
	defaultBackend := bws.DefaultID
	wrapper := bws.Default

	noOutputTimeout, totalTimeout := cfg.ParseWatchdog()
	storePath := osutil.ExpandHome(cfg.Session.StorePath)
	workspace := osutil.ExpandHome(cfg.Session.CWD)
	if err := os.MkdirAll(workspace, 0700); err != nil {
		slog.Error("create workspace dir", "path", workspace, "err", err)
		os.Exit(1)
	}
	// One Layout for the session store's directory; every sibling path below
	// comes from it instead of being re-derived (#2641).
	sessionLayout := datadir.ForStore(storePath)
	// Only a warning hangs on this walk of every state file; startup must not
	// wait for it.
	go warnIfStateDirLarge(sessionLayout.Root())
	// An isolated instance reads no outside source on a schedule and
	// installs no update unless isolation.run_schedules says so.
	isolated := schedulesOff(cfg, sessionLayout.Root())

	// What the CLIs say about their model API calls (retries, turn timings,
	// watchdog kills), for the 系统 view's 接口监控. Bound before the router
	// exists, so a shim reattached at startup books its turns too.
	apiWatch := apiwatch.Open(sessionLayout.APIWatchRoot())
	defer apiWatch.Close()
	for _, rt := range backendRuntimes {
		if rt.Wrapper != nil {
			rt.Wrapper.APIWatch = apiWatch
		}
	}

	claudeDir := ""
	if home, err := os.UserHomeDir(); err == nil {
		claudeDir = filepath.Join(home, ".claude")
	}
	// Event log sits next to sessions.json; empty StorePath (test harnesses)
	// disables the persister via the same empty-string guard in NewRouter.
	eventLogDir := sessionLayout.EventsRoot()
	// Session-layer view of config.AccessProfiles (session must not import
	// config). Nil when none configured — sessions run on the global baseline.
	accessProfiles := buildAccessProfiles(cfg.AccessProfiles)

	// Opt-in naozhi-owned isolated Claude settings file; "" keeps the
	// `--setting-sources user` path (RFC naozhi-owned-settings-v3).
	naozhiSettingsFile := resolveNaozhiSettingsFile(cfg, storePath, claudeDir)

	// The claude model popover reads availableModels off a live process; seed the
	// same list from the settings file so a cold start offers it too.
	seedClaudeModelManifest(backendRuntimes, naozhiSettingsFile, claudeDir)

	// Opt-in operator MCP server set (RFC cli-mcp-config); "" omits --mcp-config.
	// Validated first: cc refuses to start on a bad --mcp-config, so an
	// unvalidated path would turn a typo into a total spawn outage.
	mcpConfigFile := resolveMCPConfigFile(cfg)

	// The router's notification consumers (dashboard hub, session handler) need
	// the router to exist first; they bind to this relay once built.
	routerEvents := &routerrelay.Relay{}
	router := session.NewRouter(session.RouterConfig{
		Observer:       routerEvents,
		Wrapper:        wrapper,
		DefaultBackend: defaultBackend,
		MaxProcs:       cfg.Session.MaxProcs,
		TTL:            cfg.ParseTTL(),
		PruneTTL:       cfg.ParsePruneTTL(),
		Model:          cfg.CLI.Model,
		ExtraArgs:      cfg.CLI.Args,
		// No router-wide Effort: initBackendWrappers already dropped the tier for
		// backends that cannot accept one; a router default would re-add it and
		// make the arg-drift comparison disagree with the real spawn.
		// One row per backend instead of five parallel columns (G2 #2666).
		BackendRuntimes:      backendRuntimes,
		AccessProfiles:       accessProfiles,
		DefaultAccessProfile: cfg.DefaultAccessProfile,
		NaozhiSettingsFile:   naozhiSettingsFile,
		CredentialExportExe:  credentialExportExe(),
		MCPConfigFile:        mcpConfigFile,
		PermissionMode:       cliPermissionMode(cfg),
		Workspace:            workspace,
		StorePath:            storePath,
		CostLedger: session.CostLedgerConfig{
			Disabled:      !cfg.Cost.IsEnabled(),
			RetentionDays: cfg.Cost.RetentionDays,
		},
		NoOutputTimeout: noOutputTimeout,
		TotalTimeout:    totalTimeout,
		ClaudeDir:       claudeDir,
		// BackendDirs feeds the jsonl history factories so "load earlier"
		// survives a naozhi restart. Read from the backend profiles rather than
		// repeated as literals here: `naozhi doctor` already reports
		// backend.Profile.HistoryDir as where a backend keeps its transcripts,
		// and two independent derivations of one fact drift (G2 #2666, and
		// #2668 for what that costs).
		BackendDirs:       backendHistoryDirs(),
		EventLogDir:       eventLogDir,
		EventLogGenerator: "naozhi",
	})

	// What the start took back is announced with an upgrade (notify.Start).
	reattached, shimSessions := router.ReconnectShimsCtx(ctx)

	// Critical-loop heartbeats; /health degrades when one goes stale. Its
	// startup grace starts here, before the first loop registers.
	beats := beat.New(wake.SystemClock())
	// Background tasks still running keep a session's idle CLI: the idle
	// expiry and the max_procs eviction would kill them with it.
	router.SetBackgroundCheck(wireup.BackgroundOpen)
	router.StartCleanupLoop(ctx, cfg.ParseTTL()/2, beats)
	router.StartShimReconcileLoop(ctx, 30*time.Second)

	// Parallel init: transcriber and project scan can overlap
	var (
		stt        transcribe.Service
		sttErr     error
		projectMgr *project.Manager
		projErr    error
		initWg     sync.WaitGroup
	)
	if cfg.Transcribe != nil && cfg.Transcribe.Enabled {
		initWg.Add(1)
		go func() {
			defer initWg.Done()
			stt, sttErr = transcribe.New(ctx, transcribe.Config{
				Region:       cfg.Transcribe.Region,
				LanguageCode: cfg.Transcribe.Language,
			})
			if sttErr == nil {
				if strings.Contains(cfg.Transcribe.Language, ",") {
					slog.Info("transcribe enabled", "region", cfg.Transcribe.Region, "mode", "multi-language", "languages", cfg.Transcribe.Language)
				} else {
					slog.Info("transcribe enabled", "region", cfg.Transcribe.Region, "language", cfg.Transcribe.Language)
				}
			}
		}()
	}
	if cfg.Projects.Root != "" {
		initWg.Add(1)
		go func() {
			defer initWg.Done()
			mgr, err := newProjectManager(cfg, sessionLayout)
			if err != nil {
				projErr = fmt.Errorf("init project manager: %w", err)
				return
			}
			if err := mgr.Scan(); err != nil {
				projErr = fmt.Errorf("scan projects: %w", err)
				return
			}
			projectMgr = mgr
			slog.Info("projects enabled", "root", osutil.ExpandHome(cfg.Projects.Root), "count", len(mgr.All()))
		}()
	}
	initWg.Wait()
	if sttErr != nil {
		slog.Error("init transcriber", "err", sttErr)
		os.Exit(1)
	}
	if projErr != nil {
		slog.Error("init failed", "err", projErr)
		os.Exit(1)
	}
	// After the project scan so the first start can register projects as
	// workspaces. Opening it here runs the journal retention and the
	// first-start seed once per process.
	plannerState := wireup.OpenPlannerState(sessionLayout, cfg.Workspace.ID, projectMgr)
	// Sessions' activities go to the journal from here on, those reconnected
	// above included; the outputs index is rebuilt from it first.
	activities := activity.NewRecorder(plannerState.Journal, plannerState.Workspaces)
	if err := activities.Load(time.Now()); err != nil {
		slog.Warn("planner outputs index partly rebuilt", "err", err)
	}
	router.SetActivitySink(activities)
	// The Planner's promises (among the 任务); their reminder exits are
	// bound once the inbox and the server exist.
	promises := promise.New(promise.Config{Path: sessionLayout.PlannerPromisesPath(), Journal: plannerState.Journal})
	// Sidecar files of the sessions the Planner dispatches (lineage and
	// purpose, §3.7); swept below once the router has its sessions.
	sidecars := sidecar.Open(sessionLayout.PlannerSessionsRoot(), nil)
	if n, err := sidecars.BaselineSeen(); err != nil {
		slog.Warn("session sidecars' seen_at baseline partly written", "set", n, "err", err)
	} else if n > 0 {
		slog.Info("session sidecars given a seen_at baseline", "set", n)
	}
	// The ledger of the user's lines of work (§15.17, D132): the Planner's
	// front blocks write it, its snapshot lists the open ones. Its open
	// items (§15.23, D143) are filed by the dispatched sessions' reports,
	// the front blocks and the user, and closed by the hourly GitHub
	// refresh once their pull request or issue is.
	fronts := front.New(sessionLayout.PlannerFrontsPath(), nil)
	// What a write changes of a line is journaled: the line's 活动 tab and
	// its conversation read it back (§15.24 第 2 期).
	fronts.SetJournal(plannerState.Journal)
	// The Planner's two sessions (planner:main for the user, planner:bg for the
	// rest, D148) behind one set of methods, each source's turns going to its
	// session; Start below, once the turn entry and the health machine exist.
	// Built even when planner.enabled is off, so /api/planner answers "off"
	// rather than 404.
	home, _ := os.UserHomeDir()
	agents, cronAgents := buildAgentOpts(cfg)
	plannerAgent := agent.NewPair(agent.Config{
		Enabled:    cfg.Planner.Enabled,
		Layout:     sessionLayout,
		Home:       home,
		Base:       plannerBase(agents, defaultBackend),
		DenyPaths:  []string{absConfigPath(*configPath), shimMgr.StateDir()},
		Sessions:   wireup.PlannerSessions{Router: router},
		Workspaces: plannerState.Workspaces,
		Journal:    plannerState.Journal,
		Promises:   wireup.PlannerPromises(promises),
		Fronts:     wireup.PlannerFronts(fronts),
		Items:      fronts.Items,
		MCPConfig:  mcpConfigFile,
		// The back's Bash for gh only where the session settings are naozhi's own.
		OwnSettings: naozhiSettingsFile != "",
		ClaudeDir:   claudeDir,
		PromptFresh: plannerPromptFresh(ctx, cfg.Planner.Enabled, backendRuntimes),
	})
	// The Planner's patrol (§15.6): weekday scout runs over the mail, Slack
	// and Asana MCP servers, read tools only; new findings wake the Planner.
	// It runs whether or not the Planner does, keeping them on disk; the
	// pre-meeting briefs run only for the Planner, which pushes each with a
	// notify block (§6.2).
	scouter := scout.New(scout.Config{
		Layout:    sessionLayout,
		MCPConfig: mcpConfigFile,
		Session:   wireup.ScoutSession(router),
		Wake:      wireup.ScoutWake(plannerAgent, agent.SourceScout),
		Brief:     wireup.ScoutWake(plannerAgent, agent.SourceBriefing),
		PlannerOn: wireup.PlannerOn(plannerAgent),
		Journal:   plannerState.Journal,
		Beats:     beats,
		Isolated:  isolated,
		// A run or brief whose model call found the credential expired goes
		// again once the Midway session is renewed, as custody's retry does.
		CredExpiry: wireup.MidwayExpiry,
	})
	// The Planner's web lookups (§15.12 ⑨, D107): a lookup block runs a
	// one-shot reader session with only the web search MCP tools; its short
	// answer with sources comes back as a turn that may only notify, promise
	// and ask.
	lookups := reader.New(reader.Config{
		Layout:    sessionLayout,
		MCPConfig: mcpConfigFile,
		Session:   wireup.ScoutSession(router),
		Deliver:   wireup.LookupDeliver(plannerAgent),
		Shift:     plannerAgent.ShiftName,
		Journal:   plannerState.Journal,
		Ctx:       ctx,
	})
	// Attachments live under each workspace root, usually outside the state dir
	// checked above; walking every root must not hold up startup.
	go warnIfAttachmentsLarge(workspaceRootLister{router: router, projectMgr: projectMgr}, attachmentGCMode(cfg))

	platforms, err := initPlatforms(cfg, stt)
	if err != nil {
		slog.Error("init platforms failed", "err", err)
		os.Exit(1)
	}

	if len(platforms) == 0 {
		slog.Warn("no platforms configured, running in dashboard-only mode")
	}

	// Cron + sysession orchestration lives in wireup.WireSchedulers; main keeps
	// the operator-facing logs.
	cronLoc := cfg.ParseCronTimezone()
	slog.Info("cron timezone", "location", cronLoc.String())
	if cfg.Cron.NotifyDefault.Platform != "" && cfg.Cron.NotifyDefault.ChatID != "" {
		// Truncated chat_id suffix only, so log aggregators never carry the
		// full group/user identifier.
		slog.Info("cron notify default configured",
			"platform", cfg.Cron.NotifyDefault.Platform,
			"chat_id_suffix", chatIDSuffix(cfg.Cron.NotifyDefault.ChatID))
	}
	// Outbound webhooks receive the same run events as the dashboard Hub
	// (docs/rfc/outbound-webhooks.md); nil when none is configured.
	var webhooks *webhook.Sender
	if eps := cfg.WebhookEndpoints(); len(eps) > 0 {
		webhooks = webhook.New(eps, webhook.WithNode(cfg.Workspace.ID))
		slog.Info("outbound webhooks enabled", "endpoints", len(eps))
	}
	// Webhooks are bound first in wireup.RunTelemetryRelays; the server binds the Hub to hubTelemetry.
	runTelemetry, hubTelemetry := wireup.RunTelemetryRelays(webhooks)
	// One gate for IM and cron, fed by the ledger; nil when cost.budget is off.
	budgetGate := budget.Attach(router.Runs().CostLedger(), cfg.BudgetLimits(), cfg.BudgetLocation(), nil)
	if budgetGate != nil {
		slog.Info("cost budget enforced", "location", cfg.BudgetLocation().String(), "action", cmp.Or(cfg.Cost.Budget.Action, string(budget.ActionBlock)))
	}
	schedulers, err := wireup.WireSchedulers(wireup.SchedulersDeps{
		Cfg:           cfg,
		Router:        router,
		Platforms:     platforms,
		Agents:        cronAgents,
		Workspace:     workspace,
		CronStorePath: osutil.ExpandHome(cfg.Cron.StorePath),
		ParentCtx:     ctx,
		Telemetry:     runTelemetry,
		BuildSysession: func() (*sysession.Manager, string, error) {
			return buildSysessionManager(cfg, router, projectMgr, wrapper, storePath, runTelemetry)
		},
		Budget:         budgetGate,
		Beats:          beats,
		ManualCronOnly: isolated,
	})
	if err != nil {
		slog.Error("start cron scheduler", "err", err)
		os.Exit(1)
	}
	// Degradable: warn + continue without daemons.
	if schedulers.SysessionBuildErr != nil {
		slog.Warn("sysession manager unavailable; daemons disabled", "err", schedulers.SysessionBuildErr)
	}
	scheduler := schedulers.Cron
	sysMgr := schedulers.Sysession
	sysWorkDir := schedulers.SysessionWorkDir
	// With sysession disabled SysessionWorkDir is empty, but the vision runner
	// below still needs its JSONLs to land where the history panel filters them.
	if sysWorkDir == "" {
		sysWorkDir = sysSessionsWorkDir(cfg, storePath)
	}

	nodes := buildRemoteNodes(cfg)
	if len(nodes) > 0 {
		slog.Info("multi-node configured", "nodes", len(nodes))
	}

	// Configure reverse-connecting nodes (NAT traversal)
	var rns *node.ReverseServer
	if len(cfg.ReverseNodes) > 0 {
		rns = node.NewReverseServer(buildReverseNodeAuth(cfg), cfg.Server.TrustedProxy)
		slog.Info("reverse node auth configured", "nodes", len(cfg.ReverseNodes))
	}

	// Image auto-orientation uses a dedicated image-capable runner (the sysession
	// Runner is text-only and may be disabled); a build failure turns the
	// feature off rather than failing startup. WorkDir MUST be the sys-sessions
	// dir: the claude CLI writes a transcript JSONL per invocation, and only
	// that dir is filtered out of the history panel.
	orientEnabled := cfg.ImageOrientEnabled()
	var orientRunner server.VisionOrienter
	if orientEnabled {
		binPath, orientBackendID := "", ""
		if wrapper != nil {
			binPath = wrapper.CLIPath
			orientBackendID = wrapper.BackendID
		}
		orientWorkDir, wdErr := sysession.EnsureWorkDir(sysWorkDir)
		if wdErr != nil {
			slog.Warn("image auto-orient disabled: sys-sessions workdir unusable", "err", wdErr, "dir", sysWorkDir)
			orientEnabled = false
		} else if vr, err := sysession.NewVisionRunner(sysession.RunnerConfig{
			BinPath:   binPath,
			BackendID: orientBackendID,
			WorkDir:   orientWorkDir,
			Model:     cfg.ImageOrient.Model,
		}); err != nil {
			slog.Warn("image auto-orient disabled: vision runner build failed", "err", err)
			orientEnabled = false
		} else {
			orientRunner = vr
		}
	}

	// Built before the server so the HTTP layer (reader) and the background
	// checker (writer) share one Status. updateChecker is nil when auto-update
	// is disabled; the endpoint then reports the running version only.
	updateStatus := selfupdate.NewStatus(version)
	var updateChecker *selfupdate.Checker
	if cfg.UpdateEnabled() {
		updateChecker = newUpdateChecker(ctx, cfg, platforms, updateStatus, isolated, sessionLayout.UpdateSchedulePath())
	}
	updateDashboardInstall := cfg.UpdateDashboardInstall()

	// Units are named once the health machine runs, so srv (whose node
	// cache names remote sessions) is set by then.
	var srv *server.Server
	unitNames := wireup.UnitNames(router, scheduler, func() (map[string][]map[string]any, map[string]string) {
		return srv.RemoteSessions()
	})
	// "等你" inbox and push pipeline (docs/rfc/planner.md §15.1); its
	// sources are bound once the health machine exists, below.
	notifier := notify.New(notify.Config{
		Clock:   wake.SystemClock(),
		Layout:  sessionLayout,
		Journal: plannerState.Journal,
		Beats:   beats,
		Name:    unitNames,
		Link:    wireup.DashboardLink(cfg.Server.Addr),
		Start:   notify.Start{Version: version, Shims: shimSessions, Reattached: reattached},
		Midway:  wireup.MidwayExpiry,
	})
	// Side notes in the session view (§15.3 ③), read back from the journal
	// and pushed as the health machine and the inbox write it.
	notes := wireup.SessionNotes(plannerState.Journal, notifier, sidecars, router, plannerAgent.TellLater, unitNames)

	// Morning brief (早报, §15.1): judged after the first health reconcile
	// past 08:30 on a weekday, pushed once through the notifier. Only the
	// health machine's Watch pokes it, so healthMon is set by then.
	var healthMon *health.Machine
	// Custody (built below) holds the watch switch (§15.12 ⑥): which of the
	// sessions the user opened the digests and 任务 observe.
	var custodian *custody.Engine
	watched := func(key string) bool { return custodian != nil && custodian.Watched(key) }
	// Session digests (§15.12 ②, D100): each task: session's and each
	// observed session's, written as its turns end and its health moves,
	// read by the Planner (index.json points at them) and the task cards.
	// Only with the Planner on: nothing else reads them.
	digestSrc := wireup.DigestSources{
		Router:   router,
		Health:   func() health.Snapshot { return healthMon.Snapshot() },
		Sidecars: sidecars,
		Outputs:  activities,
		Inbox: func() []notify.Item {
			open, _ := notifier.List(0)
			return open
		},
		Workspaces: plannerState.Workspaces,
		Watched:    watched,
	}
	var digests *digest.Writer
	var observed func(key string) bool
	if cfg.Planner.Enabled {
		digests = digest.New(digest.Config{
			Dir:     sessionLayout.PlannerDigestRoot(),
			Facts:   digestSrc.Facts,
			Ready:   digestSrc.Ready,
			Keys:    digestSrc.Keys,
			Written: func(string) { healthMon.Poke() },
			Live:    func(key string) bool { return router.SessionFor(key) != nil },
			Retired: wireup.DigestRetired(sidecars),
		})
		observed = digestSrc.Observed
		router.SetActivitySink(wireup.DigestSink{Recorder: activities, Digests: digests,
			Taint: &wireup.Taint{Router: router, Sidecars: sidecars}})
	}
	// Puts a done task's session away (§5.2, D95); built below, once custody
	// (whose "你在旁边" it waits on) exists.
	var reaper *reap.Reaper
	sources := wireup.CustodySources{Router: router, Outputs: activities}
	// The Planner's action blocks, built below once the server and custody
	// exist; a task's state set before then has no report to settle.
	var actions *action.Runner
	// The 任务 (§15.4): the dispatched sessions, the watched sessions the
	// user opened (你开的, §15.12 ⑥) and the promises, their states by
	// health, the Planner's status blocks and the user, who can stop a
	// dispatched session.
	tasks := task.New(task.Config{
		Sessions: sidecars,
		Promises: promises,
		Health:   func() health.Snapshot { return healthMon.Snapshot() },
		Journal:  plannerState.Journal,
		Stop:     wireup.StopTask(router, func(key string) { srv.DropPlannerQueue(key) }, plannerAgent.Tell),
		OnState: func(key string, st task.State) {
			actions.TaskState(key, st)
			reaper.OnState(key, st)
		},
		ReapWait:  func(key string) (string, time.Time) { return reaper.Wait(key) },
		Live:      wireup.TaskLive(router),
		Digest:    func(key string) bool { return digests.Path(key) != "" },
		Watched:   watched,
		Name:      unitNames,
		UserSince: sources.UserSince,
		// Which sessions of a line of work a message still reaches (§15.24 ①).
		LastActive: wireup.ReapSources{Router: router}.LastActive,
	})
	plannerAgent.SetTaskIndex(wireup.PlannerTaskIndex(tasks, digests))
	plannerAgent.SetRoutines(wireup.PlannerRoutineList(scheduler))
	// The kinds of thing the Planner is asked to dispatch again and again
	// (§15.24, D152): it names each dispatch's topic, the gateway counts
	// them by workspace and topic and, on the third day in thirty, asks
	// the user whether it should be a standing task. A time picked goes to
	// the front as the user's words, which writes the routine block. The
	// clock is in the scheduler's time zone: the times offered are read off
	// the dispatches' hours and weekdays, and become cron expressions.
	habits := habit.New(habit.Config{
		Path:      sessionLayout.PlannerHabitPath(),
		Now:       func() time.Time { return time.Now().In(cronLoc) },
		Inbox:     notifier,
		Routines:  wireup.HabitRoutines(scheduler),
		Workspace: wireup.HabitWorkspace(plannerState.Workspaces),
		Answer:    wireup.HabitAnswer(plannerAgent, nil),
	})
	notifier.HandleDecisions(habit.Handler, habits.Decide)
	plannerAgent.SetTopics(wireup.PlannerTopics(habits))
	// The project patrol (§15.23, D142). Its deterministic checks: hourly,
	// with no model, over the workspaces that had a session in the last 7
	// days; its hits are open items of the ledger. Its deep check: once a
	// week per workspace, a one-shot read-only session whose new findings
	// wake the Planner, which sorts them; the caps on what comes of them
	// are the patrol's. It follows the one pause and stays off on an
	// isolated instance, as the scout does.
	// A deep check's allow rules are its whole grant only where the session
	// settings are naozhi's own: under dontAsk the base file's
	// permissions.allow is left out. With the CLI reading
	// ~/.claude/settings.json itself the user's own allow rules would widen
	// what the session reads, so there it gets no deny rules, and does not
	// run.
	var patrolDeny func() []string
	if naozhiSettingsFile != "" {
		patrolDeny = plannerAgent.ReadDeny
	}
	patroller := patrol.New(patrol.Config{
		Dir:         sessionLayout.PlannerPatrolRoot(),
		Workspaces:  plannerState.Workspaces.LocalDirs,
		Active:      wireup.PatrolActive(plannerState.Journal, nil, wireup.PatrolOwnTask(sidecars)),
		Items:       fronts,
		Worktrees:   wireup.PatrolWorktrees(sidecars),
		Routines:    wireup.PatrolRoutines(scheduler, plannerState.Workspaces),
		Self:        wireup.PatrolSelf(plannerState.Journal),
		PausedUntil: notifier.PausedUntil,
		Isolated:    isolated,
		Session:     wireup.PatrolSession(router),
		Wake:        wireup.PatrolWake(plannerAgent),
		// What the Planner may not read, a deep check may not either.
		Deny:     patrolDeny,
		TaskOpen: wireup.PatrolTaskOpen(tasks),
		Alarm:    wireup.PatrolAlarm(notifier),
		Ctx:      ctx,
		// The user's say on a finding (§15.23 ④): "做" reaches the Planner
		// as their words, a finding settled closes its cards.
		Answer:     wireup.PatrolAnswer(plannerAgent, nil),
		CloseCards: wireup.PatrolCloseCards(notifier),
	})
	notifier.HandleDecisions(patrol.Handler, patroller.DecideCard)
	// What the user has looked at is known only with the Planner on (custody
	// observes their sessions then): off, the brief lists the sessions that
	// finished in its window.
	var briefMembers func([]front.Front) (map[string][]task.FrontSession, []task.FrontSession)
	if cfg.Planner.Enabled {
		briefMembers = tasks.Fronts
	}
	briefer := brief.New(brief.Config{
		Journal: plannerState.Journal,
		Health:  func() health.Snapshot { return healthMon.Snapshot() },
		Inbox: func() []notify.Item {
			open, _ := notifier.List(0)
			return open
		},
		Tasks:        tasks.List,
		Push:         notifier.Announce,
		Name:         unitNames,
		Workspaces:   plannerState.Workspaces,
		Calendar:     scouter.Calendar,
		Patrol:       scouter.Since,
		ScoutPending: scouter.Pending,
		Routines:     wireup.RoutineResults(scheduler),
		Carried:      notifier.Carried,
		Parked:       plannerAgent.Parked,
		// The brief names the line of work a question or a new result is
		// about; the Planner brings the ledger up to date first (§15.18,
		// D133; §15.24, D152).
		Fronts:  fronts.Open,
		Members: briefMembers,
		// The patrol's parts (§15.23 ⑤; §15.24, D151).
		Projects:        wireup.BriefProjects(patroller),
		ProjectsBriefed: patroller.Briefed,
		Tidy:            wireup.BriefTidy(plannerAgent),
		Tidying:         plannerAgent.Tidying,
		// With several nodes the scout's node sends the brief, each node's
		// Planner covering its own sessions (docs/rfc/remote-planner.md §2.1).
		Elsewhere: func() bool { return multiNode(cfg) && !scouter.Enabled() },
	})

	// Custody (§5.4, D93): the gateway watching sessions for the user. It
	// sends through srv's own send path and reads the health machine, both
	// set before Run below. It runs only with the Planner on.
	// actions (declared above), built below, takes the cards with no
	// recommended option to the Planner; custody runs only after it is set.
	custodian = custody.New(custody.Config{
		Sessions: sidecars,
		Send: func(key, text string, reason custody.Reason, n int) error {
			return srv.SubmitCustody(key, text, string(reason), n)
		},
		Inbox:     notifier,
		Journal:   plannerState.Journal,
		Health:    func() health.Snapshot { return healthMon.Snapshot() },
		Local:     sources.Local,
		Workflows: sources.Workflows,
		LastUser:  sources.LastUser,
		Progress:  sources.Progress,
		FailText:  sources.FailText,
		Settled:   sources.Settled,
		Asking:    sources.Asking,
		Name:      unitNames,
		Events:    sources.Events,
		HandOff:   func(key, what string) error { return actions.HandOff(key, what) },
		SendUser:  func(key, text string) error { return srv.SubmitUser(key, text) },
		// The one pause (D94): the inbox's holds custody too.
		PausedUntil: notifier.PausedUntil,
		Pause:       notifier.Pause,
		CredExpiry:  wireup.MidwayExpiry,
		Woke:        wake.NewDetector(wake.SystemClock()).Woke,
		Disabled:    !cfg.Planner.Enabled,
	})
	reapSources := wireup.ReapSources{Router: router, Health: func() health.Snapshot { return healthMon.Snapshot() }, ClaudeDir: claudeDir,
		Transcripts: wireup.NewTranscriptDirs()}
	reaper = reap.New(reap.Config{
		Sessions:   sidecars,
		Session:    reapSources.Session,
		LastActive: reapSources.LastActive,
		Nearby:     custodian.Nearby,
		Waiting:    wireup.ReapWaiting(notifier),
		Yours:      tasks.YoursDone,
		Archive:    reapSources.Archive,
		Restore:    reapSources.Restore,
		Dirs:       reapSources.Dirs,
		InUse:      reapSources.InUse,
		Git:        reap.Exec{},
		Inbox:      notifier,
		Journal:    plannerState.Journal,
		Name:       unitNames,
		PutAway:    func(key string) { actions.PutAway(key) },
	})

	// Meeting recording (docs/rfc/meeting-notes.md), macOS with
	// meeting.enabled; nil otherwise.
	meetings := wireup.OpenMeetings(wireup.MeetingDeps{
		Enabled:  cfg.Meeting.Enabled,
		Layout:   sessionLayout,
		Router:   router,
		Promises: promises,
		Fronts:   fronts,
		Notifier: notifier,
		Journal:  plannerState.Journal,
		Calendar: scouter.Calendar,
		// The summary reads the projects with the Planner's read scope.
		Workspaces: plannerState.Workspaces,
		ReadRules:  plannerAgent.ReadRules,
	})
	// The gateway's progress notes on a session whose turn is over with
	// background work going on (§15.22 ④, D141), on the health loop's minute;
	// only with the Planner on, as the notes they join are.
	progressNotes := func() {}
	// The lines of work the gateway made for dispatches that named none are
	// its own to end once nothing is left of them (§15.24), on the same
	// loop, hourly.
	idleFronts := func() {}
	if cfg.Planner.Enabled {
		progressNotes = wireup.ProgressNotes(notes, router, watched)
		idleFronts = wireup.IdleFronts(tasks, fronts, time.Now)
	}

	routing := buildRouting(cfg, agents, projectMgr, scheduler)
	// The options of the sessions the Planner dispatches: at dispatch, and
	// rebuilt from their sidecar when one respawns from the dashboard.
	taskOpts := wireup.TaskOpts{Base: agents["general"], Sessions: sidecars, Planner: plannerAgent.Name(),
		MCPConfig: mcpConfigFile, MCPPath: func(key string) string { return sessionLayout.TaskMCPConfigPath(persist.KeyHash(key)) }}
	// The health monitor reads srv's node and discovery caches, so it is built
	// after srv; srv only reads it once it serves.
	srv = server.NewWithOptions(server.ServerOptions{
		Addr:             cfg.Server.Addr,
		Router:           router,
		Platforms:        platforms,
		Routing:          routing,
		Scheduler:        scheduler,
		Backend:          defaultBackend,
		Beats:            beats,
		Outputs:          activities,
		Notes:            notes,
		Digests:          digests,
		Planner:          plannerAgent.Front,
		Scout:            scouter,
		Lookups:          lookups,
		Fronts:           fronts,
		Patrol:           patroller,
		PutAway:          wireup.PutAwayRecord{Sidecars: sidecars, EventsDir: sessionLayout.EventsRoot()},
		Briefs:           briefer,
		Health:           func() health.Snapshot { return healthMon.Snapshot() },
		APIWatch:         apiWatch,
		Workspaces:       plannerState.Workspaces,
		UnitName:         unitNames,
		Notify:           notifier,
		Tasks:            tasks,
		Reopen:           reaper.Reopen,
		Meetings:         meetings,
		Custody:          custodian,
		Purpose:          sidecars.Purpose,
		TaskOpts:         taskOpts.ForKey,
		AllowedRoot:      workspace,
		IMAccess:         cfg.IMAccessPolicy(),
		IMRateLimit:      dispatch.RateLimit{MsgsPerMin: cfg.IMRateLimit.MsgsPerMin, Burst: cfg.IMRateLimit.Burst},
		IMBudget:         budgetGate,
		IMGroupScope:     dispatch.GroupScope(cfg.Session.GroupScope),
		IMThreadAutoOpen: cfg.Session.ThreadAutoOpen,
		StateDir:         sessionLayout.Root(),
		Config: server.ConfigOptions{
			// Path enables the access-profile create endpoint; absolute so the
			// write target survives cwd changes. Secrets dir holds *_FILE
			// tokens (0600).
			Path:                    absConfigPath(*configPath),
			SHA256:                  cfg.Fingerprint.SHA256,
			LoadedAt:                cfg.Fingerprint.LoadedAt,
			Live:                    configFP,
			Reload:                  reloader.Reload,
			AccessProfileSecretsDir: sessionLayout.AccessProfileSecretsRoot(),
			ModelSettingsPath:       naozhiSettingsFile,
		},
		Queue: server.QueueOptions{
			MaxDepth:     cfg.QueueMaxDepth(),
			CollectDelay: cfg.ParseCollectDelay(),
			Mode:         cfg.QueueMode(),
		},
		DashboardToken: cfg.Server.DashboardToken,
		TrustedProxy:   cfg.Server.TrustedProxy,
		ProjectManager: projectMgr,
		Transcriber:    stt,
		Update: server.UpdateOptions{
			Status:           updateStatus,
			Checker:          updateChecker,
			DashboardInstall: &updateDashboardInstall,
		},
		Sysession: server.SysessionOptions{
			Manager: sysMgr,
			WorkDir: sysWorkDir,
		},
		ImageOrient: server.ImageOrientOptions{
			Enabled: orientEnabled,
			Model:   cfg.ImageOrient.Model,
			Runner:  orientRunner,
		},
		Identity: server.IdentityOptions{
			WorkspaceID:   cfg.Workspace.ID,
			WorkspaceName: cfg.Workspace.Name,
			Version:       version,
		},
		Watchdog: server.WatchdogOptions{
			NoOutput: noOutputTimeout,
			Total:    totalTimeout,
		},
		Lifecycle: server.LifecycleOptions{
			StartupCtx: ctx,
			OnReady: func() {
				if err := osutil.SdNotify("READY=1"); err != nil {
					slog.Warn("sd_notify READY failed", "err", err)
				}
			},
		},
		Remote: server.RemoteOptions{
			Nodes:         nodes,
			ReverseServer: rns,
		},
		Relays: server.RelayOptions{
			Router:       routerEvents,
			RunTelemetry: hubTelemetry,
		},
	})

	// Session ledger and health state machine (docs/rfc/planner.md §3.8). It
	// only reads; with no planner state root it still runs, journaling and
	// writing index.json nothing. Its loop ends with ctx.
	healthMon = health.New(health.Config{
		Clock: wake.SystemClock(),
		Collect: wireup.HealthSources{
			Router:      router,
			Cron:        scheduler,
			Sysession:   sysMgr,
			Remote:      srv.RemoteSessions,
			Discovered:  srv.DiscoveredSessions,
			EventLogDir: eventLogDir,
			Sidecars:    sidecars,
			Scout:       scouter,
			Digests:     digests,
			Observed:    observed,
		}.Collect,
		Journal:    plannerState.Journal,
		Workspaces: plannerState.Workspaces,
		IndexPath:  plannerState.IndexPath,
		Beats:      beats,
		Watch: func() {
			notifier.WatchPeer()
			briefer.Poke()
			progressNotes()
			idleFronts()
		},
	})
	routerEvents.BindMonitor(healthMon.Poke)
	healthMon.Subscribe(tasks.Observe)
	healthMon.Subscribe(custodian.HandleHealth)
	healthMon.Subscribe(func(health.Event) { reaper.Poke() })
	if digests != nil {
		healthMon.Subscribe(wireup.DigestOnHealth(digests))
		go digests.Run(ctx)
	}
	go healthMon.Run(ctx)
	plannerAgent.Start(ctx, srv)
	notifier.SetHealth(healthMon)
	notifier.SetCustody(custodian.Covers)
	go notifier.Run(ctx)
	promises.SetReminder(wireup.PromiseReminder{Notify: notifier, Note: plannerAgent.Note, Planner: plannerAgent.Wake, Fronts: fronts})
	go promises.Run(ctx)
	// The Planner's action blocks (§6.2): parsed from the turn results of its
	// two sessions; a dispatch starts a task: session at once (D88), and a task
	// left 进行中 after it reported, or that ended a turn without reporting,
	// gets the back Planner a receipt.
	actions = action.New(action.Config{
		Planner:    sessionkey.PlannerMainKey,
		Back:       sessionkey.PlannerBgKey,
		Inbox:      notifier,
		Promises:   promises,
		Workspaces: plannerState.Workspaces,
		Sessions:   sidecars,
		Tasks:      tasks,
		Brief:      briefer.Hold,
		Spawn:      wireup.TaskSpawner{Router: router, Opts: taskOpts, Submit: srv.SubmitPlanner, Digests: digests}.Spawn,
		Note:       plannerAgent.Note,
		Tell:       plannerAgent.TellTo,
		TellLater:  plannerAgent.TellLater,
		TellAlong:  plannerAgent.TellAlong,
		Dispatched: func(d action.Dispatched) {
			plannerAgent.RecordDispatched(agent.Dispatched{Key: d.Key, Title: d.Title, Front: d.Front})
		},
		Reports:          wireup.PlannerReports(router),
		Digests:          digests,
		Outside:          plannerAgent.OutsideTurn,
		TellRefused:      plannerAgent.TellRefusedTo,
		TellUnrun:        plannerAgent.TellUnrunTo,
		UnrunTurn:        plannerAgent.UnrunTurn,
		PlannerBusy:      plannerAgent.Busy,
		Background:       sources.Background,
		UserSent:         sources.UserSent,
		UserTyped:        sources.UserSince,
		Reopen:           func(key string) error { return reaper.Reopen(ctx, key) },
		Prompted:         sources.Prompted,
		Custody:          custodian,
		StopProcess:      wireup.StopProcess(router, func(key string) { srv.DropPlannerQueue(key) }),
		Asking:           sources.Asking,
		TellWatch:        plannerAgent.TellWatch,
		WatchTurn:        plannerAgent.WatchTurn,
		TellWatchRefused: plannerAgent.TellWatchRefusedTo,
		SessionDir:       sources.Dir,
		Words:            wireup.PlannerWords(plannerAgent),
		Relay:            srv.SubmitRelay,
		RelayTarget:      srv.RelayTarget,
		SideNote: func(key, text, why string) error {
			_, err := notes.Write(key, text, why)
			return err
		},
		NoteTarget: wireup.NoteTarget(router),
		Remember:   plannerAgent.Remember,
		Park:       plannerAgent.Park,
		Routines:   wireup.PlannerRoutines{Sched: scheduler},
		Front:      fronts.Apply,
		Items:      fronts,
		Fronts:     fronts,
		Lookup:     wireup.PlannerLookup(lookups),
		TellAnswer: wireup.PlannerTellAnswer(plannerAgent),
		// The blocks naming a patrol finding, and the turns its findings
		// start.
		PatrolTurn:        plannerAgent.PatrolTurn,
		TellPatrolRefused: plannerAgent.TellPatrolRefusedTo,
		// The receipts about a task dispatched to fix a finding, and the
		// turns they start: held to the patrol's limits as well.
		PatrolTaskTurn:  plannerAgent.PatrolTaskTurn,
		TellPatrol:      plannerAgent.TellPatrol,
		TellPatrolLater: plannerAgent.TellPatrolLater,
		TellPatrolAlong: plannerAgent.TellPatrolAlong,
		Patrol:          patroller,
		Habit:           habits,
		Ctx:             ctx,
	})
	// A watch line the Planner held goes out as its session stands then.
	plannerAgent.SetWatchNow(actions.WatchNow)
	// A line that ended, or that the user spoke to, has no question left
	// open about it.
	wireup.LineAsks(plannerState.Journal, actions.LineOver, actions.LineSaid)
	// The result is judged by the turn's sources before the ledger lets go
	// of a request carried over from the last run.
	resultSink := func(key, text string) {
		actions.Result(key, text)
		// A watched session's turn ending with the user away is a result
		// for them (§15.12 ⑥), custody's "你在旁边" judging the away; only
		// queued here, on the read loop.
		custodian.Ended(key)
		srv.PlannerResult(key)
	}
	router.SetResultSink(resultSink)
	// A CLI gone (reclaimed idle, evicted, exited) took its background
	// tasks with it: the check held on them is woken now.
	router.SetEndSink(actions.Gone)
	// A Planner turn the restart cut across: its reply, if it came while
	// naozhi was down, is acted on now, and the requests nothing answers no
	// longer judge the next turn.
	srv.SettlePlannerTurns(router.ReattachedTurn, resultSink)
	go actions.Run(ctx)
	go custodian.Run(ctx)
	if cfg.Planner.Enabled {
		go reaper.Run(ctx)
		// The registered repositories' GitHub issues, hourly, where the
		// Planner reads (§15.14 ⑤): it has no network tool of its own.
		// The same round closes the open items whose pull request or issue
		// is over.
		go github.New(github.Config{Dir: sessionLayout.PlannerGitHubRoot(), Workspaces: plannerState.Workspaces.LocalDirs, Ledger: fronts}).Run(ctx)
		go patroller.Run(ctx)
	}
	go sidecars.Run(ctx, func(key string) bool { return router.SessionFor(key) != nil })
	go briefer.Run(ctx)
	go scouter.Run(ctx)
	go meetings.Run(ctx)

	// Upstream connector: this node connects to a primary.
	if cfg.Upstream != nil {
		// srv runs relayed sends on the Orchestrator IM and the dashboard use.
		conn := upstream.New(buildUpstreamConfig(cfg), wireup.UpstreamRouter(router), projectMgr,
			upstreamDiscovery(claudeDir, router, projectMgr), srv)
		conn.ServeFiles(srv.NodeFiles())
		conn.ServePlanner(srv.NodePlanner())
		go conn.Run(ctx)
		slog.Info("upstream connector starting", "url", cfg.Upstream.URL, "node_id", cfg.Upstream.NodeID)
	}

	// runShutdown is idempotent via shutdownOnce so the signal path and the
	// server-exit path (select below) each run it exactly once; otherwise a
	// srv.Start error would skip scheduler/router teardown and a clean server
	// exit without a signal would deadlock on <-shutdownDone.
	shutdownDone := make(chan struct{})
	var shutdownOnce sync.Once
	runShutdown := func(reason string) {
		shutdownOnce.Do(func() {
			defer close(shutdownDone)
			defer func() {
				if r := recover(); r != nil {
					slog.Error("panic during shutdown", "panic", r)
				}
			}()
			// Per-phase timing makes a hung subsystem attributable from
			// journalctl alone (grep `phase=`).
			shutdownT0 := time.Now()
			slog.Info("shutdown starting", "reason", reason)
			// The run is stopping normally from here: a service manager that
			// cuts the teardown short is not a crash for the next start to
			// report. Only a run that never got here leaves its marker.
			notifier.Close()
			if err := osutil.SdNotify("STOPPING=1"); err != nil {
				slog.Warn("sd_notify STOPPING failed", "err", err)
			}
			cancel()
			// Ordered teardown contract: sysmgr → scheduler → http-drain → router
			// (runshutdown_order_test.go pins it; a new subsystem MUST take the
			// correct slot). Stop-overflow policies deliberately differ and MUST
			// NOT be harmonised (#1169): sysession force-exits (its daemons run
			// user-prompt-derived strings through a CLI, and a leaked goroutine
			// on a torn-down router could echo excerpts into another session);
			// cron budget-then-leaks (deliveries re-resolve via dispatch retry, so
			// leaking is safe and force-exit would kill long jobs).
			//
			// schedStopBudget caps a wedged cron drain at ~5s instead of the
			// scheduler's ~35s internal budget so later phases still run (#1897).
			const schedStopBudget = 5 * time.Second
			runShutdownSteps([]shutdownStep{
				// Sysession first: daemon Tick paths call into router, so racing
				// Scheduler.Stop / Router.Shutdown would be unsafe. Manager.Stop is
				// a hard wg.Wait — a daemon ignoring ctx panics the process rather
				// than leaking. nil Manager (degraded mode) keeps the slot.
				{name: "sysmgr", run: func() {
					if sysMgr == nil {
						return
					}
					sysStopCtx, sysStopCancel := context.WithTimeout(context.Background(), 5*time.Second)
					sysMgr.Stop(sysStopCtx)
					sysStopCancel()
				}},
				// Scheduler before router: in-flight cron jobs still call
				// GetOrCreate/Send. StopContext (not bare Stop) honours the host
				// deadline; persistOnShutdown ALWAYS runs so no snapshot is lost.
				{name: "scheduler", run: func() {
					schedStopCtx, schedStopCancel := context.WithTimeout(context.Background(), schedStopBudget)
					scheduler.StopContext(schedStopCtx)
					schedStopCancel()
				}},
				// The scout beside the scheduler, for the same reason: its run's
				// session calls into the router. A run cut short leaves no record.
				{name: "scout", run: scouter.Stop},
				{name: "reader", run: lookups.Stop},
				// The meeting recorder likewise: its summary session calls into
				// the router, and its helper closes the segment it is writing.
				{name: "meeting", run: meetings.Stop},
				// The patrol's round in flight: its git and gh calls end with
				// the cancel above, and nothing of it is left writing the
				// ledger while the rest goes down. Its deep check's session
				// calls into the router, as the scout's does.
				{name: "patrol", run: patroller.Stop},
				// ShutdownComplete closes after srv.Shutdown's 30s drain, i.e. after
				// every in-flight handler finished, so router.Shutdown never races a
				// half-cleaned session map. Already closed on server-exit paths.
				// After the scheduler: its last run.ended must still go out;
				// before http-drain so the budget is not spent on it.
				{name: "webhooks", run: func() {
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					webhooks.Close(ctx)
				}},
				{name: "http-drain", run: func() { <-srv.ShutdownComplete() }},
				{name: "router", run: router.Shutdown},
			})
			slog.Info("shutdown complete", "reason", reason, "total_ms", time.Since(shutdownT0).Milliseconds())
		})
	}

	reloader.bindApply(srv.ApplyHotConfig, router.Backends().AccessProfiles, budgetGate)

	watchSignals(func() {
		if _, err := reloader.Reload(ctx); err != nil {
			slog.Error("SIGHUP config reload failed", "err", err)
		}
	}, runShutdown)

	slog.Info("naozhi starting",
		"version", version,
		"addr", cfg.Server.Addr,
		"workspace_id", cfg.Workspace.ID,
		"workspace_name", cfg.Workspace.Name,
		"backend", defaultBackend,
		"model", cfg.CLI.Model,
		"max_procs", cfg.Session.MaxProcs,
		"platforms", len(platforms),
	)
	// Operators copy these URLs into the IM console; WS-only platforms omitted.
	logWebhookEndpoints(cfg, platforms)
	// A profile default_backend silently moves new sessions off the router
	// default, so name each one that does.
	logProfileDefaultBackends(cfg, defaultBackend)

	// config.Load already logged this, but before setupLogging installed the
	// configured handler, so it went to stderr rather than the service log.
	config.WarnDashboardToken(cfg.Server.DashboardToken)
	registerConfigSecrets(cfg)

	serverErr := make(chan error, 1)
	go func() {
		serverErr <- srv.Start(ctx)
	}()

	// Retention for the data-dir trees no writer prunes for itself (J6 of #2548):
	// one ticker, three passes. Everything else that trims does so as a side
	// effect of writing, and stays where it is.
	go newDataDirSweeper(cfg, sessionLayout, shimMgr, sysWorkDir).Run(ctx)

	startWatchdogLoop(ctx, router.HealthCheck)

	// Best-effort and error-swallowing so a failed check never disturbs the
	// gateway; dev builds self-skip.
	startUpdateChecker(ctx, updateChecker)

	select {
	case err := <-serverErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("server error", "err", err)
			runShutdown("server-error")
			<-shutdownDone
			os.Exit(1)
		}
		// Clean server exit without a signal still needs scheduler/router drain.
		runShutdown("server-exit")
		<-shutdownDone
	case <-shutdownDone:
		<-serverErr
	}
}

// multiNode reports whether this naozhi is one of several nodes: it polls
// nodes, takes reverse nodes, or dials a primary.
func multiNode(cfg *config.Config) bool {
	return len(cfg.Workspaces) > 0 || len(cfg.ReverseNodes) > 0 || cfg.Upstream != nil
}
