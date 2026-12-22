// tailerRegistry 容器侧（生命周期管理、ensureTailer、attach/detach、Shutdown）；
// agentTailer 本体见 agent_tailer.go。
package server

import (
	"log/slog"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/naozhi/naozhi/internal/session"
	"github.com/naozhi/naozhi/internal/session/agentlink"
	"github.com/naozhi/naozhi/internal/subagent"
)

// tailerRegistry is per-Hub and owns all active agentTailers. Installed via
// Hub.InitAgentTailers() once the Hub is constructed (called from server.go).
type tailerRegistry struct {
	mu     sync.RWMutex
	byTask map[tailerKey]*agentTailer
	// draining holds the closed tailers whose subscribers have not all got
	// their last events yet; count covers them too.
	draining   []*agentTailer
	count      atomic.Int32
	clientSubs map[*wsClient]map[tailerKey]struct{} // reverse index for client teardown
	// allowedRoot, when set, confines the JSONL files a tailer may read; the
	// build wires the resolved Claude projects root (HubOptions.AllowedRoot).
	allowedRoot string

	// linkers dedups OnResolve / task_done wiring across re-subscribes. Keys
	// dedup on (dynamic type, value), so a producer MUST pass one canonical
	// AgentLinker per cli.Process; a thin adapter type would double-fire
	// OnResolve. releaseLinkers nils the map so linkers can be GC'd.
	linkersMu sync.Mutex
	linkers   map[agentlink.AgentLinker]struct{}

	// One registry-level goroutine drives every tailer's pollOnce and delivery.
	// pollWG lets Shutdown block until its final iteration is over; pollWake
	// asks it for a delivery pass now.
	pollWake     chan struct{}
	pollStop     chan struct{}
	pollStopOnce sync.Once
	pollOnce     sync.Once
	pollWG       sync.WaitGroup
}

type tailerKey struct {
	key    string
	taskID string
}

// newTailerRegistry wires a registry onto a Hub.
func newTailerRegistry(allowedRoot string) *tailerRegistry {
	return &tailerRegistry{
		byTask:      make(map[tailerKey]*agentTailer),
		clientSubs:  make(map[*wsClient]map[tailerKey]struct{}),
		allowedRoot: allowedRoot,
		linkers:     make(map[agentlink.AgentLinker]struct{}),
		pollWake:    make(chan struct{}, 1),
		pollStop:    make(chan struct{}),
	}
}

// wireOnce reports whether linker still needs its callbacks installed,
// recording it so later calls say no. After releaseLinkers every call says no.
func (r *tailerRegistry) wireOnce(linker agentlink.AgentLinker) bool {
	r.linkersMu.Lock()
	defer r.linkersMu.Unlock()
	if r.linkers == nil {
		return false
	}
	if _, ok := r.linkers[linker]; ok {
		return false
	}
	r.linkers[linker] = struct{}{}
	return true
}

// releaseLinkers drops the wired set so linkers can be GC'd. Shutdown calls
// it only after every client goroutine has exited: before that, an in-flight
// subscribe would find no set and silently skip a wiring it needs.
func (r *tailerRegistry) releaseLinkers() {
	r.linkersMu.Lock()
	r.linkers = nil
	r.linkersMu.Unlock()
}

// startCentralPoller lazily launches the single pollLoop goroutine on first
// ensureTailer, so registries that never tail stay goroutine-free.
func (r *tailerRegistry) startCentralPoller() {
	r.pollOnce.Do(func() {
		r.pollWG.Add(1)
		go r.pollLoop()
	})
}

// pollLoop is the single goroutine that polls every live tailer each 200 ms
// tick and delivers what they read, with extra delivery passes while a
// subscriber is behind. Iteration is serial: pollOnce and deliverAll are
// bounded and never wait for a client, and 50 tailers per tick fit in budget.
func (r *tailerRegistry) pollLoop() {
	defer r.pollWG.Done()
	ticker := time.NewTicker(agentTailerPollInterval)
	defer ticker.Stop()
	drain := time.NewTimer(agentTailerDrainInterval)
	defer drain.Stop()
	// Scratch slice reused across passes so the snapshot is alloc-free.
	scratch := make([]*agentTailer, 0, agentTailerMax)
	for {
		select {
		case <-r.pollStop:
			return
		case <-ticker.C:
			scratch = r.snapshotTailers(scratch[:0])
			for _, t := range scratch {
				// False is an idle reap or an already closed tailer; closeTask
				// has removed it from byTask.
				t.pollOnce()
			}
		case <-r.pollWake:
		case <-drain.C:
		}
		if scratch = r.snapshotDeliveries(scratch[:0]); r.deliverAll(scratch) {
			drain.Reset(agentTailerDrainInterval)
		}
		// Drop references between passes so a closed tailer is GC-eligible
		// immediately instead of pinned by scratch.
		clear(scratch[:cap(scratch)])
	}
}

// wake asks pollLoop for a delivery pass now instead of at its next tick.
func (r *tailerRegistry) wake() {
	select {
	case r.pollWake <- struct{}{}:
	default:
	}
}

// deliverAll runs one delivery pass over tailers and reports whether another
// should follow soon. Only pollLoop calls it.
func (r *tailerRegistry) deliverAll(tailers []*agentTailer) (pending bool) {
	budget := agentTailerPassBytes
	for _, t := range tailers {
		more, finished := t.deliver(&budget)
		pending = pending || more
		if finished {
			r.release(t)
		}
	}
	return pending
}

// snapshotTailers copies the current set of live tailers into dst (truncated
// by the caller) under r.mu.RLock; pollOnce iteration then runs lock-free.
func (r *tailerRegistry) snapshotTailers(dst []*agentTailer) []*agentTailer {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, t := range r.byTask {
		dst = append(dst, t)
	}
	return dst
}

// snapshotDeliveries is snapshotTailers for a delivery pass: the draining
// tailers, which are on their way out, then the live ones someone watches.
func (r *tailerRegistry) snapshotDeliveries(dst []*agentTailer) []*agentTailer {
	r.mu.RLock()
	defer r.mu.RUnlock()
	dst = append(dst, r.draining...)
	for _, t := range r.byTask {
		if t.refCount.Load() > 0 {
			dst = append(dst, t)
		}
	}
	return dst
}

// lookup returns the live tailer for tk, or nil.
func (r *tailerRegistry) lookup(tk tailerKey) *agentTailer {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.byTask[tk]
}

// enrich overlays tailer-local aggregator metrics onto each SubagentInfo in
// snap. No-op on a nil registry (unit test harness).
//
// Precedence: the Snapshot carries what the EventLog recorded from
// parent-stream task_progress; the tailer overwrites only with a later value,
// since it tracks per-agent tool_use count and step duration at finer
// granularity. Once task_done has closed the tailer it is gone from the
// registry and the EventLog values stand; a tailer opened later on the
// settled task (a drill-in) does not override its duration.
func (r *tailerRegistry) enrich(snap *session.SessionSnapshot) {
	if r == nil || snap == nil {
		return
	}
	for i := range snap.Subagents {
		sa := &snap.Subagents[i]
		if sa.TaskID == "" {
			continue
		}
		t := r.lookup(tailerKey{snap.Key, sa.TaskID})
		if t == nil {
			continue
		}
		meta := t.MetaSnapshot()
		if meta.LastTool != "" {
			sa.LastTool = meta.LastTool
		}
		if meta.LastDetail != "" {
			sa.LastDetail = meta.LastDetail
		}
		if meta.ToolUses > sa.ToolUses {
			sa.ToolUses = meta.ToolUses
		}
		// A settled task's duration is the CLI's own figure (task_done
		// usage) and stands: a tailer opened afterwards (drill-in) must not
		// replace it with a larger transcript span (#3646).
		if meta.DurationMS > sa.DurationMS && !(subagentSettled(sa.Status) && sa.DurationMS > 0) {
			sa.DurationMS = meta.DurationMS
		}
	}
}

// subagentSettled reports whether status is past "spawned"/"running":
// task_done stores the CLI's status ("completed", "error", ...) verbatim.
func subagentSettled(status string) bool {
	return status != "" && status != "spawned" && status != "running"
}

// workflowTail is what a workflow agent's tailer needs besides its path:
// open, the board's root-anchored opener every open of its reader goes
// through, and done, which tells from the board whether the agent is over.
type workflowTail struct {
	open func() (*os.File, error)
	done func() (status string, done bool)
}

// ensureTailer is called by the Linker OnResolve callback or by an
// agent_subscribe message before the silent tailer has started. Idempotent:
// repeated calls for the same (key, taskID) return the existing tailer.
// Returns (nil, false) when the cap has been hit — caller must emit
// agent_subscribe_rejected. wf is set for a workflow agent.
func (r *tailerRegistry) ensureTailer(key, taskID, toolUseID, jsonlPath string, wf *workflowTail) (*agentTailer, bool) {
	if jsonlPath == "" {
		return nil, false
	}
	// When allowedRoot is configured, refuse jsonlPath outside it so a
	// malformed CLI event cannot make the tailer Stat/Tail an arbitrary file;
	// the verdict matches agentevents' gate, so WS and HTTP drill-in agree.
	// Empty allowedRoot means unrestricted.
	if r.allowedRoot != "" {
		if !jsonlPathUnderAllowedRoot(jsonlPath, r.allowedRoot) {
			slog.Warn("agent_tailer: jsonl path outside allowed_root rejected",
				"key", key, "task", taskID, "path", jsonlPath)
			return nil, false
		}
	}
	tk := tailerKey{key, taskID}

	r.mu.RLock()
	if t, ok := r.byTask[tk]; ok {
		r.mu.RUnlock()
		return t, true
	}
	r.mu.RUnlock()

	r.mu.Lock()
	defer r.mu.Unlock()
	if t, ok := r.byTask[tk]; ok {
		return t, true
	}
	if r.count.Load() >= agentTailerMax {
		return nil, false
	}
	reader := subagent.NewTranscriptReader(jsonlPath)
	var done func() (string, bool)
	if wf != nil {
		reader = subagent.NewTranscriptReaderFrom(jsonlPath, nil, wf.open, subagent.ReaderOpts{StripHarnessFraming: true})
		done = wf.done
	}
	t := &agentTailer{
		key:        key,
		taskID:     taskID,
		toolUseID:  toolUseID,
		reader:     reader,
		done:       done,
		reg:        r,
		subs:       make(map[*wsClient]*tailSub),
		lastActive: time.Now(),
	}
	r.byTask[tk] = t
	r.count.Add(1)
	r.startCentralPoller()
	return t, true
}

// attach subscribes a client to the tailer from the transcript's start; the
// poll goroutine delivers. Called by agent_subscribe handler after ensureTailer
// returns a live tailer. Returns false when the tailer has already closed
// (stale subscribe).
func (r *tailerRegistry) attach(tk tailerKey, c *wsClient) bool {
	r.mu.Lock()
	t, ok := r.byTask[tk]
	if ok {
		subs, found := r.clientSubs[c]
		if !found {
			subs = make(map[tailerKey]struct{})
			r.clientSubs[c] = subs
		}
		subs[tk] = struct{}{}
	}
	stale := r.drainingLocked(tk)
	r.mu.Unlock()
	if !ok {
		return false
	}
	// The task's earlier tailer may still be draining to c: its events and
	// agent_done must not mix with this subscription's.
	r.unsubscribe(c, stale)
	if t.subscribe(c) {
		r.wake()
		return true
	}
	r.mu.Lock()
	r.forgetLocked(tk, c)
	r.mu.Unlock()
	return false
}

// forgetLocked drops (tk, c) from the client index. Caller must hold r.mu.
func (r *tailerRegistry) forgetLocked(tk tailerKey, c *wsClient) {
	if subs, ok := r.clientSubs[c]; ok {
		delete(subs, tk)
		if len(subs) == 0 {
			delete(r.clientSubs, c)
		}
	}
}

// drainingLocked returns tk's closed tailers that still drain. Caller must
// hold r.mu.
func (r *tailerRegistry) drainingLocked(tk tailerKey) []*agentTailer {
	var out []*agentTailer
	for _, t := range r.draining {
		if t.key == tk.key && t.taskID == tk.taskID {
			out = append(out, t)
		}
	}
	return out
}

// unsubscribe removes c from tailers, releasing the closed ones it leaves
// with nobody to drain. Called without r.mu.
func (r *tailerRegistry) unsubscribe(c *wsClient, tailers []*agentTailer) {
	for _, t := range tailers {
		if t.unsubscribe(c) {
			r.release(t)
		}
	}
}

// detach removes a client from a specific tailer. A refCount drop to zero
// does NOT stop the tailer — it keeps running silent so parent-stream
// task_done can still fire agent_done to any rejoining subscribers.
func (r *tailerRegistry) detach(tk tailerKey, c *wsClient) {
	r.mu.Lock()
	targets := r.drainingLocked(tk)
	if t := r.byTask[tk]; t != nil {
		targets = append(targets, t)
	}
	r.forgetLocked(tk, c)
	r.mu.Unlock()
	r.unsubscribe(c, targets)
}

// detachClient removes `c` from every tailer it subscribed to. Called from
// wsClient teardown so abrupt disconnects don't leak subscriptions.
func (r *tailerRegistry) detachClient(c *wsClient) {
	r.mu.Lock()
	subs, ok := r.clientSubs[c]
	if !ok {
		r.mu.Unlock()
		return
	}
	delete(r.clientSubs, c)
	targets := slices.Clone(r.draining)
	for k := range subs {
		if t, ok := r.byTask[k]; ok {
			targets = append(targets, t)
		}
	}
	r.mu.Unlock()
	r.unsubscribe(c, targets)
}

// closeTask ends the tailer for (key, taskID): no one can attach to it any
// more, and each remaining subscriber gets agent_done after its last event.
// Called by the Linker's task_done forwarder, by a settled workflow agent or
// by the idle sweep path. Status: "completed"|"error"|"stopped".
func (r *tailerRegistry) closeTask(key, taskID, status string) {
	tk := tailerKey{key, taskID}
	r.mu.Lock()
	t, ok := r.byTask[tk]
	if ok {
		delete(r.byTask, tk)
		r.draining = append(r.draining, t)
	}
	r.mu.Unlock()
	if !ok {
		return
	}
	if t.finalize(status) {
		r.release(t)
		return
	}
	r.wake()
}

// release ends a closed tailer and gives its slot back; a second call is a
// no-op.
func (r *tailerRegistry) release(t *agentTailer) {
	r.mu.Lock()
	if i := slices.Index(r.draining, t); i >= 0 {
		r.draining = slices.Delete(r.draining, i, i+1)
		r.count.Add(-1)
	}
	r.mu.Unlock()
	t.release()
}

// Shutdown stops every tailer the registry owns, dropping whatever its
// subscribers had left to read. Called by Hub.Shutdown, which has closed their
// connections. Blocks until pollLoop has returned so Hub teardown cannot race
// its final iteration.
func (r *tailerRegistry) Shutdown() {
	r.stopCentralPoller()
	r.pollWG.Wait()
	r.mu.Lock()
	tailers := r.draining
	r.draining = nil
	for _, t := range r.byTask {
		tailers = append(tailers, t)
	}
	clear(r.byTask)
	clear(r.clientSubs)
	r.count.Store(0)
	r.mu.Unlock()
	for _, t := range tailers {
		t.release()
	}
}

// stopCentralPoller signals the central pollLoop goroutine to exit. Safe to
// call multiple times and when pollLoop was never started.
func (r *tailerRegistry) stopCentralPoller() {
	r.pollStopOnce.Do(func() {
		close(r.pollStop)
	})
}
