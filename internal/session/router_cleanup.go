// Package session router cleanup, periodic loops, and shutdown.
//
// This file holds session lifecycle teardown: Remove (per-key delete +
// event-log drop + attachment tracker clear, ordered against a same-key
// re-create in history_retire.go), Cleanup (TTL-based pruning), the
// StartCleanupLoop ticker, periodic saveIfDirty, and graceful Shutdown.
package session

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/naozhi/naozhi/internal/cli"
	"github.com/naozhi/naozhi/internal/eventlog/persist"
	"github.com/naozhi/naozhi/internal/monitor/beat"
	"github.com/naozhi/naozhi/internal/osutil"
)

// removeSnapshot captures everything finishRemoveCleanup needs from a session,
// taken in the transaction that unregisters it, so the teardown that follows
// (possibly a detached RemoveAsync goroutine) never reads the removed
// session's state again: the table only answers whether key is back.
// retiring reports that the transaction raised key's retire barrier.
type removeSnapshot struct {
	proc             processIface
	workspace        string
	retiredSessionID string
	retiring         bool
	// keepHistory leaves the event log and attachment refs in place: an
	// Archive, whose key is resumed later with its transcript.
	keepHistory bool
	// chainIDs and lastPrompt are what a resume of an archived key needs.
	chainIDs   []string
	lastPrompt string
	// closing reports that the transaction marked key closing
	// (shim_closing.go); finishRemoveCleanup clears it.
	closing bool
}

// unregisterAndSnapshot runs the fast, transactional half of a session
// removal: unregister from the session table and all secondary indexes,
// finalise active-count and dirty/version bookkeeping, hand back a value
// snapshot. Returns ok=false when the key is absent — lookup and delete are
// one transaction, so two concurrent Remove/RemoveAsync calls cannot both
// capture a non-nil proc. The same transaction raises key's retire barrier,
// which finishRemoveCleanup lowers once the event log is dropped.
func (r *Router) unregisterAndSnapshot(key string, keepHistory bool) (snap removeSnapshot, ok bool) {
	r.ss.Update(func(tx sessTx) {
		var s *ManagedSession
		if s, ok = tx.Lookup(key); !ok {
			return
		}
		proc := s.loadProcess()
		wasActive := !s.exempt && proc != nil && proc.Alive()
		// Snapshot workspace and session UUID BEFORE unregister: afterwards the
		// session is gone from the session table, and OnSessionRemoved needs the
		// root while notifyKeyRetired needs the UUID to stamp retired_at.
		snap = removeSnapshot{proc: proc, workspace: s.Workspace(), retiredSessionID: s.SessionID(),
			retiring: r.hist.beginRetire(key, s), keepHistory: keepHistory}
		if proc != nil && proc.Alive() {
			r.closing.begin(key)
			snap.closing = true
		}
		if keepHistory {
			snap.chainIDs = s.SnapshotChainIDs()
			snap.lastPrompt = loadAtomicString(&s.lastPrompt)
		}
		r.unregisterSession(tx, key, s, false)
		if wasActive {
			if tx.AddActive(-1) < 0 {
				tx.SetActive(0)
			}
		}
		tx.MarkChanged()
	})
	return snap, ok
}

// notifyKeyRetired tells the observer key has left the table. Call outside
// the table lock. The process teardown runs after it, so a panicking consumer
// is recovered and counted here rather than leaking the process.
func (r *Router) notifyKeyRetired(key, sessionID string) {
	if r.observer == nil {
		return
	}
	defer func() {
		if rec := recover(); rec != nil {
			slog.Error("session retire: KeyRetired consumer panicked",
				"key", key, "panic", rec, "stack", string(debug.Stack()))
		}
	}()
	r.observer.KeyRetired(key, sessionID)
}

// finishRemoveCleanup runs the slow half of a session removal, outside any
// transaction: drop the event log and attachment refs, close the process,
// wait for its shim socket to disappear, free the run-history ring unless a
// same-key session is back, notify the change. Reads the removed session only
// through `snap`, so it is safe in a detached goroutine (the session is
// already gone from every map). Worst case ~15s.
func (r *Router) finishRemoveCleanup(key string, snap removeSnapshot) {
	// Before Close: a same-key session admitted from here on waits for the
	// drop to bind its sink, so the log holds only its own entries.
	r.hist.retireKeyHistory(key, snap)
	proc := snap.proc
	if proc != nil && proc.Alive() {
		proc.Close()
		// A dashboard close is often followed by an immediate same-key
		// re-create; wait for the shim socket so the next GetOrCreate does not
		// hit the "refusing to clobber" guard. Deliberately do NOT set
		// shim-stuck flag: Remove is terminal and unregisterSession already
		// cleared it; re-inserting leaks an entry per one-shot key (#2261).
		if !waitSocketGoneForKey(key) {
			slog.Warn("shim socket still bound after Remove wait — terminal removal, not flagging key (Remove never reuses the key)",
				"key", key)
		}
	}
	if snap.closing {
		r.closing.end(key)
	}
	// A same-key session admitted during the teardown owns the key's
	// run-history ring and its per-owner lock: freeing them under a live
	// Append/Recent would let the next caller take a second lock. Otherwise
	// free the resident ring (on-disk records stay) so the map stays bounded.
	// A spawn in flight counts: it may have written its settings file already.
	var recreated bool
	r.ss.View(func(v sessView) {
		if _, recreated = v.Lookup(key); !recreated {
			_, recreated = v.Ext().SpawnInFlight(key)
		}
	})
	if recreated {
		slog.Info("session re-created during remove teardown; keeping its run-history ring",
			"key", key)
	} else {
		r.runs.Invalidate(key)
		r.removeSessionSettings(key)
	}
	// Wake a Shutdown waiting on this session running: it has left the
	// table, so the wait predicate may now pass.
	r.ss.Update(func(tx sessTx) { tx.Broadcast() })

	if snap.keepHistory {
		logSessionLifecycle("archived", key)
	} else {
		logSessionLifecycle("removed", key)
	}
	r.notifyChange()
}

// removeSessionSettings deletes key's per-session settings file. A spawn
// writes it afresh whenever it needs one, so nothing is lost once the
// process is gone, and leaving it would keep one file per session ever
// removed.
func (r *Router) removeSessionSettings(key string) {
	if r.spawn.sessionSettingsDir == "" {
		return
	}
	path := filepath.Join(r.spawn.sessionSettingsDir, persist.KeyHash(key)+".json")
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("remove session settings file", "key", key, "err", err)
	}
}

// Remove removes a session from the router and kills its process, blocking
// until the full teardown completes (Shutdown, Cleanup, synchronous tests).
// Dashboard deletes use RemoveAsync to avoid holding the handler ~15s.
func (r *Router) Remove(key string) bool {
	snap, ok := r.unregisterAndSnapshot(key, false)
	if !ok {
		return false
	}
	// Retire as the key leaves the table, not after the slow teardown: a
	// same-key session admitted meanwhile must keep its message queue.
	r.notifyKeyRetired(key, snap.retiredSessionID)
	r.finishRemoveCleanup(key, snap)
	return true
}

// RemoveAsync removes a session from the router immediately (transactional
// unregister) and runs the slow teardown in a detached goroutine. Returns true
// the instant the session is gone from the session table.
//
// The teardown goroutine is intentionally NOT tracked by Shutdown (see its
// single-shot + bounded-leak contract); each self-terminates in ≤15s. removeWg
// exists ONLY so tests can wait for the teardown before asserting.
func (r *Router) RemoveAsync(key string) bool {
	snap, ok := r.unregisterAndSnapshot(key, false)
	if !ok {
		return false
	}
	r.notifyKeyRetired(key, snap.retiredSessionID) // before teardown, as Remove
	r.removes.Add(1)
	go func() {
		defer r.removes.Done()
		// HandleDelete has already returned 200, so a panic in the teardown
		// chain has no caller to recover it. Swallow + count it.
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("async session remove: teardown panicked",
					"key", key, "panic", rec, "stack", string(debug.Stack()))
			}
		}()
		r.finishRemoveCleanup(key, snap)
	}()
	return true
}

// ArchivedSession is what Archive took out of the table: enough to put the
// session back with RegisterForResume and resume it.
type ArchivedSession struct {
	SessionID  string
	Workspace  string
	LastPrompt string
	// ChainIDs are the session IDs the conversation went through, oldest
	// first (the transcripts its worktrees are read from).
	ChainIDs []string
}

// Archive takes key out of the table and closes its process, as Remove
// does, but keeps its event log and attachment references: the session is
// put away (the history popover lists it) to be resumed later under the same
// key, its transcript whole (planner/reap). Blocks for the teardown, as
// Remove. False when key is absent.
func (r *Router) Archive(key string) (ArchivedSession, bool) {
	snap, ok := r.unregisterAndSnapshot(key, true)
	if !ok {
		return ArchivedSession{}, false
	}
	r.notifyKeyRetired(key, snap.retiredSessionID)
	r.finishRemoveCleanup(key, snap)
	return ArchivedSession{SessionID: snap.retiredSessionID, Workspace: snap.workspace,
		LastPrompt: snap.lastPrompt, ChainIDs: snap.chainIDs}, true
}

// StopSession closes key's CLI process and keeps the session, dead: its
// history stays and the next message resumes it. Unlike an interrupt it also
// ends what the CLI runs in the background (a Bash run_in_background, whose
// completion would otherwise start a turn). False when key has no live
// process. Its death reason says it was stopped, not that it failed, also
// for a turn the close cuts short (mapSendError keeps it). The close runs
// outside the lock and the count is recounted, as in evictOldest; the
// bounded socket wait keeps a resume right after off the shim's "refusing
// to clobber" guard, as in ReleaseIdleProcess.
func (r *Router) StopSession(key string) bool {
	stopped := false
	r.ss.Update(func(tx sessTx) {
		s := tx.Get(key)
		if s == nil || !s.isAlive() {
			return
		}
		storeAtomicString(&s.deathReason, DeathReasonStopped)
		r.closing.begin(key)
		tx.Unlocked(s.loadProcess().Close)
		tx.Broadcast()
		r.countActive(tx)
		tx.MarkChanged()
		stopped = true
	})
	if stopped {
		if !waitSocketGoneForKey(key) {
			slog.Warn("session stop: shim socket still bound after close; the next spawn may be refused", "key", key)
		}
		r.closing.end(key)
		logSessionLifecycle("stopped", key)
		r.notifyChange()
	}
	return stopped
}

// dropEventLogForKey removes a session's persisted event log files (.log +
// .idx) so a future session reusing the key starts empty; best-effort, a
// failed drop only leaves stale bytes. Safe with no persister or
// never-written keys. The timeout ctx derives from h.ctx so an in-flight
// Shutdown cancels DropKey at the next syscall boundary instead of blocking
// Remove for the full 2s; h.ctx is nil only in tests that bypass NewRouter,
// which fall back to Background.
func (h *HistoryIO) dropEventLogForKey(key string) {
	if h.persister == nil {
		return
	}
	parent := h.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	if err := h.persister.DropKey(ctx, key); err != nil {
		slog.Warn("event log drop failed", "key", key, "err", err)
	}
}

// clearAttachmentTrackerRefs runs the tracker's OnSessionRemoved sweep so every
// .meta file under `workspace` loses this session's keyhash. Safe with no
// tracker or empty workspace. The short timeout keeps a slow FS from wedging
// Router.Remove (a failure only delays GC by a generation) and is parented on
// h.ctx so Shutdown cancels the walk; tests fall back to Background.
func (h *HistoryIO) clearAttachmentTrackerRefs(key, workspace string) {
	if h.tracker == nil || workspace == "" {
		return
	}
	parent := h.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	if err := h.tracker.OnSessionRemoved(ctx, persist.KeyHash(key), workspace); err != nil {
		slog.Warn("attachment tracker clear failed",
			"key", key, "workspace", workspace, "err", err)
	}
}

// Cleanup closes sessions idle beyond TTL.
// The first pass is a read-only View; PID syscalls and process.Alive checks
// run outside any transaction so they do not block message processing.
// Mutations (prune, activeCount recount) run in one Update.
func (r *Router) Cleanup() {
	type expiredEntry struct {
		s      *ManagedSession
		key    string
		proc   processIface
		reason string // deathReason to stamp; written only after kill re-verify
		// lastActive is pass 1's reading; a later one means a message came in
		// since, so the idle close must leave the process to its turn.
		lastActive time.Time
	}

	now := time.Now()

	// ── Pass 1: snapshot candidate sessions in a View ──────────────
	type cand struct {
		key        string
		s          *ManagedSession
		proc       processIface
		lastActive time.Time
		// state is captured once in the View so pass-2 avoids re-taking
		// proc.mu.RLock while the hot Send path holds proc.mu.Lock. Staleness
		// is acceptable: Running→Ready just defers stuckKill to the next tick,
		// and death makes Alive() false anyway via the channel-close fast path.
		state cli.ProcessState
	}
	var candidates []cand
	// Collect prune candidates in this same pass so the prune transaction is
	// O(expired) instead of ranging the whole map (#1607).
	var pruneCandidates []string
	r.ss.View(func(v sessView) {
		for key, s := range v.All() {
			if s.exempt {
				continue // planner sessions are never expired/pruned by TTL
			}
			if r.shouldPrune(s, now) {
				pruneCandidates = append(pruneCandidates, key)
			}
			proc := s.loadProcess()
			if proc == nil {
				continue
			}
			candidates = append(candidates, cand{key, s, proc, s.LastActive(), proc.State()})
		}
	})
	ttl := r.ttl

	// ── Pass 2: classify outside any transaction (may perform PID syscalls) ─
	var expired []expiredEntry
	var stuckKill []expiredEntry
	for _, c := range candidates {
		// Alive() (lock-free select on `done`) is the authoritative liveness
		// gate, so a proc that died between pass-1 and pass-2 is still classified correctly.
		if !c.proc.Alive() {
			continue
		}
		running := c.state == cli.StateRunning

		// Effective activity = max(session.lastActive, process.LastEventAt):
		// lastActive follows the events only a minute's step at a time.
		effective := c.lastActive
		if le := c.proc.LastEventAt(); le.After(effective) {
			effective = le
		}
		// A reattached shim keeps the stored lastActive and replays its
		// events without stamping LastEventAt, so the attach time is the
		// floor: a restart must not reap the sessions it just took back.
		if p, ok := c.proc.(interface{ StartedAt() time.Time }); ok && p.StartedAt().After(effective) {
			effective = p.StartedAt()
		}

		// Stuck running: watchdog failed, reclaim slot. Twice the key's own
		// budget, so a task: session's long turn is not read as stuck.
		if running {
			totalTimeout := r.spawn.totalTimeoutFor(c.key)
			if totalTimeout <= 0 {
				totalTimeout = cli.DefaultTotalTimeout
			}
			stuckThreshold := 2 * totalTimeout
			if age := now.Sub(effective); age > stuckThreshold {
				slog.Warn("stuck running session detected, force killing",
					"key", c.key, "running_for", age, "threshold", stuckThreshold)
				stuckKill = append(stuckKill, expiredEntry{c.s, c.key, c.proc, "stuck_running", c.lastActive})
			}
			continue
		}

		// PID liveness: shim alive but CLI PID is gone.
		if pid := c.proc.PID(); pid > 0 && !osutil.PidAlive(pid) {
			slog.Warn("CLI process gone but session still alive, force killing",
				"key", c.key, "pid", pid)
			stuckKill = append(stuckKill, expiredEntry{c.s, c.key, c.proc, "pid_gone", c.lastActive})
			continue
		}

		// A workflow's frames are activity too, and a running one keeps
		// its CLI (workflowPinned) however long the parent idles.
		if obs := time.UnixMilli(c.s.WorkflowBoard().LastObservedAt()); obs.After(effective) {
			effective = obs
		}
		// Normal idle TTL expiry. Background tasks still running (a Bash
		// run_in_background, a Monitor) die with the CLI, so they keep it
		// like a running workflow does.
		if now.Sub(effective) > ttl && !c.s.workflowPinned(now) && !r.backgroundOpen(c.s) {
			logSessionLifecycle("expired", c.key, "idle", now.Sub(effective))
			// Carry the reason and stamp it only after the close-loop re-verify;
			// stamping here would corrupt the deathReason of a replacement
			// session spawned between this snapshot and the close loop.
			expired = append(expired, expiredEntry{c.s, c.key, c.proc, DeathReasonIdleTimeout, c.lastActive})
		}
	}

	closedCount := 0
	for _, e := range stuckKill {
		// Re-verify the session still holds the proc we classified: pass-2 ran
		// outside any transaction, so a concurrent spawn or reset may have
		// replaced s.process. Killing the captured proc would target an orphaned
		// shim conn and stamp a bogus deathReason on the fresh session.
		if cur := e.s.loadProcess(); cur != nil && cur != e.proc {
			continue
		}
		// Stamp deathReason only after re-verify confirms this proc is still live.
		if e.reason != "" {
			storeAtomicString(&e.s.deathReason, e.reason)
		}
		e.proc.Kill()
		closedCount++
	}
	// TTL-expired sessions are never re-spawned for the same key by this
	// function, so waitSocketGoneForKey is unnecessary here.
	for _, e := range expired {
		// Same re-verify as stuckKill: skip when the session has moved on so we
		// neither close the replacement's live proc nor stamp idle_timeout on it.
		if cur := e.s.loadProcess(); cur != nil && cur != e.proc {
			continue
		}
		// A message may have reached the session since pass 1 (GetOrCreate's
		// lock-free fast path, then Send): closing now would fail that turn.
		// Same guard as ReleaseIdleProcess; sendMu held across the close so a
		// Send cannot start between the check and it.
		if !e.s.sendMu.TryLock() {
			continue
		}
		if e.s.turnOutstanding(e.proc) || e.s.LastActive().After(e.lastActive) {
			e.s.sendMu.Unlock()
			continue
		}
		// Stamp deathReason only after re-verify (mirrors stuckKill).
		if e.reason != "" {
			storeAtomicString(&e.s.deathReason, e.reason)
		}
		e.proc.Close()
		e.s.sendMu.Unlock()
		closedCount++
	}

	var pruned int
	var listedRunPruned bool // a pruned run was on a listed entry
	var snap saveSnapshot
	r.ss.Update(func(tx sessTx) {
		// Broadcast in the same transaction as the prune so Shutdown's wait
		// predicate (IsRunning check) cannot re-evaluate between Close() and
		// Broadcast.
		tx.Broadcast()
		// Prune only the candidates snapshotted in pass-1 (#1607), re-checked
		// here: process/lastActive may have changed (respawn, fresh Send) since
		// the snapshot, and such a candidate must NOT be removed.
		for _, key := range pruneCandidates {
			s, ok := tx.Lookup(key)
			if !ok || s.exempt {
				continue // already gone, or became exempt — skip
			}
			if !r.shouldPrune(s, now) {
				continue // state changed since the pass-1 snapshot; leave it
			}
			// Terminal removal: also frees the backend override.
			r.unregisterSession(tx, key, s, false)
			pruned++
		}
		// The run of a key that is never retried outlives any cooldown.
		for _, key := range tx.Ext().spawns.PruneStartupFailures(now.Add(-2 * startupCooldownMax)) {
			if tx.Get(key) != nil {
				listedRunPruned = true
			}
		}
		if listedRunPruned {
			tx.BumpGen()
		}
		// Recompute the alive total; skip the O(N) walk when nothing changed.
		var aliveTotal int64
		if closedCount > 0 || pruned > 0 {
			aliveTotal = countAlive(tx.View)
		} else {
			aliveTotal = tx.Active()
		}
		tx.SetActive(aliveTotal)
		// Skip the save if nothing changed since the last Cleanup cycle.
		if closedCount > 0 || pruned > 0 {
			tx.MarkChanged()
		}
		snap = r.dirtySaveSnapshot(tx.View)
	})

	// Known IDs live off the table lock. ClaimSave stamps savedAt so a concurrent
	// saveIfDirty tick skips the redundant work (an I/O budget gate, not a
	// file-level race guard: tmp files are unique per WriteFileAtomic call).
	knownIDsCopy, snapshotKnownIDsGen, knownIDsDue := r.kid.ClaimSave(now, knownIDsSaveInterval)

	// Periodic save outside any transaction to reduce crash-recovery data loss.
	r.saveDirty(snap)
	if knownIDsDue {
		if err := saveKnownIDsBytes(snap.storePath, knownIDsCopy); err != nil {
			logStoreSaveFailure("periodic known IDs save failed", err)
			r.kid.ResetSaveThrottle()
		} else {
			r.kid.MarkSavedIfUnchanged(snapshotKnownIDsGen)
		}
	}

	if len(expired) > 0 || len(stuckKill) > 0 || pruned > 0 || listedRunPruned {
		r.notifyChange()
	}
}

// saveSnapshot is the dirty state a periodic save writes, in the smallest
// shape the save path needs: a []*ManagedSession rather than a map copy
// (#1606) and the ws-overrides map, each nil when that store is clean, plus
// the generations that tell saveDirty whether a mutation raced the write.
type saveSnapshot struct {
	storePath   string
	sessions    []*ManagedSession
	wsOverrides map[string]string
	gen         uint64
	wsGen       uint64
}

// dirtySaveSnapshot takes a saveSnapshot of the dirty stores.
func (r *Router) dirtySaveSnapshot(v sessView) saveSnapshot {
	snap := saveSnapshot{storePath: r.storePath, gen: v.Gen(), wsGen: v.Ext().WorkspacesGen()}
	if v.Dirty() {
		snap.sessions = make([]*ManagedSession, 0, v.Len())
		for _, s := range v.All() {
			snap.sessions = append(snap.sessions, s)
		}
	}
	if v.Ext().WorkspacesDirty() {
		snap.wsOverrides = v.Ext().WorkspacesSnapshot()
	}
	return snap
}

// awaitingID reports a live session whose CLI has not told its ID yet: a save
// leaves it out, and the ID's arrival marks nothing.
func awaitingID(s *ManagedSession) bool {
	proc := s.loadProcess()
	return proc != nil && proc.Alive() && s.getSessionID() == "" && proc.SessionID() == ""
}

// saveDirty writes snap outside any transaction and clears each dirty flag
// only when no mutation happened since the snapshot. The session store also
// stays dirty while a live session awaits its ID, so the tick after the ID
// arrives stores it, its first turn still running or not.
func (r *Router) saveDirty(snap saveSnapshot) {
	if snap.sessions != nil {
		// Asked before the save: an ID arriving during it may have missed it.
		awaiting := slices.ContainsFunc(snap.sessions, awaitingID)
		if err := saveStore(snap.storePath, snap.sessions); err != nil {
			logStoreSaveFailure("periodic session save failed", err)
		} else {
			r.ss.Update(func(tx sessTx) {
				if tx.Gen() == snap.gen && !awaiting {
					tx.SetDirty(false)
				}
			})
		}
	}
	if snap.wsOverrides != nil {
		if err := saveWorkspaceOverrides(snap.storePath, snap.wsOverrides); err != nil {
			logStoreSaveFailure("periodic workspace overrides save failed", err)
		} else {
			r.ss.Update(func(tx sessTx) { tx.Ext().workspaces.MarkSavedIfUnchanged(snap.wsGen) })
		}
	}
}

// shouldPrune returns true if a non-exempt session should be removed from the map.
// It reads only the session, so it runs in a View or an Update alike.
//
// Product policy (#2278): a session that owns a Claude SessionID (a resumable
// JSONL on disk) is NEVER auto-pruned — it stays until the user closes it
// (dashboard delete → Remove, or /new → Reset). Only orphans that never held
// a conversation are reaped by TTL: nil-process stubs and dead-but-attached
// processes without a SessionID. The idle TTL still reclaims the CLI *process*.
func (r *Router) shouldPrune(s *ManagedSession, now time.Time) bool {
	if now.Sub(s.LastActive()) <= r.pruneTTL {
		return false
	}
	// A real, resumable conversation: keep it until the user closes it.
	if s.getSessionID() != "" {
		return false
	}
	proc := s.loadProcess()
	if proc == nil {
		return true // nil-process stub that never got a SessionID
	}
	return !proc.Alive() // exited process past pruneTTL, no SessionID
}

// saveTickInterval is the cleanup loop's save and workflow sweep cadence;
// tests shorten it.
var saveTickInterval = sessionSaveInterval

// cleanupLoopMaxRestarts caps panic-resurrections of the cleanup loop so a bug
// that panics every tick fails loudly and stops instead of spinning forever.
const cleanupLoopMaxRestarts = 10

// cleanupLoopBeat is the cleanup loop's heartbeat name on /health.
const cleanupLoopBeat = "session_cleanup"

// StartCleanupLoop runs Cleanup periodically and saves dirty session state
// on a shorter interval to reduce data loss on crash. The loop beats on beats
// (nil = no heartbeat) every iteration; once it gives up after repeated
// panics the beats stop and /health reports it stale.
func (r *Router) StartCleanupLoop(ctx context.Context, interval time.Duration, beats *beat.Registry) {
	// time.NewTicker(d) panics for d<=0; the recovery defer would re-schedule
	// and re-panic on the same call, so reject the misconfiguration up front.
	if interval <= 0 {
		slog.Warn("start cleanup loop: non-positive interval, cleanup disabled",
			"interval", interval)
		return
	}
	hb := beats.Register(cleanupLoopBeat, min(interval, saveTickInterval))
	r.startCleanupLoop(ctx, interval, hb, 0)
}

// startCleanupLoop is the panic-restart-aware variant; attempt counts restarts
// so far and the panic handler bails out at cleanupLoopMaxRestarts.
func (r *Router) startCleanupLoop(ctx context.Context, interval time.Duration, hb *beat.Beat, attempt int) {
	saveEvery := saveTickInterval
	go func() {
		// A panic inside Cleanup or saveIfDirty would silently kill the loop,
		// letting sessions accumulate past TTL and losing the periodic flush.
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("router cleanup loop panic recovered",
					"panic", rec, "stack", string(debug.Stack()),
					"attempt", attempt, "max_restarts", cleanupLoopMaxRestarts)
				// Do not resurrect after Shutdown. The 5s backoff stops a
				// panic-every-tick bug piling up goroutines; the attempt cap
				// stops the chain spinning — past it, TTL/save coverage degrades
				// and operators restart the process.
				if ctx.Err() != nil {
					return
				}
				if attempt+1 >= cleanupLoopMaxRestarts {
					slog.Error("router cleanup loop exceeded max restarts, giving up",
						"attempts", attempt+1,
						"impact", "TTL pruning and saveIfDirty paused; restart naozhi to recover")
					return
				}
				time.AfterFunc(5*time.Second, func() {
					if ctx.Err() != nil {
						return
					}
					r.startCleanupLoop(ctx, interval, hb, attempt+1)
				})
			}
		}()
		cleanupTicker := time.NewTicker(interval)
		defer cleanupTicker.Stop()
		// Save dirty state on sessionSaveInterval to reduce crash-recovery
		// data loss from ~TTL/2 to one window.
		saveTicker := time.NewTicker(saveEvery)
		defer saveTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-cleanupTicker.C:
				r.Cleanup()
			case <-saveTicker.C:
				r.saveIfDirty()
				sweepWorkflowBoards(r.ss, time.Now())
			}
			hb.Beat()
		}
	}()
}

// saveIfDirty saves the session store if any mutations have occurred since the last save.
// Also persists knownIDs on the same throttle as Cleanup so crashes between
// Cleanup ticks do not discard newly discovered session IDs.
func (r *Router) saveIfDirty() {
	// The snapshot phase only READS state and dirty flags, so it is a View
	// and hot GetOrCreate / Send paths proceed concurrently (#1535).
	var snap saveSnapshot
	r.ss.View(func(v sessView) { snap = r.dirtySaveSnapshot(v) })

	// Known IDs live off the table lock. ClaimSave checks the throttle and stamps
	// savedAt in one critical section, so two ticks cannot both claim the
	// same save window and double-write the file.
	knownIDsCopy, snapshotKnownIDsGen, knownIDsDue := r.kid.ClaimSave(time.Now(), knownIDsSaveInterval)

	r.saveDirty(snap)
	if knownIDsDue {
		if err := saveKnownIDsBytes(snap.storePath, knownIDsCopy); err != nil {
			logStoreSaveFailure("periodic known IDs save failed", err)
			r.kid.ResetSaveThrottle()
		} else {
			r.kid.MarkSavedIfUnchanged(snapshotKnownIDsGen)
		}
	}
}

// Shutdown gracefully closes all sessions, waiting for running ones to complete.
// Idempotent: subsequent calls return immediately after the first completes.
//
// CONTRACT: Shutdown assumes the naozhi process terminates shortly after it
// returns. Two watcher goroutines (the wg.Wait() wrapper in HistoryIO.waitTasks and
// the shim reconcile ticker in Scheduler.Stop) may outlive Shutdown when
// blocked on hung I/O, relying on OS teardown; a reusable Router would leak one
// per cycle. TestShutdown_SingleShotContract enforces that `shutdownOnce` stays
// in place so any attempt to make Shutdown reversible trips CI.
func (r *Router) Shutdown() {
	r.shutdownOnce.Do(r.shutdown)
}

// shutdownTurnWait bounds shutdown's wait for running turns. launchd and the
// systemd unit allow 5s from SIGTERM to SIGKILL, and the store save and the
// shims' Detach come after the wait.
const shutdownTurnWait = 2 * time.Second

// detacher is a process held by a shim: Detach lets go of it and its CLI
// keeps running for the next start to reattach.
type detacher interface{ Detach() }

func detachable(p processIface) bool {
	_, ok := p.(detacher)
	return ok
}

func (r *Router) shutdown() {
	// Cancel the history ctx so in-flight LoadHistory*Ctx calls abort instead
	// of blocking on slow reads; the bounded wait below is the hard deadline.
	// cancelTasks is atomic vs the "check Err() then Add(1)" pair in
	// runHistoryTask / loadResumeHistoryOnSpawn, so the wait never races a late Add (#2186).
	r.hist.cancelTasks()

	// Wait for history-loading goroutines, but not forever if FS I/O is hung;
	// a leaked goroutine on timeout is bounded by the single-shot contract above.
	if !r.hist.waitTasks(5 * time.Second) {
		slog.Warn("shutdown: history loading timed out after 5s, proceeding")
	}
	// Deadline timer: broadcast to unblock the wait on timeout. The broadcast
	// is a transaction so it cannot slip between the wait predicate below and
	// the wait itself and be lost (same contract as NotifyIdle).
	timer := time.AfterFunc(shutdownTurnWait, func() {
		r.ss.Update(func(tx sessTx) { tx.Broadcast() })
	})
	defer timer.Stop()

	var (
		sessionsCopy []*ManagedSession
		wsOverrides  map[string]string
		procs        []processIface
	)
	storePath := r.storePath
	r.ss.Update(func(tx sessTx) {
		// Wait for the running turns that would die with naozhi (up to
		// shutdownTurnWait). A shim-held CLI keeps running across the
		// restart and its turn finishes on the reattached process, so
		// waiting for it would only spend the service manager's stop budget.
		deadline := time.Now().Add(shutdownTurnWait)
		for {
			running := false
			for _, s := range tx.All() {
				if p := s.loadProcess(); p != nil && p.IsRunning() && !detachable(p) {
					running = true
					break
				}
			}
			if !running || time.Now().After(deadline) {
				break
			}
			tx.Wait()
		}

		// Publish the stopped gate in the same transaction as the snapshot
		// (#1822): reserveSpawn checks r.stopped in its own transaction, so a
		// concurrent spawn either completed (and is in the snapshot) or gets
		// ErrRouterStopped. Do NOT move this out of the transaction.
		r.stopped.Store(true)

		// Snapshot sessions for saving outside the transaction, as a value
		// slice: saveStore only iterates values, so no map copy is needed.
		sessionsCopy = make([]*ManagedSession, 0, tx.Len())
		for _, v := range tx.All() {
			sessionsCopy = append(sessionsCopy, v)
		}
		wsOverrides = tx.Ext().workspaces.Snapshot()

		// Collect processes to close; they are closed concurrently afterwards.
		for key, s := range tx.All() {
			if p := s.loadProcess(); p != nil && p.Alive() {
				slog.Info("shutting down session", "key", key)
				procs = append(procs, p)
			}
		}
	})

	// The CLIs outlive the save (Detach below), so a reading booked after it
	// would be booked again on the reattached CLI's next result, which
	// differences against the saved baseline.
	if !r.runs.cost.freeze(costFreezeDrain) {
		slog.Warn("shutdown: cost bookings still running at the store save; their readings may be booked again after restart")
	}

	// Known IDs live off the table lock; the final save is unthrottled.
	knownIDsCopy := r.kid.MarshalSnapshot()

	// Save session state outside the transaction (no JSON marshal or file I/O
	// under the table lock).
	// disk_full lets monitoring page on ENOSPC separately; each error chain is
	// walked once since the three saves are independent.
	if err := saveStore(storePath, sessionsCopy); err != nil {
		slog.Error("save session store on shutdown", "err", err, "disk_full", osutil.IsDiskFull(err))
	}
	if err := saveKnownIDsBytes(storePath, knownIDsCopy); err != nil {
		slog.Error("save known session IDs on shutdown", "err", err, "disk_full", osutil.IsDiskFull(err))
	}
	if err := saveWorkspaceOverrides(storePath, wsOverrides); err != nil {
		slog.Error("save workspace overrides on shutdown", "err", err, "disk_full", osutil.IsDiskFull(err))
	}

	// Detach shim processes (keep them alive for reconnect after restart)
	// instead of Close (which would kill the CLI).
	var wg sync.WaitGroup
	for _, proc := range procs {
		wg.Add(1)
		go func(p processIface) {
			defer wg.Done()
			// Shutdown is last in the graceful-stop sequence, so a panic inside
			// Detach/Close would bring down the process and skip remaining
			// cleanup in main. Swallow so naozhi still exits cleanly.
			defer func() {
				if r := recover(); r != nil {
					slog.Error("session shutdown: detach panicked",
						"panic", r, "stack", string(debug.Stack()))
				}
			}()
			if dp, ok := p.(detacher); ok {
				dp.Detach()
			} else {
				p.Close()
			}
		}(proc)
	}
	wg.Wait()

	// Flush & stop the event-log persister last so batches still in the
	// in-channel reach disk.
	r.hist.stopPersister()

	// Stop the attachment tracker AFTER the persister so no OnPersistedEntry
	// bumps arrive during its drain (a bump after Stop would silently drop).
	r.hist.stopAttachmentTracker()

	// Flush the session-run-history write worker so records from the final
	// turns reach disk, and the cost ledger's day-file worker (fsyncs its
	// tail). Both block on their bounded queues draining; RunLedger.Close is
	// a no-op where either half is disabled.
	r.runs.Close()
}
