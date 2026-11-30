package wireup

import (
	"log/slog"
	"sync"
	"time"

	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/journal"
	"github.com/naozhi/naozhi/internal/planner/task"
)

// LineAsks has the Planner's question about a line of work (§15.24, D151)
// closed by what the ledger journals of the line: over once the line ended
// — by the Planner's block, the user on the page or the gateway's own
// sweep, which all journal it and nothing else joins — and said once the
// user's words to the line went to the Planner, no session of it taking
// them. The observer runs where the ledger's write was made, after its lock
// is released.
func LineAsks(j *journal.Journal, over, said func(line string)) {
	if j == nil {
		return
	}
	j.Observe(func(e journal.Entry) {
		switch id, c, ok := front.ChangeOf(e); {
		case !ok:
		case c.Event == front.ChangeClosed:
			over(id)
		case c.Event == front.ChangeHanded:
			said(id)
		}
	})
}

// idleFrontsEvery is how often the lines the gateway made are looked over
// for ones to end: the rule counts in days, and reading what every session
// of a line is doing is not for every minute of the health loop.
const idleFrontsEvery = time.Hour

// IdleFronts is the health loop's sweep that ends the lines of work the
// gateway made once nothing is left of them (task.Board.EndIdle, §15.24),
// at most once in idleFrontsEvery by now. It runs after a reconcile, so the
// health table the sessions' rows are read from is filled.
func IdleFronts(board *task.Board, ledger *front.Store, now func() time.Time) func() {
	var mu sync.Mutex
	var last time.Time
	return func() {
		t := now()
		mu.Lock()
		due := last.IsZero() || !t.Before(last.Add(idleFrontsEvery))
		if due {
			last = t
		}
		mu.Unlock()
		if !due {
			return
		}
		for _, f := range board.EndIdle(ledger) {
			slog.Info("planner fronts: a line the gateway made is over", "front", f.ID, "sessions", len(f.Sessions), "updated", f.Updated)
		}
	}
}
