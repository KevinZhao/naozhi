package cron

import (
	"log/slog"
	"sync"
	"time"
)

// catchup.go — one automatic re-run of a scheduled run that failed only
// because the model could not be reached. A daily job often fires just after
// the machine wakes, before the credential is renewed or the network is up;
// without this the day's run is lost.
//
// What is owed is kept in memory only: after a restart nothing is caught up,
// and the user runs the job by hand.

const (
	// catchUpGap passes before each catch-up starts: jobs that failed
	// together do not all start together, and a user already at 「运行」 gets
	// there first.
	catchUpGap = time.Minute
	// catchUpMinLead is how far off the next scheduled run must be for a
	// catch-up to be worth it.
	catchUpMinLead = time.Hour
)

// catchUpCauses are the failures a turn succeeding elsewhere shows are over.
var catchUpCauses = map[TurnCause]bool{
	TurnCauseCredentialExpired:  true,
	TurnCauseBackendUnreachable: true,
	TurnCauseRegion:             true,
}

// catchUps is the failed runs owed a re-run, by job ID.
type catchUps struct {
	mu   sync.Mutex
	owed map[string]owedRun
	// draining is set while runCatchUps starts the ones due.
	draining bool
}

type owedRun struct {
	backend  string
	failedAt time.Time
	// due: a turn on backend succeeded since.
	due bool
}

func (c *catchUps) add(jobID, backend string, failedAt time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.owed == nil {
		c.owed = map[string]owedRun{}
	}
	c.owed[jobID] = owedRun{backend: backend, failedAt: failedAt}
}

func (c *catchUps) drop(jobID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.owed, jobID)
}

func (c *catchUps) has(jobID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.owed[jobID]
	return ok
}

// release makes backend's owed runs due and reports whether the caller must
// start runCatchUps for them.
func (c *catchUps) release(backend string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	start := false
	for id, o := range c.owed {
		if o.backend == backend && !o.due {
			o.due = true
			c.owed[id] = o
			start = !c.draining
		}
	}
	c.draining = c.draining || start
	return start
}

// next takes the due run that failed first; with none left the drain is over.
func (c *catchUps) next() (jobID string, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, o := range c.owed {
		if o.due && (!ok || o.failedAt.Before(c.owed[jobID].failedAt)) {
			jobID, ok = id, true
		}
	}
	delete(c.owed, jobID)
	c.draining = ok
	return jobID, ok
}

// owesCatchUp reports whether the run that ended at endedAt as out is to be
// run again once the model answers. Only a tick's run is: a catch-up that
// failed gets no other, and a manual run has the user at it. One that called
// a tool is left to the user, a re-run repeating what the tool did.
func (s *Scheduler) owesCatchUp(rc runCtx, out runOutcome, endedAt time.Time) bool {
	return rc.trigger == TriggerScheduled && out.noTools &&
		out.state == RunStateFailed && out.errClass == ErrClassTurnFailed && catchUpCauses[out.turnCause] &&
		s.catchUpLead(rc.jobID, endedAt)
}

// catchUpLead reports whether job id's next scheduled run is far enough from
// now for a catch-up; not when there is none.
func (s *Scheduler) catchUpLead(id string, now time.Time) bool {
	_, entryID, _, _ := s.tbl.scheduleFacts(id)
	if entryID == 0 {
		return false
	}
	next := s.cron.Entry(entryID).Next
	return !next.IsZero() && next.Sub(now) >= catchUpMinLead
}

// CatchUpOwed reports whether job id's last failure is to be caught up.
func (s *Scheduler) CatchUpOwed(id string) bool { return s != nil && s.catchUps.has(id) }

// ModelAnswered says a turn on backend just succeeded, the sign that what
// failed the runs owed a catch-up there is over; they then run one by one.
// It does not block.
func (s *Scheduler) ModelAnswered(backend string) {
	// Same triggerWG gate as startRun.
	if s == nil || s.stopped.Load() || !s.catchUps.release(backend) {
		return
	}
	s.triggerWG.Add(1)
	go func() {
		defer s.triggerWG.Done()
		s.runCatchUps()
	}()
}

func (s *Scheduler) runCatchUps() {
	for {
		select {
		case <-s.stopCtx.Done():
			return
		case <-time.After(catchUpGap):
		}
		id, ok := s.catchUps.next()
		if !ok {
			return
		}
		if !s.catchUpLead(id, s.now()) {
			slog.Info("cron: catch-up dropped: the next scheduled run is near, or there is none", "job_id", id)
			continue
		}
		if err := s.startRun(id, TriggerCatchup); err != nil {
			slog.Info("cron: catch-up dropped", "job_id", id, "err", err)
		}
	}
}
