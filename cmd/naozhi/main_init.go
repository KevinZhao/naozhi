package main

import (
	"cmp"
	"context"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/naozhi/naozhi/internal/cli"
	"github.com/naozhi/naozhi/internal/cli/backend"
	"github.com/naozhi/naozhi/internal/config"
	"github.com/naozhi/naozhi/internal/cron"
	"github.com/naozhi/naozhi/internal/ctxutil"
	"github.com/naozhi/naozhi/internal/datadir"
	"github.com/naozhi/naozhi/internal/node"
	"github.com/naozhi/naozhi/internal/osutil"
	"github.com/naozhi/naozhi/internal/planner/agent"
	"github.com/naozhi/naozhi/internal/project"
	"github.com/naozhi/naozhi/internal/server"
	"github.com/naozhi/naozhi/internal/session"
	"github.com/naozhi/naozhi/internal/shim"
	"github.com/naozhi/naozhi/internal/upstream"
	"github.com/naozhi/naozhi/internal/wireup"
)

// Pure init helpers extracted from main() so each is unit-testable against a
// fake config / shim manager (#396).

// resolveLogLevel maps a config.Log.Level string to a slog.Level; unknown or
// empty values fall back to Info.
func resolveLogLevel(level string) slog.Level {
	switch level {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// newLogHandler builds the JSON slog.Handler for the configured level.
func newLogHandler(w *os.File, cfg *config.Config, level slog.Leveler) slog.Handler {
	if level == nil {
		level = resolveLogLevel(cfg.Log.Level)
	}
	h := slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level})
	// trace_id / run_id / session_key from the ctx on every *Context log (#3436).
	return ctxutil.NewHandler(h)
}

// setupLogging installs the process-global slog default logger from cfg,
// writing to stdout. The returned LevelVar is what a config reload adjusts.
func setupLogging(cfg *config.Config) *slog.LevelVar {
	level := new(slog.LevelVar)
	level.Set(resolveLogLevel(cfg.Log.Level))
	slog.SetDefault(slog.New(newLogHandler(os.Stdout, cfg, level)))
	return level
}

// startWatchdogLoop launches the systemd liveness heartbeat goroutine.
// WATCHDOG=1 is sent unconditionally every 30s; the router HealthCheck result
// is a diagnostic only and never suppresses the heartbeat — normal write-lock
// activity (cleanup, spawn) would otherwise cause false negatives.
func startWatchdogLoop(ctx context.Context, hc func() bool) {
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if hc != nil && !hc() {
					slog.Warn("router mutex contended at watchdog tick")
				}
				_ = osutil.SdNotify("WATCHDOG=1")
			}
		}
	}()
}

// buildRemoteNodes constructs the multi-node aggregation client map from
// cfg.Workspaces; nil when none are configured (server treats nil and empty alike).
func buildRemoteNodes(cfg *config.Config) map[string]node.Conn {
	if len(cfg.Workspaces) == 0 {
		return nil
	}
	nodes := make(map[string]node.Conn, len(cfg.Workspaces))
	for id, nc := range cfg.Workspaces {
		nodes[id] = node.NewHTTPClient(id, nc.URL, nc.Token, nc.DisplayName)
	}
	return nodes
}

// buildReverseNodeAuth translates cfg.ReverseNodes into node.ReverseNodeAuth
// so internal/node does not import internal/config (#1411). Nil when no
// reverse nodes are configured, keeping the caller's len()>0 guard meaningful.
func buildReverseNodeAuth(cfg *config.Config) map[string]node.ReverseNodeAuth {
	if len(cfg.ReverseNodes) == 0 {
		return nil
	}
	auth := make(map[string]node.ReverseNodeAuth, len(cfg.ReverseNodes))
	for id, e := range cfg.ReverseNodes {
		auth[id] = node.ReverseNodeAuth{Token: e.Token, DisplayName: e.DisplayName}
	}
	return auth
}

// buildUpstreamConfig translates config.UpstreamConfig into upstream.Config so
// internal/upstream does not import internal/config (#1411). Nil when
// cfg.Upstream is nil.
func buildUpstreamConfig(cfg *config.Config) *upstream.Config {
	if cfg.Upstream == nil {
		return nil
	}
	return &upstream.Config{
		URL:         cfg.Upstream.URL,
		NodeID:      cfg.Upstream.NodeID,
		Token:       cfg.Upstream.Token,
		DisplayName: cfg.Upstream.DisplayName,
		Insecure:    cfg.Upstream.Insecure,
	}
}

// buildAgentOpts translates cfg.Agents into the session.AgentOpts map (router
// spawn path) and the cron.AgentOpts projection (toCronAgentOpts). Both maps
// are always non-nil.
func buildAgentOpts(cfg *config.Config) (map[string]session.AgentOpts, map[string]cron.AgentOpts) {
	agents := make(map[string]session.AgentOpts, len(cfg.Agents))
	for id, ac := range cfg.Agents {
		agents[id] = session.AgentOpts{
			Model:          ac.Model,
			ExtraArgs:      ac.Args,
			Effort:         ac.Effort,
			SystemPrompt:   ac.SystemPrompt,
			AccessProfile:  ac.AccessProfile,
			DefaultBackend: ac.Backend,
		}
	}
	cronAgents := make(map[string]cron.AgentOpts, len(agents))
	for id, a := range agents {
		cronAgents[id] = toCronAgentOpts(a)
	}
	return agents, cronAgents
}

// plannerBase is what the front Planner starts from: the general agent's
// options, as a session the user opens gets them (D149), with the backend
// that agent runs on named, the router's default when it names none. The
// front runs on claude whatever that is, and takes the agent's arguments
// only when they are that CLI's.
func plannerBase(agents map[string]session.AgentOpts, defaultBackend string) session.AgentOpts {
	base := agents["general"]
	base.DefaultBackend = cmp.Or(base.DefaultBackend, defaultBackend)
	return base
}

// plannerPromptFresh asks the claude CLI the Planner runs on (the claude
// backend's, whatever the default backend is) whether it knows the flag the
// front takes a new prompt on its conversation with. Asked once per run, so
// every spawn of the run builds the same argv; not at all with the Planner
// off, or with no claude backend for it to run on.
func plannerPromptFresh(ctx context.Context, enabled bool, runtimes map[string]session.BackendRuntime) bool {
	w := runtimes["claude"].Wrapper
	if !enabled || w == nil {
		return false
	}
	if w.KnowsFlag(ctx, agent.PromptFreshFlag) {
		return true
	}
	slog.Info("planner: the claude CLI does not list "+agent.PromptFreshFlag+"; the front starts without it, and a new prompt version reaches it with a change of shift (handoff, new conversation) rather than on its conversation",
		"path", w.CLIPath, "version", w.CLIVersion)
	return false
}

// buildRouting is the routing the server and the upstream connector share: the
// agent maps and the one KeyResolver over them, which carries the cron
// access-profile lookup the server's remote-dispatch gate needs.
func buildRouting(cfg *config.Config, agents map[string]session.AgentOpts, projectMgr *project.Manager, sched *cron.Scheduler) server.RoutingOptions {
	return server.RoutingOptions{
		Agents:        agents,
		AgentCommands: cfg.AgentCommands,
		Resolver:      wireup.KeyResolver(agents, cfg.AgentCommands, projectMgr, sched),
	}
}

// logConfigValidationDiagnostics logs every config.Validate() finding at its
// level. Error-level diags do NOT abort startup: runtime skips unknown IDs
// gracefully (docs/rfc/multi-backend.md §11.1 fail-soft).
func logConfigValidationDiagnostics(cfg *config.Config) {
	for _, diag := range cfg.Validate() {
		switch diag.Level {
		case "error":
			slog.Error("config validation",
				"field", diag.Field, "msg", diag.Msg, "hint", diag.Hint)
		default:
			slog.Warn("config validation",
				"field", diag.Field, "msg", diag.Msg, "hint", diag.Hint)
		}
	}
}

// backendWrappers holds the result of initBackendWrappers.
type backendWrappers struct {
	// Runtimes is one row per backend — wrapper plus the per-backend config the
	// router needs — instead of the five parallel map[backendID]→property tables
	// this used to carry (G2 #2666). Effort is populated only for backends whose
	// Protocol accepts one; others are warned and dropped. ConfiguredModels is
	// the operator-declared manifest (cli.backends[].models); agent-reported
	// manifests win at request time.
	Runtimes map[string]session.BackendRuntime
	Default  *cli.Wrapper
	// DefaultID is Default.BackendID, the router's backend for sessions that
	// name none. It differs from cfg.DefaultBackendID when that id is unlisted
	// or unregistered; Validate warns about that fallback.
	DefaultID string
}

// wrapperMap projects Runtimes back to id→wrapper for the health-sibling check,
// which is about wrappers specifically.
func (b backendWrappers) wrapperMap() map[string]*cli.Wrapper {
	out := make(map[string]*cli.Wrapper, len(b.Runtimes))
	for id, rt := range b.Runtimes {
		if rt.Wrapper != nil {
			out[id] = rt.Wrapper
		}
	}
	return out
}

// initBackendWrappers constructs cli.Wrapper instances for every enabled
// backend and selects the default. Returns ok=false when no usable backend is
// configured or the default's --version probe failed with no healthy sibling;
// the caller emits the operator-facing slog.Error.
func initBackendWrappers(
	ctx context.Context,
	cfg *config.Config,
	shimMgr *shim.Manager,
) (backendWrappers, bool) {
	backendsCfg := cfg.EnabledBackends()
	defaultBackend := cfg.DefaultBackendID()
	stateDir := datadir.ForStore(osutil.ExpandHome(cfg.Session.StorePath)).Root()

	out := backendWrappers{
		Runtimes: make(map[string]session.BackendRuntime, len(backendsCfg)),
	}

	type enabled struct {
		cfg config.CLIBackendConfig
		w   *cli.Wrapper
		p   cli.Protocol
	}
	var wrappers []enabled
	var probes sync.WaitGroup
	for _, b := range backendsCfg {
		profile, ok := backend.Get(b.ID)
		if !ok {
			// Empty ID is a single-backend config; treat it as claude.
			if b.ID == "" {
				profile, ok = backend.Get("claude")
			}
			if !ok {
				slog.Warn("skipping unknown cli.backends entry", "id", b.ID)
				continue
			}
		}
		proto := profile.NewProtocol(backend.ProtocolDeps{})
		// NewWrapperLazy + Probe(ctx) so a hung `<cli> --version` cannot pin
		// startup for the full 5s when SIGTERM arrives mid-init.
		w := cli.NewWrapperLazy(b.Path, proto, b.ID)
		w.ShimManager = shimMgr
		w.StateDir = stateDir
		// At once: a CLI not run since boot takes seconds to answer.
		probes.Go(func() { w.Probe(ctx) })
		wrappers = append(wrappers, enabled{b, w, proto})
	}
	probes.Wait()

	for _, e := range wrappers {
		b, w, proto := e.cfg, e.w, e.p
		rt := session.BackendRuntime{Wrapper: w}
		if b.Model != "" {
			rt.Model = b.Model
		}
		if len(b.Args) > 0 {
			rt.ExtraArgs = b.Args
		}
		if len(b.Models) > 0 {
			rt.ConfiguredModels = b.Models
		}
		// Capability check lives here (where the Protocol is built), not in
		// config validation. Warn rather than refuse to start: EnabledBackends()
		// propagates cli.effort to EVERY backend, so a mixed deployment setting
		// the top-level default would otherwise be unbootable.
		if b.Effort != "" {
			if cli.ProtocolCaps(proto).EffortTier {
				rt.Effort = b.Effort
			} else {
				cli.EmitSpawnDiags("config", []cli.SpawnDiag{{
					Layer:  "caps",
					Key:    "cli.backends[" + w.BackendID + "].effort",
					Action: "ignored",
					Reason: "backend does not accept a thinking-effort tier " +
						"(claude and ACP-protocol backends take --effort; codex's knob is " +
						"-c model_reasoning_effort= via that backend's args)",
				}})
			}
		}
		if out.Default == nil || w.BackendID == defaultBackend {
			out.Default = w
		}
		// Empty CLIVersion means `--version` failed. The wrapper stays
		// registered so the dashboard shows the intent, but spawns will fail;
		// Warn so operators notice at startup, not at the first message.
		if w.CLIVersion == "" {
			slog.Warn("cli backend version probe failed",
				"id", w.BackendID, "name", w.CLIName, "path", w.CLIPath,
				"hint", "binary missing or --version crashed; spawns will fail until resolved")
		} else {
			slog.Info("cli backend enabled",
				"id", w.BackendID, "name", w.CLIName,
				"path", w.CLIPath, "version", w.CLIVersion)
		}
		// Store the completed row LAST: the effort capability check above may
		// still be adding to it, and BackendRuntime is a value.
		out.Runtimes[w.BackendID] = rt
	}

	if out.Default == nil {
		return out, false
	}
	out.DefaultID = out.Default.BackendID
	// Default probe failed but a sibling is healthy: continue with a Warn so
	// explicit-backend sessions (e.g. sysession) stay usable; fast-fail only
	// when EVERY backend is unreachable (#903).
	if out.Default.CLIVersion == "" {
		if !backendsHaveHealthySibling(out.wrapperMap(), out.DefaultID) {
			return out, false
		}
		slog.Warn("default cli backend probe failed; healthy sibling(s) available — continuing startup",
			"default_id", out.DefaultID, "default_path", out.Default.CLIPath,
			"hint", "default-bound spawns will error until resolved; explicit-backend sessions remain usable")
	}
	_ = ctx
	return out, true
}

// backendsHaveHealthySibling reports whether any wrapper other than the
// default has a populated CLIVersion (#903).
func backendsHaveHealthySibling(wrappers map[string]*cli.Wrapper, defaultID string) bool {
	for id, w := range wrappers {
		if id == defaultID {
			continue
		}
		if w != nil && w.CLIVersion != "" {
			return true
		}
	}
	return false
}

// useConfiguredTimezone makes cron.timezone the process's local time. The
// push quiet hours, the daily caps, the morning brief, the scout and the
// patrol all read local time, and a server's own zone is usually UTC. Call it
// before the first goroutine starts: time.Local is not synchronised.
func useConfiguredTimezone(cfg *config.Config) {
	time.Local = cfg.ParseCronTimezone()
}
