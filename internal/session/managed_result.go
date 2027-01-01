package session

import (
	"sync"

	"github.com/naozhi/naozhi/internal/cli"
	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/planner/activity"
	"github.com/naozhi/naozhi/internal/textutil"
)

// maxTurnErrRunes caps the failed turn's text kept for health and custody,
// which only classify it.
const maxTurnErrRunes = 1000

// ResultSink receives the reply text of every turn a session's CLI completes,
// whoever started it: the Planner's action blocks are parsed from it
// (docs/rfc/planner.md §6.2).
type ResultSink func(key, text string)

// resultNotifier is the optional hook a process offers for its turns'
// results; see bookResults.
type resultNotifier interface {
	SetOnResult(fn func(clievent.SendResult))
}

var _ resultNotifier = (*cli.Process)(nil)

// heldResultsMax bounds the results held before the first sink; a router
// whose sink is never set (tests, a tool) must not grow without end.
const heldResultsMax = 64

// resultRoute is where turn results go. Until the first SetResultSink they
// are held: startup reattaches shims and their read loops run long before
// the sink's consumers exist, and a turn finishing in that window is still
// the Planner's to act on.
type resultRoute struct {
	mu   sync.Mutex
	set  bool
	sink ResultSink
	held []heldResult
}

type heldResult struct{ key, text string }

func (rr *resultRoute) deliver(key, text string) {
	rr.mu.Lock()
	if !rr.set {
		if len(rr.held) < heldResultsMax {
			rr.held = append(rr.held, heldResult{key, text})
		}
		rr.mu.Unlock()
		return
	}
	sink := rr.sink
	rr.mu.Unlock()
	if sink != nil {
		sink(key, text)
	}
}

// SetResultSink routes every session's turn results to sink, including those
// of processes bound before the call; the results that came before the first
// call are handed to sink first, in order. nil drops them.
func (r *Router) SetResultSink(sink ResultSink) {
	rr := &r.results
	rr.mu.Lock()
	// Drained before set, so a result arriving meanwhile queues behind them.
	for len(rr.held) > 0 {
		h := rr.held[0]
		rr.held = rr.held[1:]
		rr.mu.Unlock()
		if sink != nil {
			sink(h.key, h.text)
		}
		rr.mu.Lock()
	}
	rr.held = nil
	rr.set, rr.sink = true, sink
	rr.mu.Unlock()
}

// bookResults reports proc's turn results as s's. Bound wherever
// bookActivity is (a reattach binds resultFor through SpawnReconnect's
// hooks instead); the sink runs on the read loop and must not block.
func (r *Router) bookResults(s *ManagedSession, proc processIface) {
	if n, ok := proc.(resultNotifier); ok {
		n.SetOnResult(r.resultFor(s))
	}
}

// resultFor is the result callback of s's process. Every turn's end, failed
// or not, refreshes s's last activity: this is the one hook every result
// reaches, the turn a shim held across a restart and one the CLI started
// itself included, and it runs before the turn's end pushes the session list.
// It also marks the store for the next periodic save.
// Every end is journaled through the activity sink, once per result frame,
// so a turn too short for a health reconcile to see is still counted; only a
// reply goes to the result sink.
func (r *Router) resultFor(s *ManagedSession) func(clievent.SendResult) {
	return func(res clievent.SendResult) {
		s.touchLastActive()
		r.ss.Update(markChanged)
		outcome := turnOutcome(res)
		s.lastTurnAborted.Store(outcome == activity.TurnAborted)
		if outcome == activity.TurnFailed {
			msg := textutil.TruncateRunes(res.Text, maxTurnErrRunes)
			s.lastTurnErr.Store(&msg)
		} else {
			s.lastTurnErr.Store(nil)
		}
		if sink := r.activity.Load(); sink != nil {
			(*sink).RecordTurn(s.key, s.Workspace(), outcome)
		}
		if outcome == activity.TurnDone {
			r.results.deliver(s.key, res.Text)
		}
	}
}

// turnOutcome is how the turn res reports ended. An abort is checked first:
// older claude reports one as an error.
func turnOutcome(res clievent.SendResult) activity.TurnOutcome {
	switch {
	case res.Aborted || res.CLIAborted():
		return activity.TurnAborted
	case res.IsError:
		return activity.TurnFailed
	}
	return activity.TurnDone
}
