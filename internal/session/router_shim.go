// Package session router shim reconcile + reconnect loop.
//
// This file holds shim management: discovering surviving shim processes,
// classifying their state, reconnecting (or shutting down) them on startup,
// and the periodic reconcile loop.
package session

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/naozhi/naozhi/internal/claudefs"
	"github.com/naozhi/naozhi/internal/cli"
	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/sessionkey"
	"github.com/naozhi/naozhi/internal/shim"
	"github.com/naozhi/naozhi/internal/textutil"
)

// shimManagedKeys returns the set of session keys that have a surviving shim
// process. Called by NewRouter to skip async JSONL loading for sessions that
// will be fully restored by ReconnectShims (replay + JSONL user entries). It
// reads through Inspect, so the cleanup and the first discovery log stay with
// the startup ReconnectShimsCtx.
func (b *BackendRegistry) shimManagedKeys() map[string]bool {
	managers := b.shimManagers()
	if len(managers) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	for _, mgr := range managers {
		entries, err := mgr.Inspect()
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.Verdict == shim.StateLive {
				seen[e.State.Key] = true
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	return seen
}

// shimManagers returns the distinct ShimManager instances across wrappers.
// Dedup is by *shim.Manager pointer identity: wrappers sharing one manager
// appear once; separately-constructed managers appear separately, since each
// owns its own UNIX socket / cgroup pool and Discover()/handshake must hit each.
func (b *BackendRegistry) shimManagers() []*shim.Manager {
	var out []*shim.Manager
	seen := make(map[*shim.Manager]bool)
	add := func(w *cli.Wrapper) {
		if w == nil || w.ShimManager == nil || seen[w.ShimManager] {
			return
		}
		seen[w.ShimManager] = true
		out = append(out, w.ShimManager)
	}
	for _, w := range b.bk.Wrappers() {
		add(w)
	}
	add(b.bk.Fallback())
	return out
}

// resetRetireBudget bounds one manager's dead-CLI retire probe on a reset.
const resetRetireBudget = 3 * time.Second

// retireDeadShim offers key's shim a retire from each shim manager (see
// shim.Manager.RetireDeadShim, which acts only on a shim whose own hello says
// its CLI is dead) and reports whether one of them took its socket down.
func (b *BackendRegistry) retireDeadShim(key string) bool {
	for _, mgr := range b.shimManagers() {
		ctx, cancel := context.WithTimeout(context.Background(), resetRetireBudget)
		retired, err := mgr.RetireDeadShim(ctx, key)
		cancel()
		if retired {
			slog.Info("reset: retired dead-CLI shim", "key", key)
			return true
		}
		if err != nil {
			slog.Debug("reset: dead-CLI shim retire did not apply", "key", key, "err", err)
		}
	}
	return false
}

// shimState classifies how ReconnectShimsCtx should dispatch a discovered shim.
// The zero value (shimStateSkip) is the safe no-op, so a new bool flag that
// defaults false cannot silently reroute an existing case.
type shimState int

const (
	shimStateSkip      shimState = iota // spawn in flight or session already has a live process
	shimStateOrphan                     // session missing; shim must be killed
	shimStateNoWrapper                  // no CLI wrapper registered for the shim's backend
	shimStateDrift                      // stored CLI args differ from current config
	shimStateReconnect                  // ready for Reattach
)

// classifyShimState is a pure decision tree over the inputs ReconnectShimsCtx
// observes per discovered shim, kept separate so it can be table-tested.
//
// Order matters: spawning > orphan > hasLiveProc > wrapperNil > argsDrift.
// A spawn in flight always wins because the new shim's state file may race
// ahead of ManagedSession registration — skipping avoids a false-orphan
// shutdown of the fresh shim.
func classifyShimState(spawning, sessFound, hasLiveProc, wrapperNil, argsDrift bool) shimState {
	if spawning {
		return shimStateSkip
	}
	if !sessFound {
		return shimStateOrphan
	}
	if hasLiveProc {
		return shimStateSkip
	}
	if wrapperNil {
		return shimStateNoWrapper
	}
	if argsDrift {
		return shimStateDrift
	}
	return shimStateReconnect
}

// shutdownShimViaReconnect briefly reconnects to an existing shim and asks it
// to Shutdown gracefully, timeout-guarded so a hung socket cannot stall the
// caller. With sigusr2Fallback, a failed Reconnect sends SIGUSR2 (the shim's
// reload-and-die signal) to the shim PID unless the PID failed the binary
// identity check; otherwise failure is silent and the next tick revisits. It
// owns context cancel so callers cannot forget it. Returns no error.
func shutdownShimViaReconnect(
	parentCtx context.Context,
	wrapper *cli.Wrapper,
	state shim.State,
	timeout time.Duration,
	sigusr2Fallback bool,
) {
	rctx, rcancel := context.WithTimeout(parentCtx, timeout)
	defer rcancel()

	var (
		handle  *shim.ShimHandle
		connErr error
	)
	if wrapper != nil && wrapper.ShimManager != nil {
		handle, connErr = wrapper.ShimManager.Reconnect(rctx, state.Key, 0)
	} else {
		connErr = fmt.Errorf("no shim manager for backend %q", state.Backend)
	}
	if connErr == nil {
		handle.Shutdown()
		return
	}
	if sigusr2Fallback {
		shim.SignalAfterFailedReconnect(state.ShimPID, connErr)
	}
}

// reconnectHooks is what SpawnReconnect borrows from the session layer.
// ResolveUnknown reads the main transcript's tail (the file markTranscript
// marks) for the session the shim names, else the stored one: a backlog of
// background-task frames alone cannot say whether the turn ended. Anything it
// cannot read counts as still running.
func reconnectHooks(claudeDir string, backendDirs map[string]string, backendID, workspace, storedSID string, knownWorkflows []string) cli.ReconnectHooks {
	return cli.ReconnectHooks{KnownWorkflowTasks: knownWorkflows, ResolveUnknown: func(helloSID string) bool {
		sid := cmp.Or(helloSID, storedSID)
		if !claudefs.IsValidSessionID(sid) {
			return false
		}
		path := mainTranscript(claudeDir, backendDirs, backendID, workspace, sid)
		if path == "" {
			return false
		}
		ended, err := claudefs.TranscriptTurnEnded(path)
		if err != nil {
			slog.Debug("reconnect: transcript tail unreadable, keeping turn running", "session_id", sid, "err", err)
		}
		return ended
	}}
}

// firstArgvDivergence returns the first differing token of two argv slices as
// an (old, new) pair; "(absent)" marks a slice that ended first, both empty
// means equal. Tokens come from config.yaml (model ids, effort tiers, flags),
// so logging them verbatim is safe.
func firstArgvDivergence(oldArgs, newArgs []string) (string, string) {
	const absent = "(absent)"
	n := max(len(oldArgs), len(newArgs))
	for i := range n {
		o, w := absent, absent
		if i < len(oldArgs) {
			o = oldArgs[i]
		}
		if i < len(newArgs) {
			w = newArgs[i]
		}
		if o != w {
			return o, w
		}
	}
	return "", ""
}

// adoptableShimKey reports whether a live shim whose key is absent from
// sessions.json may be rebuilt + reconnected rather than killed (#1875). It
// rejects sys:/scratch:/scout: keys (never persisted, so a live shim there is an
// anomaly) and keys failing validation, mirroring validateKeyForShim: a
// malformed key on a shim state file is evidence of tampering, not a session.
func adoptableShimKey(key string) bool {
	if sessionkey.IsSysKey(key) || sessionkey.IsScratchKey(key) || sessionkey.IsOneShotKey(key) {
		return false
	}
	return sessionkey.ValidateSessionKey(key) == nil
}

// adoptLiveShim rebuilds a ManagedSession for a live shim missing from
// sessions.json and publishes it, so classifyShimState sees sessFound=true and
// reconnects instead of orphan-killing (#1875). The shim state file is the
// source of truth (key, workspace, backend, session_id); it is adapted to a
// storeEntry and built via restoreSessionFromEntry so the adopted session is
// wired identically to persisted ones. Cost/label/model re-populate from the
// first post-reconnect system/init + result events.
func (r *Router) adoptLiveShim(tx sessTx, state shim.State, backendID string) *ManagedSession {
	entry := &storeEntry{
		Key:       state.Key,
		SessionID: state.SessionID,
		Workspace: state.Workspace,
		Backend:   backendID,
	}
	// The overlay holds the resolved profile the CLI was spawned under; without
	// it the adopted session records "" and its next resume re-resolves the
	// account. It is pinned because it is the account this CLI's conversation
	// actually ran on: an unpinned "" (global credentials) would let
	// default_access_profile fill it on the next resume, crossing accounts.
	if state.SpawnOverlay != nil {
		entry.AccessProfile = state.SpawnOverlay.AccessProfile
		entry.AccessProfilePinned = true
	}
	r.restoreSessionFromEntry(tx, state.Key, entry)
	s := tx.Get(state.Key)
	if s != nil {
		// The entry above carries no LastCumulativeCost because there is no store
		// entry to carry it from. Without this the first post-reconnect result —
		// a CUMULATIVE figure covering turns this process never saw — would be
		// differenced against zero and billed to whichever run arrives first.
		s.markCostBaselineUnknown()
	}
	return s
}

// ReconnectShimsCtx discovers surviving shim processes and reconnects their
// sessions. main calls it once after NewRouter and the reconcile loop calls it
// on every tick; parentCtx bounds the per-shim handshakes so SIGTERM aborts
// them promptly instead of waiting per session. sessions counts the shims
// found holding a session this tick did not already have attached, and
// reconnected those it took back (the startup's "会话接回 n/n").
func (r *Router) ReconnectShimsCtx(parentCtx context.Context) (reconnected, sessions int) {
	managers := r.backends.shimManagers()
	if len(managers) == 0 {
		return 0, 0
	}

	// Aggregate states across all managers and dedupe on key, as each shim
	// is uniquely identified by the session key regardless of backend.
	// A tick whose live set no manager saw change logs at DEBUG.
	seenKey := make(map[string]bool)
	var states []shim.State
	level := slog.LevelDebug
	for _, mgr := range managers {
		ss, changed, err := mgr.Discover()
		if err != nil {
			slog.Warn("shim discovery failed", "err", err)
			continue
		}
		if changed {
			level = slog.LevelInfo
		}
		for _, s := range ss {
			if seenKey[s.Key] {
				continue
			}
			seenKey[s.Key] = true
			states = append(states, s)
		}
	}
	slog.Log(parentCtx, level, "shim discovery complete", "found", len(states))

	driftCheck := driftArgs{backends: &r.backends, spawn: &r.spawn}
	for _, state := range states {
		var tgt shimTarget
		r.ss.View(func(v sessView) { tgt = lookupShimTarget(v, state); tgt.closing = r.shimKeyClosing(state, tgt) })
		if tgt.closing {
			// Neither adopt, reconnect nor orphan-shut it: the close owns it.
			continue
		}

		// Resolve the wrapper recorded at shim startup so reconnect uses the
		// matching Protocol and binary; an empty Backend falls back to the
		// router default.
		recWrapper, recBackendID := r.backends.wrapperFor(state.Backend)

		// Args drift is only meaningful when we have a wrapper;
		// classifyShimState picks the branch.
		var argsDrift bool
		var storedBase, currentArgs []string
		if recWrapper != nil {
			argsDrift, storedBase, currentArgs = driftCheck.shimArgsDrift(recWrapper, recBackendID, state, tgt.sess)
		}
		// Surface the drift per-field on the session (#2543): live sessions
		// hit shimStateSkip below and would otherwise discard it. Lock-free
		// store; also clears a stale marker once config and argv re-agree.
		if tgt.sess != nil && recWrapper != nil {
			if argsDrift {
				d := overlayDriftFields(storedBase, currentArgs)
				tgt.sess.overlayDrift.Store(&d)
			} else {
				tgt.sess.overlayDrift.Store(nil)
			}
		}

		// Adopt-before-classify (#1875): a live shim absent from sessions.json is
		// not necessarily an orphan — the store is written lazily (saveIfDirty
		// every 30s, entries with empty session_id dropped), so a session spawned
		// just before a crash has a live shim and no record. Adopt only when a
		// wrapper exists and the key is adoptable; otherwise fall through.
		if !tgt.found && !tgt.spawning && recWrapper != nil && adoptableShimKey(state.Key) {
			var adopted bool
			tgt, adopted = r.adoptShimTarget(state, recBackendID)
			if tgt.closing {
				continue
			}
			if adopted {
				slog.Info("adopted live shim missing from store",
					"key", state.Key,
					"session_id", state.SessionID,
					"pid", state.ShimPID)
			}
		}
		sess, sessPrevIDs := tgt.sess, tgt.prevIDs
		// sessKey names the session in the table, the event log and the drift
		// marks; state.Key stays the shim's own (its socket).
		sessKey := tgt.key

		st := classifyShimState(tgt.spawning, tgt.found, tgt.live, recWrapper == nil, argsDrift)
		if st != shimStateSkip && st != shimStateOrphan {
			sessions++
		}
		switch st {
		case shimStateSkip:
			// Next tick re-evaluates if anything changed.
			continue
		case shimStateOrphan:
			slog.Info("orphan shim found, shutting down", "key", state.Key)
			// Bounded reconnect so a hung shim socket cannot stall startup;
			// falls through to SIGUSR2 if the timeout fires.
			shutdownShimViaReconnect(parentCtx, recWrapper, state, shimReconnectTimeout, true)
			continue
		case shimStateNoWrapper:
			slog.Warn("shim reconnect skipped: no wrapper for backend",
				"key", state.Key, "backend", state.Backend)
			continue
		case shimStateDrift:
			// Naming the first divergence lets an operator tell an EXPECTED
			// restart (config edit) from a spurious one (a pre-#2494 shim whose
			// state carries no overlay — see the legacy_state attr).
			oldTok, newTok := firstArgvDivergence(storedBase, currentArgs)
			slog.Info("shim config drifted, shutting down old shim",
				"key", state.Key,
				"old_args_len", len(storedBase),
				"new_args_len", len(currentArgs),
				"first_diff_old", oldTok,
				"first_diff_new", newTok,
				"legacy_state", state.SpawnOverlay == nil)
			tail, closedAt := r.hist.eventLogTail(parentCtx, sessKey), time.Now()
			// classify guarantees recWrapper is non-nil, so no SIGUSR2
			// fallback; if Reconnect fails, the next tick revisits.
			shutdownShimViaReconnect(parentCtx, recWrapper, state, shimReconnectTimeout, false)
			// A cron run that was mid-turn in that shim just lost its answer to
			// the operator's own config edit — record the why, so the adoption
			// verdict (router_adopt.go) can say config_drift instead of the
			// generic interrupted (#2749).
			r.drift.mark(sessKey)
			// The session is now suspended until the next user message, so
			// backfill an empty history (proc-nil safe) or the panel stays blank
			// until the user sends. A startup loader or an earlier tick may have
			// filled it already; the pre-check only skips the read.
			if !sess.hasInjectedHistory() {
				// IIFE so a panic inside the inject / extractLastPromptFromProcess
				// still releases the context's timer.
				func() {
					histCtx, histCancel := context.WithTimeout(parentCtx, shimReconnectTimeout)
					defer histCancel()
					if r.hist.injectRestoredHistory(histCtx, sess, shimChainIDs(sessPrevIDs, state.SessionID), restoreViaShimDrift) {
						sess.extractLastPromptFromProcess()
					}
				}()
			}
			r.hist.fillDowntime(parentCtx, sess, sessKey, recBackendID, tail, closedAt, nil, nil)
			continue
		}
		// shimStateReconnect falls through: the reconnect body is too long to
		// nest inside the switch.

		// Timeout-bounded so a stuck shim handshake cannot stall NewRouter
		// indefinitely; on timeout we log and keep iterating.
		lastSeq := int64(0) // full replay on restart
		mark := markTranscript(r.hist.claudeDir, r.hist.backendDirs, recBackendID, sess.Workspace(), state.SessionID)
		// Read ahead of the dial: what the CLI says from then on is not logged
		// until the sink is bound below.
		logTail, dialed := r.hist.eventLogTail(parentCtx, sessKey), time.Now()
		spawnCtx, spawnCancel := context.WithTimeout(parentCtx, shimReconnectTimeout)
		hooks := reconnectHooks(r.hist.claudeDir, r.hist.backendDirs, recBackendID, sess.Workspace(), state.SessionID, sess.WorkflowBoard().knownTaskIDs())
		// bookResults' callback, bound by SpawnReconnect before its read loop.
		hooks.OnResult = r.resultFor(sess)
		proc, replays, err := recWrapper.SpawnReconnect(
			spawnCtx, state.Key, lastSeq, recWrapper.Protocol,
			r.spawn.noOutputTimeout, r.spawn.totalTimeoutFor(sessKey), hooks,
		)
		spawnCancel()
		if err != nil {
			// ENOENT on the socket path = zombie shim (live PID, missing socket).
			// Discover prunes it on the next tick, but eager cleanup spares 30s
			// of WARN spam and failing dashboard retries. isENOENTErr unwraps
			// wrapper layers rather than matching strerror text, which is
			// locale-dependent (mismatches under LANG=zh_CN.UTF-8).
			if isENOENTErr(err) {
				slog.Warn("shim reconnect: socket missing, cleaning up zombie",
					"key", state.Key, "pid", state.ShimPID, "err", err)
				if mgr := r.backends.managerFor(recBackendID); mgr != nil {
					mgr.ForceCleanupZombie(state)
				}
				continue
			}
			slog.Warn("shim reconnect failed", "key", state.Key, "err", err)
			continue
		}

		// Bind before any JSONL work: readLoop is already running inside
		// SpawnReconnect, and a result event hitting the nil-callback path
		// leaves the dashboard stuck on a "running" spinner.
		proc.SetOnTurnDone(func() { r.notifyChange() })
		bookUnownedResults(sess, proc)
		bookCodeChanges(sess, proc, func() { r.ss.Update(markChanged); r.notifyChange() })
		r.bookActivity(sess, proc)
		r.bindPeerKeys(proc)

		// SpawnReconnect has no SpawnOptions, so launch-time state (effort tier,
		// settings file) is recovered from the argv the shim recorded.
		proc.SeedFromSpawnArgs(state.CLIArgs, r.spawn.naozhiSettingsFile, sess.Workspace())

		// SpawnReconnect has no cwd (shim owns it), so the SubagentLinker has an
		// empty projectDir and Resolve bails on every team agent task_id. Replay
		// the workspace so it can locate
		// ~/.claude/projects/<encoded-cwd>/<session>/subagents/.
		if ws := sess.Workspace(); ws != "" {
			proc.SetCwdForLinker(ws)
		}

		// Replays are NOT injected into EventLog (no per-event timestamps), but
		// they carry `system.task_started` markers for teammate/sidechain agents
		// the shim saw before restart. Without feeding those to the Linker the
		// dashboard drill-in serves 202 forever. Walk the replay once and kick an
		// async Resolve per unique task_id (Resolve is idempotent + cached).
		if linker := proc.Linker(); linker != nil {
			for _, ev := range replayLinkerTasks(recWrapper.Protocol, replays) {
				name := strings.TrimSpace(ev.Description)
				if i := strings.IndexByte(name, ':'); i > 0 {
					name = strings.TrimSpace(name[:i])
				}
				// wallclock 0 = skip Resolve's staleness filter: replay frames
				// carry no per-event timestamp, and any time.Now()-derived value
				// would be newer than the real task and let every candidate
				// pass anyway. Fail open honestly; Resolve's other guards
				// (sessionID match, toolUseID dedup, modtime order) still apply.
				go linker.Resolve(parentCtx, ev.TaskID, ev.ToolUseID, name, ev.Description, 0)
			}
		}

		// Restore dashboard history from the event log or JSONL, not from the
		// replay: replay events lack native timestamps and would break ordering
		// against user entries. Fill only an empty persistedHistory
		// (ReattachProcessNoCallback seeds proc from it exactly once); the
		// pre-check just skips the read, as startup loaders may fill it meanwhile.
		if !sess.hasInjectedHistory() {
			// parentCtx, not r.hist.ctx: that is cancelled as Shutdown's
			// FIRST action, so a reconcile tick during the drain window would
			// load zero entries and leave the panel empty. maxPersistedHistory +
			// shimReconnectTimeout still bound hung storage.
			histCtx, histCancel := context.WithTimeout(parentCtx, shimReconnectTimeout)
			r.hist.injectRestoredHistory(histCtx, sess, shimChainIDs(sessPrevIDs, state.SessionID), restoreViaShimReconnect)
			histCancel()
		}
		// No replay: the CLI said nothing the log could lack.
		if len(replays) > 0 {
			r.hist.fillDowntime(parentCtx, sess, sessKey, recBackendID, logTail, dialed, replays, recWrapper.Protocol)
			r.hist.fillReplayedTurn(parentCtx, sess, sessKey, logTail, dialed, replays, recWrapper.Protocol, proc.SessionID())
		}

		// Before the attach, so no reader sees the process without them:
		// background tasks are judged from the CLI's start, not from this
		// attach, and the replay may hold ends the event log never got.
		sess.setReattached(proc, shimStartedAt(state), replayTaskEntries(recWrapper.Protocol, replays))

		// Re-check and attach in one transaction; see commitShimReattach.
		outcome := r.commitShimReattach(state, sessKey, sess, proc, recBackendID, recWrapper)
		switch outcome {
		case reattachReplaced:
			proc.Close()
			slog.Info("shim reconnect aborted: session replaced concurrently", "key", state.Key)
			continue
		case reattachSendInFlight:
			proc.Close()
			slog.Info("shim reconnect deferred: send in flight on session",
				"key", state.Key)
			continue
		}
		// Bound once sess holds proc: an abandoned reattach above closes proc
		// for a session that never held it.
		sess.setEndMark(mark)
		bookWorkflows(sess, proc, r.hist.projectsRoot, func() { r.ss.Update(markChanged); r.notifyChange() }, r.BumpVersion)
		bookProcessEnd(sess, proc, r.hist.claudeDir, r.endFor(sess, proc))

		// Persist sink goes last so the history inject + shim replay above land
		// with sinkReady=false and are dropped rather than written back to disk
		// (RFC §3.2.2).
		r.hist.installPersistSink(parentCtx, sess, proc, sessKey)

		// Sidebar label instead of "(no prompt)".
		sess.extractLastPromptFromProcess()

		reconnected++
		slog.Info("session reconnected via shim",
			"key", state.Key,
			"session_id", state.SessionID,
			"replayed", len(replays))
	}

	if reconnected > 0 {
		r.settleReconnected(reconnected)
	}
	return reconnected, sessions
}

// settleReconnected finishes a reconcile tick that reattached n sessions.
// Defensive activeCount reconciliation (#394): spawns run concurrently and
// both Add(1) in a transaction; a same-key race can drift the counter ±1
// (spurious ErrMaxProcs). countActive here converges it each reconcile tick
// without an O(N) walk on the spawn fast path. pendingSpawns is left alone:
// in-flight spawns release it on their way out.
func (r *Router) settleReconnected(n int) {
	r.notifyChange()
	slog.Info("shim reconnect complete", "count", n)
	r.ss.Update(func(tx sessTx) { r.countActive(tx) })
}

// shimChainIDs is the resume chain whose JSONL a shim's session restores
// from: the session's previous IDs, then the shim's own when it has one.
func shimChainIDs(prevIDs []string, sessionID string) []string {
	ids := make([]string, 0, len(prevIDs)+1)
	ids = append(ids, prevIDs...)
	if sessionID != "" {
		ids = append(ids, sessionID)
	}
	return ids
}

// shimTarget is what ReconnectShimsCtx knows about the session a shim belongs
// to, read in one transaction.
type shimTarget struct {
	sess *ManagedSession
	// key is the key sess lives under: state.Key, or the new key of a
	// promoted scratch whose shim kept the scratch key (renamedShimSession).
	key      string
	found    bool
	live     bool // sess has a live process
	spawning bool // a spawn for the key is in flight
	closing  bool // naozhi is closing the key's process (shim_closing.go)
	// prevIDs is a copy: the field is guarded by the table lock and written
	// by the async history-load goroutine and concurrent spawns.
	prevIDs []string
}

func lookupShimTarget(v sessView, state shim.State) shimTarget {
	t := shimTarget{key: state.Key}
	t.sess, t.found = v.Lookup(state.Key)
	if t.found {
		t.live = t.sess.isAlive()
		t.prevIDs = slices.Clone(t.sess.prevSessionIDs)
	}
	_, t.spawning = v.Ext().SpawnInFlight(state.Key)
	if !t.found && !t.spawning {
		if s := sessionRidingShim(v, state.CLIPID); s != nil {
			// RenameSession (scratch promote) moves the live process to a new
			// key while the shim keeps the key it was started under, so the
			// shim's key no longer names a session yet the shim is in use.
			// Reporting it found+live classifies it Skip instead of Orphan,
			// which would shut down the CLI under the renamed session.
			t.sess, t.found, t.live = s, true, true
		} else if k, s := renamedShimSession(v, state); s != nil {
			// The same promote seen after a restart: the renamed session is
			// restored with no process, so the PID match above cannot find
			// it; its session ID can.
			t.sess, t.found, t.key = s, true, k
			t.prevIDs = slices.Clone(s.prevSessionIDs)
		}
	}
	return t
}

// renamedShimSession returns the session a promoted scratch's shim belongs to
// when no process holds it: the stored session under another key with the
// shim's session ID, restored and not yet spawned (no process at all, no
// spawn in flight). A session that has a process of its own, even a dead one,
// was closed or respawned since, and the scratch shim is an orphan.
func renamedShimSession(v sessView, state shim.State) (string, *ManagedSession) {
	if !sessionkey.IsScratchKey(state.Key) || state.SessionID == "" {
		return "", nil
	}
	k, ok := v.KeyForID(state.SessionID)
	if !ok || k == state.Key {
		return "", nil
	}
	s, ok := v.Lookup(k)
	if !ok || s.loadProcess() != nil || s.getSessionID() != state.SessionID {
		return "", nil
	}
	if _, spawning := v.Ext().SpawnInFlight(k); spawning {
		return "", nil
	}
	return k, s
}

// shimKeyClosing reports whether naozhi is closing the session a shim
// belongs to, under the shim's own key or the one its session moved to.
func (r *Router) shimKeyClosing(state shim.State, t shimTarget) bool {
	return r.closing.has(state.Key) || (t.key != state.Key && r.closing.has(t.key))
}

// sessionRidingShim returns the session whose live process is the CLI a shim
// runs, matched by CLI PID: the shim state's session_id is often empty, and
// a live CLI PID belongs to exactly one shim. nil when no session holds it.
func sessionRidingShim(v sessView, cliPID int) *ManagedSession {
	if cliPID <= 0 {
		return nil
	}
	for _, s := range v.All() {
		if p := s.loadProcess(); p != nil && p.Alive() && p.PID() == cliPID {
			return s
		}
	}
	return nil
}

// adoptShimTarget adopts a live shim whose key had no session and no spawn
// in flight when ReconnectShimsCtx looked. It re-checks first: a concurrent
// spawn may have installed the session, or its in-flight marker, since. A
// session that is there now wins over adopting a duplicate; a spawn in flight
// reports spawning so classifyShimState skips instead of adopting a competing
// copy. adopted reports whether the shim state was published as a session.
func (r *Router) adoptShimTarget(state shim.State, backendID string) (t shimTarget, adopted bool) {
	r.ss.Update(func(tx sessTx) {
		t = lookupShimTarget(tx.View, state)
		if t.closing = r.shimKeyClosing(state, t); t.found || t.spawning || t.closing {
			return
		}
		// Genuinely absent + no spawn in flight: rebuild from the shim state
		// file so classifyShimState sees sessFound and reconnects.
		r.adoptLiveShim(tx, state, backendID)
		t, adopted = lookupShimTarget(tx.View, state), true
	})
	return t, adopted
}

// reattachOutcome is how commitShimReattach ended.
type reattachOutcome int

const (
	reattachDone reattachOutcome = iota
	// reattachReplaced: the key's session is no longer the one reconnect
	// prepared, or has a live process of its own.
	reattachReplaced
	// reattachSendInFlight: a Send still holds the session's sendMu; the next
	// tick retries (#750).
	reattachSendInFlight
)

// commitShimReattach attaches a reconnected shim process to sess. TOCTOU
// guard: it re-checks that the session hasn't been replaced by a concurrent
// spawn while reconnect replayed history outside the table, and attaches in
// the same transaction so a concurrent GetOrCreate cannot see
// isAlive()==false between check and attach. On any outcome but
// reattachDone the caller owns proc and closes it.
func (r *Router) commitShimReattach(state shim.State, key string, sess *ManagedSession, proc processIface, backendID string, wrapper *cli.Wrapper) (outcome reattachOutcome) {
	r.ss.Update(func(tx sessTx) {
		currentSess := tx.Get(key)
		if currentSess != sess || (currentSess != nil && currentSess.isAlive()) {
			outcome = reattachReplaced
			return
		}
		// onSessionID runs its own transaction (not reentrant), so the
		// no-callback variant is used and the ID tracked directly; onTurnDone was
		// bound earlier. The TryLock-guarded variant keeps a Send() still
		// unwinding on the dead process (holding sendMu) from racing the
		// storeProcess swap; non-blocking, so the sendMu→table lock ordering
		// holds.
		if !sess.tryReattachProcessNoCallback(proc, state.SessionID) {
			outcome = reattachSendInFlight
			return
		}
		// Record backend + CLI identity so the dashboard snapshot reflects the
		// actual backend post-reconnect. Writes go through
		// atomic.Pointer[string] so the lock-free Snapshot() in ListSessions
		// remains race-free.
		if backendID != "" {
			sess.SetBackend(backendID)
		}
		if wrapper.CLIName != "" {
			sess.SetCLIName(wrapper.CLIName)
		}
		if wrapper.CLIVersion != "" {
			sess.SetCLIVersion(wrapper.CLIVersion)
		}
		if state.SpawnOverlay != nil {
			sess.setCLISessionName(state.SpawnOverlay.Name)
		}
		if state.SessionID != "" {
			r.kid.Track(state.SessionID)
			tx.SetID(state.SessionID, key)
		}
		if !sess.exempt {
			tx.AddActive(1)
		}
		// Mark store dirty so the next saveIfDirty persists the reconnected
		// backend/CLI identity and active flag; every storeGen.Add site pairs
		// with dirty = true.
		tx.MarkChanged()
	})
	return outcome
}

// StartShimReconcileLoop periodically checks for suspended sessions that have
// live shim processes and reconnects them. This covers edge cases where the
// connection to a shim drops during normal operation (e.g. temporary I/O error)
// but the shim and CLI process are still alive.
func (r *Router) StartShimReconcileLoop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		slog.Warn("start shim reconcile loop: non-positive interval, reconcile disabled",
			"interval", interval)
		return
	}
	go func() {
		// A panic inside ReconnectShimsCtx would otherwise silently kill the loop
		// and shim recovery would stop for the process lifetime. Auto-restart
		// with a short cool-down so a panicking iteration cannot hot-loop.
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("router shim-reconcile loop panic recovered",
					"panic", rec, "stack", string(debug.Stack()))
				if ctx.Err() == nil {
					time.AfterFunc(5*time.Second, func() {
						if ctx.Err() != nil {
							return
						}
						r.StartShimReconcileLoop(ctx, interval)
					})
				}
			}
		}()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				// Thread ctx so SIGTERM during a handshake aborts promptly.
				r.ReconnectShimsCtx(ctx)
			}
		}
	}()
}

// replayTaskStartedPrefix is how the claude CLI begins every task_started
// line. The replay holds up to 10000 lines, mostly progress frames and
// workflow snapshots worth ~1ms each to decode, so the walk decodes only
// lines with this prefix.
const replayTaskStartedPrefix = `{"type":"system","subtype":"task_started"`

// replayTaskPrefixes are the shim replay lines replayTaskEntries decodes:
// a task's start, its end, and the task_updated patch that may end it. Not
// task_progress: a workflow's carries its whole snapshot, costly to decode,
// and a replayed frame has no time to count as progress.
var replayTaskPrefixes = [...]string{
	replayTaskStartedPrefix,
	`{"type":"system","subtype":"task_updated"`,
	`{"type":"system","subtype":"task_notification"`,
}

// replayTaskEntries are the background-task frames of a shim replay as
// event entries without times, in replay order (bgtask.Input.Replayed).
// Only the fields the judgment reads are kept.
func replayTaskEntries(proto cli.Protocol, replays []shim.ServerMsg) []clievent.EventEntry {
	var out []clievent.EventEntry
	for _, replay := range replays {
		if replay.Type != "replay" || !slices.ContainsFunc(replayTaskPrefixes[:], func(p string) bool { return strings.HasPrefix(replay.Line, p) }) {
			continue
		}
		events, _, err := proto.ReadEvent(replay.Line)
		if err != nil {
			continue
		}
		for _, ev := range events {
			if ev.Type != "system" || ev.TaskID == "" {
				continue
			}
			e := clievent.EventEntry{TaskID: ev.TaskID, TaskType: ev.TaskType, Summary: textutil.TruncateRunes(ev.Description, 120), Status: ev.Status}
			switch ev.SubType {
			case "task_started":
				e.Type = clievent.KindTaskStart
			case "task_progress", "task_updated":
				e.Type = clievent.KindTaskProgress
				e.Summary = ""
				if ev.Patch != nil {
					e.Status = ev.Patch.Status
				}
			case "task_notification":
				e.Type = clievent.KindTaskDone
			default:
				continue
			}
			out = append(out, e)
		}
	}
	return out
}

// shimStartedAt is when state's shim started its CLI; zero when it did not
// say.
func shimStartedAt(state shim.State) time.Time {
	t, err := time.Parse(time.RFC3339, state.StartedAt)
	if err != nil {
		return time.Time{}
	}
	return t
}

// replayLinkerTasks returns the task_started events in a shim replay that the
// SubagentLinker can resolve, first occurrence per task_id, in replay order.
// Replay frames map 1:1 to a semantic event in practice; iterating keeps the
// walk resilient if a protocol fans out from one frame.
func replayLinkerTasks(proto cli.Protocol, replays []shim.ServerMsg) []clievent.Event {
	var out []clievent.Event
	seen := make(map[string]struct{})
	for _, replay := range replays {
		if replay.Type != "replay" || !strings.HasPrefix(replay.Line, replayTaskStartedPrefix) {
			continue
		}
		events, _, err := proto.ReadEvent(replay.Line)
		if err != nil {
			continue
		}
		for _, ev := range events {
			if ev.Type != "system" || ev.SubType != "task_started" ||
				ev.TaskID == "" || ev.ToolUseID == "" || cli.LinkerSkipsTaskType(ev.TaskType) {
				continue
			}
			if _, dup := seen[ev.TaskID]; dup {
				continue
			}
			seen[ev.TaskID] = struct{}{}
			out = append(out, ev)
		}
	}
	return out
}
