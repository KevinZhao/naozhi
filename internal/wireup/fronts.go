package wireup

import (
	"log/slog"
	"sync"
	"time"

	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/task"
)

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
