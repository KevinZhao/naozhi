package server

import (
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/node"
	"github.com/naozhi/naozhi/internal/subagent"
)

// Agent tailer layer — streams each team agent's on-disk transcript to the
// dashboard via WebSocket. Lives here because it fans out to wsClient
// connections; parsing (subagent.TranscriptReader) stays backend-agnostic.
//
// Lifecycle: ensureTailer (silent, keeps meta) → attach (a cursor at the
// transcript's start; agent_tailer_deliver.go drains it) → closeTask (each
// subscriber gets agent_done once drained). detach to refCount==0 keeps the
// tailer silent until task_done or idle grace.

const (
	// agentTailerPollInterval is the file-stat/Tail cadence (50 tailers → 250 stats/s).
	agentTailerPollInterval = 200 * time.Millisecond

	// agentTailerIdleGrace drops a silent tailer (refCount==0) whose file has
	// not grown for this long (covers agents that finish without task_done).
	agentTailerIdleGrace = 30 * time.Second

	// agentTailerMax caps concurrent tailers per Hub; beyond it subscribers get
	// agent_subscribe_rejected{reason:"capacity"} and fall back to HTTP poll.
	agentTailerMax = 50

	// agentTailerDoneSettle is how long a workflow agent's board must have
	// called it over, with no new lines, before its tailer closes: CC flushes
	// the last lines (usually the answer) after the board hears the end.
	agentTailerDoneSettle = time.Second
)

// agentTailer streams a single agent jsonl to any number of subscribed
// wsClients and tracks aggregate stats (LastTool/ToolUses/DurationMS) for
// enrichSnapshot consumers even when no client is listening.
type agentTailer struct {
	key       string
	taskID    string
	toolUseID string
	reader    *subagent.TranscriptReader
	// done, set for a workflow agent, reports from its board whether the
	// agent is over: no task_done ever names it.
	done func() (status string, over bool)
	// overSince is when done first held on an empty poll; zero otherwise.
	overSince time.Time
	reg       *tailerRegistry

	// drained is set once a poll after the close found nothing new, so the
	// transcript's end is known. Only the poll goroutine touches it.
	drained bool

	mu         sync.Mutex
	subs       map[*wsClient]*tailSub
	refCount   atomic.Int32 // mirrors len(subs)
	meta       node.AgentMetaPatch
	lastActive time.Time
	closed     bool
	doneStatus string // agent_done's status, set with closed
}

// MetaSnapshot returns a copy of the tailer's meta without mutating state.
// Consumed by enrichSnapshot.
func (t *agentTailer) MetaSnapshot() node.AgentMetaPatch {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.meta
}

// readNew advances the reader past what the transcript gained and folds it
// into meta. It reports whether there were new events; subscribers read them
// back through their own cursors.
func (t *agentTailer) readNew(now time.Time) bool {
	events, err := t.reader.Tail()
	if err != nil {
		slog.Debug("agent_tailer: tail error", "key", t.key, "task", t.taskID, "err", err)
	}
	// DurationMS is the span of the transcript's record timestamps, not the
	// tailer's age: a tailer opened on a finished agent replays it in one
	// poll, and its age would be milliseconds (#3646). A live agent's span
	// grows with each record, so its duration still moves; a rotated file
	// starts its own span.
	firstMS, lastMS := t.reader.Span()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.meta.DurationMS = lastMS - firstMS
	if len(events) == 0 {
		return false
	}
	t.lastActive = now
	for _, e := range events {
		t.updateMetaFromEventLocked(e)
	}
	return true
}

// pollOnce reads the next slice of transcript events. Returns false when the
// tailer has self-terminated (idle grace expired) or has already been closed.
// Invoked by the registry's central pollLoop, whose deliverAll then sends
// what was read.
func (t *agentTailer) pollOnce() bool {
	now := time.Now()
	gotEvents := t.readNew(now)
	if status, settled := t.doneSettled(gotEvents, now); settled {
		t.reg.closeTask(t.key, t.taskID, status)
		return false
	}

	// idle and refCount are read in one critical section, or an attach
	// between them could make us close a tailer that just gained a subscriber.
	t.mu.Lock()
	closed := t.closed
	idle := now.Sub(t.lastActive) > agentTailerIdleGrace && t.refCount.Load() == 0
	t.mu.Unlock()
	if closed {
		return false
	}
	if idle {
		t.reg.closeTask(t.key, t.taskID, "")
		return false
	}
	return true
}

// doneSettled reports a workflow agent over once its board has said so on
// every empty poll for agentTailerDoneSettle; a poll with lines restarts it.
func (t *agentTailer) doneSettled(gotEvents bool, now time.Time) (string, bool) {
	if t.done == nil {
		return "", false
	}
	status, over := "", false
	if !gotEvents {
		status, over = t.done()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case !over:
		t.overSince = time.Time{}
	case t.overSince.IsZero():
		t.overSince = now
	default:
		return status, now.Sub(t.overSince) >= agentTailerDoneSettle
	}
	return "", false
}

// updateMetaFromEventLocked refreshes meta counters from a single event.
// Caller must hold t.mu.
func (t *agentTailer) updateMetaFromEventLocked(e clievent.EventEntry) {
	switch e.Type {
	case clievent.KindToolUse:
		t.meta.ToolUses++
		if e.Tool != "" {
			t.meta.LastTool = e.Tool
		}
		if e.Summary != "" {
			t.meta.LastDetail = e.Summary
		}
	case clievent.KindToolResult:
		// ToolUses already counted on tool_use; only refresh LastDetail.
		if e.Summary != "" {
			t.meta.LastDetail = e.Summary
		}
	case clievent.KindThinking:
		// Not a tool use, but advances the "doing right now" line.
		t.meta.LastTool = "thinking"
	}
}

// finalize marks the tailer over with status and reports whether nobody is
// subscribed. Otherwise its subscribers keep draining and each gets the final
// agent_meta and agent_done after its last event (deliverTo).
func (t *agentTailer) finalize(status string) (unwatched bool) {
	if status == "" {
		status = "completed"
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.closed {
		t.closed, t.doneStatus = true, status
	}
	return len(t.subs) == 0
}

// release drops any subscriber left and closes the transcript fd (#1807). A
// poll that still holds the tailer reads nothing from a closed reader.
func (t *agentTailer) release() {
	t.mu.Lock()
	t.closed = true
	t.subs = nil
	t.refCount.Store(0)
	t.mu.Unlock()
	_ = t.reader.Close()
}
