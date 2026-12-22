package cli

// process_event_query.go — read-only ring.EventLog accessors, Linker lifecycle and
// InjectHistory seeding (so dashboard drill-in survives a naozhi restart).

import (
	"time"

	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/eventlog/ring"
	"github.com/naozhi/naozhi/internal/subagent"
	"github.com/naozhi/naozhi/internal/textutil"
)

// InjectHistory pre-populates the event log with historical entries and seeds
// the subagent.Linker so dashboard team-agent rows resume the task_id → jsonl
// mapping from a previous process lifetime (RFC v4 agent-team-ui §3.3.7).
func (p *Process) InjectHistory(entries []clievent.EventEntry) {
	// Replay path skips applyEntryStateLocked; SetPersistSink and the task-done
	// callback are wired only after/on live spawn, so no side effects (#1042).
	p.eventLog.AppendBatchReplay(entries)
	if p.linker == nil {
		return
	}
	p.linker.SeedFromHistory(entries)

	// Older-naozhi entries lack InternalAgentID / JSONLPath so SeedFromHistory
	// skips them, yet their agents may still run under the live shim. Pair agent
	// entries with task_start by ToolUseID and Resolve once per task_id.
	seen := make(map[string]struct{})
	taskStartByToolUse := make(map[string]clievent.EventEntry, len(entries))
	// task_id → whether a task_start in this batch has a type the linker skips.
	startedSkipped := make(map[string]bool)
	for _, e := range entries {
		if e.Type != clievent.KindTaskStart {
			continue
		}
		if e.ToolUseID != "" {
			taskStartByToolUse[e.ToolUseID] = e
		}
		if e.TaskID != "" {
			startedSkipped[e.TaskID] = startedSkipped[e.TaskID] || LinkerSkipsTaskType(e.TaskType)
		}
	}
	kick := func(taskID, toolUseID, name, desc string, wallclock int64) {
		if taskID == "" {
			return
		}
		if _, ok := seen[taskID]; ok {
			return
		}
		seen[taskID] = struct{}{}
		linker := p.linker
		// Already resolved: skip the dispatch (Query is an O(1) RLock+map read, #478).
		if info, ok := linker.Query(taskID); ok && info.Resolved {
			return
		}
		// Cross-batch in-flight gate: adjacent InjectHistory calls (reconnect →
		// replay-then-tail) can race on a taskID; `seen` is intra-batch only (#1354).
		if !linker.TryMarkResolveInflight(taskID) {
			return
		}
		// Cap so the Resolve goroutine doesn't pin multi-KB strings while queued.
		desc = textutil.TruncateRunes(desc, clievent.EventDetailMaxRunes)
		// Bounded pool: replay can fan in dozens of task_started on reconnect (#415).
		linker.DispatchResolve(p.lifecycleContext(), taskID, toolUseID, name, desc, wallclock)
	}
	for _, e := range entries {
		switch e.Type {
		case clievent.KindAgent:
			if e.ToolUseID == "" || e.InternalAgentID != "" {
				continue
			}
			ts, ok := taskStartByToolUse[e.ToolUseID]
			if !ok || ts.TaskID == "" {
				continue
			}
			name := e.Subagent
			if name == "" {
				name = e.TeamName
			}
			kick(ts.TaskID, e.ToolUseID, name, e.Summary, e.Time)
		case clievent.KindTaskStart, clievent.KindTaskProgress:
			// Orphan task: the agent entry was evicted from the ring before the replay
			// window; without this Linker.Query stays ok=false forever (HTTP 202).
			// Resolve by task_id works because Claude names the jsonl after it.
			if e.TaskID == "" || e.InternalAgentID != "" || linkerSkipsHistoryTask(e, startedSkipped) {
				continue
			}
			kick(e.TaskID, e.ToolUseID, e.Subagent, e.Summary, e.Time)
		}
	}
}

// TaskTypeWorkflow is the task_type CC gives a Workflow tool run.
const TaskTypeWorkflow = clievent.TaskTypeWorkflow

// LinkerSkipsTaskType reports whether tasks of this type have no transcript
// the SubagentLinker can map, so a Resolve would only spend its retry budget
// and tombstone: local_bash persists to tool-results/ only, and a workflow's
// agents write under subagents/workflows/<runId>/, which the linker does not
// scan (its description could even match an agentType there and mislink).
func LinkerSkipsTaskType(taskType string) bool {
	return taskType == "local_bash" || taskType == TaskTypeWorkflow
}

// linkerSkipsHistoryTask reports whether a persisted task entry belongs to a
// task LinkerSkipsTaskType names. A row without TaskType takes the verdict of
// its task_start in the same batch; an orphan whose task_start left the
// persisted history window falls back to CC's workflow task-id shape.
func linkerSkipsHistoryTask(e clievent.EventEntry, startedSkipped map[string]bool) bool {
	if LinkerSkipsTaskType(e.TaskType) {
		return true
	}
	if skip, ok := startedSkipped[e.TaskID]; ok {
		return skip
	}
	return isWorkflowTaskIDShape(e.TaskID)
}

// isWorkflowTaskIDShape matches CC's local_workflow task id, ^w[0-9a-z]{8}$.
// A heuristic for legacy history only: a false positive merely skips a
// Resolve that would have tombstoned.
func isWorkflowTaskIDShape(id string) bool {
	if len(id) != 9 || id[0] != 'w' {
		return false
	}
	for i := 1; i < len(id); i++ {
		if c := id[i]; (c < '0' || c > '9') && (c < 'a' || c > 'z') {
			return false
		}
	}
	return true
}

// InitLinker wires a subagent.Linker into the process (called by Wrapper.Spawn
// once cwd is known; the Linker is context-free until readLoop's init handler
// calls SetContext). OnResolve writes the resolved (internal_agent_id,
// jsonl_path, first_prompt_id) back onto the matching EventEntry for persistHistory.
func (p *Process) InitLinker(cwd string) {
	p.setProjectDir(subagent.ProjectDir(cwd))
	p.linker = subagent.NewLinker()
	// Bind the resolve pool lifetime to the process-scoped ctx up front so it
	// never captures a DispatchResolve caller's per-request ctx (#1661).
	p.linker.SetPoolContext(p.lifecycleContext())
	log := p.eventLog
	p.linker.OnResolve(func(taskID, toolUseID, internalAgentID string) {
		if toolUseID == "" || log == nil {
			return
		}
		info, _ := p.linker.Query(taskID)
		log.SetAgentInternalID(toolUseID, internalAgentID, info.JSONLPath, info.FirstPromptID)
	})
}

// Linker returns the subagent.Linker, or nil when none is installed (test fakes).
func (p *Process) Linker() *subagent.Linker {
	return p.linker
}

// EventLog returns the underlying *ring.EventLog so the server-side tailer registry
// can register SetOnAgentTaskDone — an escape hatch symmetric with Linker().
func (p *Process) EventLog() *ring.EventLog {
	return p.eventLog
}

// SetCwdForLinker plumbs the working directory into the Linker after a shim
// reconnect (SpawnReconnect lacks cwd; the router supplies it once the session
// record is re-read). Also seeds parentSessionID from the reconnect handshake so
// Resolve works without a live system.init, which never fires while the CLI idles.
func (p *Process) SetCwdForLinker(cwd string) {
	if p.linker == nil || cwd == "" {
		return
	}
	projectDir := subagent.ProjectDir(cwd)
	p.setProjectDir(projectDir)
	session := p.linker.ParentSessionID()
	// The wrapper sets proc.turn.sessionID from Hello BEFORE any live init; mirror it so
	// Resolve works immediately on replayed tasks (a later init updates it via
	// SetContext). SessionID() reads under p.turn.mu, pairing with wrapper.go's store.
	if sid := p.SessionID(); session == "" && sid != "" {
		session = sid
	}
	p.linker.SetContext(projectDir, session)
}

func (p *Process) setProjectDir(dir string) { p.projectDir.Store(&dir) }

// linkerProjectDir is the project dir the linker resolves transcripts in, ""
// when none is known yet.
func (p *Process) linkerProjectDir() string {
	if d := p.projectDir.Load(); d != nil {
		return *d
	}
	return ""
}

// EventEntries returns a copy of all event log entries.
func (p *Process) EventEntries() []clievent.EventEntry {
	return p.eventLog.Entries()
}

// EventLastN returns the most recent n event log entries.
func (p *Process) EventLastN(n int) []clievent.EventEntry {
	return p.eventLog.LastN(n)
}

// EventLastNVisible returns a contiguous tail carrying at least visibleTarget
// visible entries (or up to maxTotal); see ring.EventLog.LastNVisible for the contract.
func (p *Process) EventLastNVisible(visibleTarget, maxTotal int) []clievent.EventEntry {
	return p.eventLog.LastNVisible(visibleTarget, maxTotal)
}

// EventEntriesSince returns event log entries after the given unix ms timestamp.
func (p *Process) EventEntriesSince(afterMS int64) []clievent.EventEntry {
	return p.eventLog.EntriesSince(afterMS)
}

// EventEntriesSinceAppend is the buffer-reusing variant of EventEntriesSince,
// so the live-session WS backfill path avoids a fresh slice per notify wave (#1740).
func (p *Process) EventEntriesSinceAppend(dst []clievent.EventEntry, afterMS int64) []clievent.EventEntry {
	return p.eventLog.EntriesSinceAppend(dst, afterMS)
}

// EventEntriesBefore returns up to `limit` entries strictly older than
// beforeMS, in chronological order (dashboard pagination).
func (p *Process) EventEntriesBefore(beforeMS int64, limit int) []clievent.EventEntry {
	return p.eventLog.EntriesBefore(beforeMS, limit)
}

// TurnAgents returns the sub-agent types spawned in the current turn.
func (p *Process) TurnAgents() []ring.SubagentInfo {
	return p.eventLog.TurnAgents()
}

// LastActivitySummary returns the summary of the most recent tool_use/thinking
// entry, as maintained atomically by ring.EventLog.Append.
func (p *Process) LastActivitySummary() string {
	return p.eventLog.LastActivitySummary()
}

// LastResponseSummary returns the summary of the most recent assistant "text"
// entry (dashboard sidebar second-line preview).
func (p *Process) LastResponseSummary() string {
	return p.eventLog.LastResponseSummary()
}

// LastEventAt returns the wall-clock time of the most recent live event (zero
// if none yet). Router.Cleanup uses it to treat a long-running turn as active
// while the CLI keeps emitting events, instead of flagging it stuck because
// session.lastActive was last touched at Send entry. Lock-free.
func (p *Process) LastEventAt() time.Time {
	return p.eventLog.LastEventAt()
}

// UserTurnCount returns the cumulative count of "user" entries since spawn;
// ManagedSession.Snapshot uses it for SessionSnapshot.MessageCount.
func (p *Process) UserTurnCount() int64 {
	return p.eventLog.UserTurnCount()
}

// SubscribeEvents returns a notification channel and unsubscribe function.
// Prefer SubscribeEventsTyped for new callers: it bundles (channel, cancel) so
// the channel-close contract stays internal to the eventlog (#792).
func (p *Process) SubscribeEvents() (<-chan struct{}, func()) {
	return p.eventLog.Subscribe()
}

// SubscribeEventsTyped is the typed form of SubscribeEvents (#792): the
// ring.EventSubscription owns both the notify channel and the cancel callback, so
// callers need not know who closes the channel — they just call Cancel().
func (p *Process) SubscribeEventsTyped() ring.EventSubscription {
	return p.eventLog.SubscribeNew()
}
