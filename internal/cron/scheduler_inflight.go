// scheduler_inflight.go: cron dispatch entry points + per-job inflight
// (runInflight) bookkeeping.

package cron

import (
	"log/slog"
	"runtime/debug"
)

// executeIfNotDeletedOrPaused is the startRun dispatch entry: snapshot the
// freshest *Job under s.tbl.mu.RLock, then — only if still present and not
// paused — call executeOpt(jobID, trigger). Deleted or paused
// jobs surface as a Debug-log skip with no run record.
//
// LOCK: caller MUST NOT hold s.tbl.mu; the snapshot → release → executeOpt split
// keeps executeOpt's long-running send/notify pipeline off s.tbl.mu. startRun's
// goroutine bypasses robfig/cron's Recover wrapper, so recover here (#801);
// the scheduled tick routes through executeJobIDIfLive directly to avoid
// double-recovering.
func (s *Scheduler) executeIfNotDeletedOrPaused(jobID string, trigger TriggerKind) {
	defer func() {
		if r := recover(); r != nil {
			recordTriggerNowPanic(jobID, r)
		}
	}()
	s.executeJobIDIfLive(jobID, trigger)
}

// recordTriggerNowPanic logs a panic recovered from a run's goroutine; split
// out so each recover site stays a one-liner. A run that had started is closed
// as failed by its scaffold (runStarted).
func recordTriggerNowPanic(jobID string, r any) {
	slog.Error("cron: panic recovered in a run",
		"job_id", jobID,
		"panic", r,
		"stack", string(debug.Stack()))
}

// executeJobIDIfLive is the shared lookup-and-dispatch primitive for startRun
// (executeIfNotDeletedOrPaused) and the registered tick closure; only the
// trigger differs.
func (s *Scheduler) executeJobIDIfLive(jobID string, trigger TriggerKind) {
	if s.manualOnly && trigger != TriggerManual {
		slog.Debug("cron: scheduled run skipped on an isolated instance", "job_id", jobID)
		return
	}
	ok, paused := s.tbl.liveness(jobID)
	// slog.With is built lazily (skip path only) to avoid ~500 wasted
	// allocs/sec on the hot live-job path.
	if !ok || paused {
		lg := slog.With("trigger", trigger, "job_id", jobID)
		if !ok {
			lg.Debug("job deleted before execute, skipping")
		} else {
			lg.Debug("job paused concurrently, skipping")
		}
		return
	}
	s.executeOpt(jobID, trigger)
}

// rangeRunningSessionIDs invokes fn for the Claude session ID of every
// currently-running inflight run (a run whose SessionID has been populated by
// setSessionID after GetOrCreate). fn returning false stops the iteration
// early — like sync.Map.Range — so a caller searching for one ID can bail on
// the first hit. Empty SessionIDs (run started but session not yet minted)
// and non-running snapshots are skipped before fn sees them.
func (s *Scheduler) rangeRunningSessionIDs(fn func(sessionID string) bool) {
	s.gate.rangeInflight(func(inf *runInflight) bool {
		view, running := inf.snapshot()
		if !running || view.SessionID == "" {
			return true
		}
		return fn(view.SessionID)
	})
}
