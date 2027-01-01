package wireup

import (
	"strings"

	"github.com/naozhi/naozhi/internal/cron"
	"github.com/naozhi/naozhi/internal/planner/activity"
	"github.com/naozhi/naozhi/internal/session"
	"github.com/naozhi/naozhi/internal/sessionkey"
)

// CatchUpSink is the router's ActivitySink that also tells cron the model
// answered, at each turn that ended normally: the runs that failed for want
// of it are then caught up (cron.Scheduler.ModelAnswered). A turn is a better
// sign than a renewed credential: it took the network and the region too.
type CatchUpSink struct {
	session.ActivitySink
	Router *session.Router
	Sched  *cron.Scheduler
}

// RecordTurn records the turn's end and, when it was a normal one, passes
// its backend on.
func (s CatchUpSink) RecordTurn(key, dir string, outcome activity.TurnOutcome) {
	s.ActivitySink.RecordTurn(key, dir, outcome)
	if outcome != activity.TurnDone {
		return
	}
	if sess := s.Router.SessionFor(key); sess != nil {
		s.Sched.ModelAnswered(sess.Backend())
	}
}

// CronCatchUp is notify.Config.CatchUp: whether the health unit is a cron job
// whose failed run is to be caught up.
func CronCatchUp(sched *cron.Scheduler) func(unit string) bool {
	return func(unit string) bool {
		id, ok := strings.CutPrefix(unit, sessionkey.CronKeyPrefix)
		return ok && sched.CatchUpOwed(id)
	}
}
