package cron

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// catchUpScheduler is a started scheduler with n jobs on schedule whose runs
// streakRouter scripts. Call it inside a synctest bubble.
func catchUpScheduler(t *testing.T, schedule string, n int) (*Scheduler, *streakRouter, *recordingNotifySender, []string) {
	t.Helper()
	r, ns := &streakRouter{}, &recordingNotifySender{}
	s := NewScheduler(SchedulerConfig{
		MaxJobs:                5,
		StorePath:              filepath.Join(t.TempDir(), "cron_jobs.json"),
		AutoPauseAfterFailures: 2,
	}, SchedulerDeps{Router: r, NotifySender: ns})
	if err := s.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(s.Stop)
	ids := make([]string, n)
	for i := range ids {
		j := NewJobFull(JobInit{Schedule: schedule, Prompt: "ping", IM: JobIMContext{Platform: "feishu", ChatID: "chat-1"}})
		if err := s.AddJob(j); err != nil {
			t.Fatalf("AddJob: %v", err)
		}
		ids[i] = j.ID
	}
	synctest.Wait()
	return s, r, ns, ids
}

// catchUpStarts is when job id's catch-ups started.
func catchUpStarts(s *Scheduler, id string) []time.Time {
	var out []time.Time
	for _, run := range s.RecentRuns(id, 20) {
		if run.Trigger == TriggerCatchup {
			out = append(out, run.StartedAt)
		}
	}
	return out
}

// TestCatchUp: which failed runs are run again once a turn succeeds.
func TestCatchUp(t *testing.T) {
	expired := &TurnFailedError{Cause: TurnCauseCredentialExpired}
	for _, tc := range []struct {
		name     string
		schedule string // default @every 24h
		trigger  TriggerKind
		err      error
		tools    bool
		before   func(s *Scheduler, r *streakRouter, id string) // after the failure, before the turn
		backend  string
		want     int
	}{
		{name: "credential expired", trigger: TriggerScheduled, err: expired, want: 1},
		{name: "network", trigger: TriggerScheduled, err: &TurnFailedError{Cause: TurnCauseBackendUnreachable}, want: 1},
		{name: "region", trigger: TriggerScheduled, err: &TurnFailedError{Cause: TurnCauseRegion}, want: 1},
		{name: "the job's own failure", trigger: TriggerScheduled, err: &TurnFailedError{Cause: TurnCauseMaxTurns}},
		{name: "a tool was called", trigger: TriggerScheduled, err: expired, tools: true},
		{name: "a manual run", trigger: TriggerManual, err: expired},
		{name: "another backend's turn", trigger: TriggerScheduled, err: expired, backend: "kiro"},
		{name: "a frequent job", schedule: "@every 30m", trigger: TriggerScheduled, err: expired},
		{name: "the next run is near", trigger: TriggerScheduled, err: expired,
			before: func(*Scheduler, *streakRouter, string) { time.Sleep(23*time.Hour + 30*time.Minute) }},
		{name: "paused meanwhile", trigger: TriggerScheduled, err: expired,
			before: func(s *Scheduler, _ *streakRouter, id string) { _, _ = s.PauseJobByID(id) }},
		{name: "deleted meanwhile", trigger: TriggerScheduled, err: expired,
			before: func(s *Scheduler, _ *streakRouter, id string) { _, _ = s.DeleteJobByID(id) }},
		{name: "run by hand meanwhile", trigger: TriggerScheduled, err: expired,
			before: func(s *Scheduler, r *streakRouter, id string) { r.set(nil, nil); s.executeOpt(id, TriggerManual) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				schedule := tc.schedule
				if schedule == "" {
					schedule = "@every 24h"
				}
				s, r, _, ids := catchUpScheduler(t, schedule, 1)
				r.set(nil, tc.err)
				r.sendRes = SendResult{UsedTools: tc.tools}
				s.executeOpt(ids[0], tc.trigger)
				if tc.before != nil {
					tc.before(s, r, ids[0])
				}
				r.set(nil, nil)
				s.ModelAnswered(tc.backend)
				time.Sleep(10 * time.Minute)
				s.ModelAnswered(tc.backend)
				time.Sleep(10 * time.Minute)
				if got := catchUpStarts(s, ids[0]); len(got) != tc.want {
					t.Errorf("caught up %d times, want %d", len(got), tc.want)
				}
			})
		})
	}
}

// TestCatchUp_FailedIsTheLast: a catch-up that fails too is not followed by
// another, moves no failure count, and the notices say what comes next.
func TestCatchUp_FailedIsTheLast(t *testing.T) {
	// The job's own failure this time, and the same as before.
	for _, cause := range []TurnCause{TurnCauseMaxTurns, TurnCauseCredentialExpired} {
		synctest.Test(t, func(t *testing.T) {
			s, r, ns, ids := catchUpScheduler(t, "@every 24h", 1)
			id := ids[0]
			r.set(nil, &TurnFailedError{Cause: TurnCauseCredentialExpired})
			// Health reads the failure off the job as soon as it is there.
			var onRecord, owed bool
			s.finishRunPreAppendHook = func(id string) {
				onRecord, owed = s.jobForTest(t, id).LastError != "", s.CatchUpOwed(id)
			}
			s.executeOpt(id, TriggerScheduled)
			s.finishRunPreAppendHook = nil
			if !onRecord || !owed {
				t.Fatalf("failure on record %v, catch-up owed %v; want both", onRecord, owed)
			}
			// One more failure of the job's own would pause it.
			s.editJobForTest(t, id, func(j *Job) { j.ConsecutiveFailures = 1 })
			r.set(nil, &TurnFailedError{Cause: cause})
			for range 3 {
				s.ModelAnswered("")
				time.Sleep(10 * time.Minute)
			}
			if got := catchUpStarts(s, id); len(got) != 1 {
				t.Errorf("caught up %d times, want 1", len(got))
			}
			if j := s.jobForTest(t, id); j.Paused || j.ConsecutiveFailures != 1 || j.TransientFailures != 1 {
				t.Errorf("paused %v, consecutive %d, transient %d; want the failed catch-up to count for nothing", j.Paused, j.ConsecutiveFailures, j.TransientFailures)
			}
			ns.mu.Lock()
			defer ns.mu.Unlock()
			if len(ns.texts) != 2 || !strings.Contains(ns.texts[0], "恢复后会自动补跑一次") || !strings.Contains(ns.texts[1], "不会再自动重试") {
				t.Errorf("notices = %q, want the first to promise a catch-up and the second to say it was it", ns.texts)
			}
		})
	}
}

// TestCatchUp_Staggered: jobs that failed together start one by one, in the
// order they failed, even when more turns succeed meanwhile.
func TestCatchUp_Staggered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, r, _, ids := catchUpScheduler(t, "@every 24h", 3)
		r.set(nil, &TurnFailedError{Cause: TurnCauseBackendUnreachable})
		for _, id := range ids {
			s.executeOpt(id, TriggerScheduled)
			time.Sleep(time.Second)
		}
		r.set(nil, nil)
		from := time.Now()
		for range 10 {
			s.ModelAnswered("")
			time.Sleep(30 * time.Second)
		}
		var got []time.Duration
		for _, id := range ids {
			for _, at := range catchUpStarts(s, id) {
				got = append(got, at.Sub(from))
			}
		}
		if want := []time.Duration{catchUpGap, 2 * catchUpGap, 3 * catchUpGap}; !slices.Equal(got, want) {
			t.Errorf("catch-ups started after %v, want %v", got, want)
		}
	})
}

// TestCatchUp_AutoPaused: a failure that pauses the job promises no catch-up.
func TestCatchUp_AutoPaused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, r, ns, ids := catchUpScheduler(t, "@every 24h", 1)
		s.editJobForTest(t, ids[0], func(j *Job) {
			j.TransientFailures, j.TransientFailingSince = 1, time.Now().Add(-transientAutoPauseWindow)
		})
		r.set(nil, &TurnFailedError{Cause: TurnCauseCredentialExpired})
		s.executeOpt(ids[0], TriggerScheduled)
		if !s.jobForTest(t, ids[0]).Paused || s.CatchUpOwed(ids[0]) {
			t.Errorf("paused %v, catch-up owed %v; want it paused and none owed", s.jobForTest(t, ids[0]).Paused, s.CatchUpOwed(ids[0]))
		}
		time.Sleep(time.Second)
		ns.mu.Lock()
		defer ns.mu.Unlock()
		if len(ns.texts) != 1 || strings.Contains(ns.texts[0], "补跑") {
			t.Errorf("notices = %q, want one that promises no catch-up", ns.texts)
		}
	})
}
