package cron

import (
	"cmp"
	"path/filepath"
	"testing"
	"time"
)

func TestHasMissedSchedule(t *testing.T) {
	t.Parallel()
	if missed, prev := HasMissedSchedule(nil, time.Now(), time.Time{}); missed || !prev.IsZero() {
		t.Fatalf("nil job = (%v, %v), want (false, zero)", missed, prev)
	}
	now := time.Date(2026, 5, 9, 9, 15, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	const day = 24 * time.Hour
	// startedAt is far enough back to clear the 5×period startup suppression
	// unless the case says otherwise.
	cases := []struct {
		name      string
		schedule  string
		created   time.Time
		lastRun   time.Time
		startedAt time.Time
		paused    bool
		want      bool
	}{
		{"unparsable schedule is never missed", "not-a-cron", ago(time.Hour), time.Time{}, ago(10 * time.Hour), false, false},
		{"startup suppression (5×period)", "@every 30m", ago(day), time.Time{}, ago(30 * time.Minute), false, false},
		{"recent run within period*1.5", "@every 30m", ago(day), ago(20 * time.Minute), ago(10 * time.Hour), false, false},
		{"stale run", "@every 30m", ago(day), ago(3 * time.Hour), ago(10 * time.Hour), false, true},
		{"never run, created long ago", "@every 30m", ago(5 * time.Hour), time.Time{}, ago(10 * time.Hour), false, true},
		// #1979: a paused job never had the chance to run.
		{"never run, paused", "@every 30m", ago(5 * time.Hour), time.Time{}, ago(10 * time.Hour), true, false},
		// The never-run branch uses the same period*3/2 slack as the ran branch,
		// so the first jitter window is not a false positive (CR-5).
		{"never run, period plus jitter", "@every 30m", ago(30*time.Minute + 30*time.Second), time.Time{}, ago(10 * time.Hour), false, false},
		{"never run, just under slack", "@every 30m", ago(45*time.Minute - time.Minute), time.Time{}, ago(10 * time.Hour), false, false},
		{"never run, beyond slack", "@every 30m", ago(45*time.Minute + time.Minute), time.Time{}, ago(10 * time.Hour), false, true},
		{"daily, ran at the last tick", "0 9 * * *", ago(30 * day), time.Date(2026, 5, 9, 9, 0, 0, 0, time.UTC), ago(8 * day), false, false},
		{"daily, stale by three days", "0 9 * * *", ago(30 * day), ago(3 * day), ago(8 * day), false, true},
		{"daily, startup suppression", "0 9 * * *", ago(30 * day), ago(10 * day), ago(15 * time.Minute), false, false},
	}
	for _, tc := range cases {
		j := &Job{Schedule: tc.schedule, CreatedAt: tc.created, LastRunAt: tc.lastRun, Paused: tc.paused}
		missed, prev := HasMissedSchedule(j, now, tc.startedAt)
		if missed != tc.want {
			t.Errorf("%s: missed = %v, want %v", tc.name, missed, tc.want)
			continue
		}
		// A missed run reports the tick it missed, between the last run and now.
		if missed && !tc.lastRun.IsZero() && (!prev.After(tc.lastRun) || !prev.Before(now)) {
			t.Errorf("%s: prev = %v, want strictly between lastRun %v and now %v", tc.name, prev, tc.lastRun, now)
		}
	}
}

// A schedule whose gaps vary (weekdays, working hours) is judged by whether a
// tick was skipped, not by the length of the gap; and ticks refused by the
// day's budget are not missed ones.
func TestHasMissedSchedule_UnevenTicksAndBudget(t *testing.T) {
	t.Parallel()
	at := func(day, hour, minute int) time.Time { return time.Date(2026, 12, day, hour, minute, 0, 0, time.UTC) }
	// 2026-12-25 is a Friday.
	const weekdays, workHours = "0 9 * * 1-5", "0 9-18 * * *"
	cases := []struct {
		name string
		job  Job
		now  time.Time
		want bool
	}{
		{"weekdays, Monday's run in progress", Job{Schedule: weekdays, LastRunAt: at(25, 9, 6)}, at(28, 9, 3), false},
		{"working hours, the morning's first run in progress", Job{Schedule: workHours, LastRunAt: at(27, 18, 3)}, at(28, 9, 3), false},
		{"weekdays, created Friday evening, Sunday", Job{Schedule: weekdays, CreatedAt: at(25, 18, 0)}, at(27, 12, 0), false},
		{"weekdays, created Friday evening, Monday's first tick", Job{Schedule: weekdays, CreatedAt: at(25, 18, 0)}, at(28, 9, 1), false},
		{"weekdays, created Friday evening, Tuesday", Job{Schedule: weekdays, CreatedAt: at(25, 18, 0)}, at(29, 8, 0), true},
		{"weekdays, Friday and Monday skipped", Job{Schedule: weekdays, LastRunAt: at(24, 9, 6)}, at(29, 8, 0), true},
		{"working hours, a morning skipped", Job{Schedule: workHours, LastRunAt: at(27, 18, 3)}, at(28, 12, 3), true},
		{"refused by the budget since the first refusal", Job{Schedule: "@every 10m", LastRunAt: at(28, 8, 0), LastErrorClass: ErrClassBudgetExceeded}, at(28, 9, 5), false},
	}
	for _, tc := range cases {
		tc.job.CreatedAt = cmp.Or(tc.job.CreatedAt, at(1, 0, 0))
		if missed, prev := HasMissedSchedule(&tc.job, tc.now, at(1, 0, 0)); missed != tc.want {
			t.Errorf("%s: missed = %v (%v), want %v", tc.name, missed, prev, tc.want)
		}
	}
}

// Ticks that passed while a job was paused, or that only its new schedule has,
// are not missed runs; ones skipped after the resume are.
func TestHasMissedSchedule_CountsFromResumeOrEdit(t *testing.T) {
	const day = 24 * time.Hour
	for _, tc := range []struct {
		name, schedule string
		lastRun        time.Duration // before now
		op             func(s *Scheduler, id string) error
		later          time.Duration // when a miss is due after op
	}{
		{"paused and resumed", "@every 1h", 5 * time.Hour, func(s *Scheduler, id string) error {
			if _, err := s.PauseJobByID(id); err != nil {
				return err
			}
			_, err := s.ResumeJobByID(id)
			return err
		}, 4 * time.Hour},
		{"daily made hourly", "@every 24h", 10 * time.Hour, func(s *Scheduler, id string) error {
			hourly := "0 * * * *"
			_, err := s.UpdateJob(id, JobUpdate{Schedule: &hourly})
			return err
		}, 4 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := startOn(t, SchedulerConfig{StorePath: filepath.Join(t.TempDir(), "cron.json"), MaxJobs: 5})
			j := &Job{Schedule: tc.schedule, Prompt: "p", Platform: "feishu", ChatID: "c", ChatType: "direct"}
			if err := s.AddJob(j); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			s.tbl.mu.Lock()
			live := s.tbl.jobs[j.ID]
			live.CreatedAt, live.LastRunAt = now.Add(-10*day), now.Add(-tc.lastRun)
			s.tbl.mu.Unlock()
			if err := tc.op(s, j.ID); err != nil {
				t.Fatal(err)
			}
			got, _ := s.GetJob(j.ID)
			started := now.Add(-10 * day)
			if missed, prev := HasMissedSchedule(&got, time.Now(), started); missed {
				t.Errorf("missed the run due %v, before the schedule took effect", prev)
			}
			if missed, _ := HasMissedSchedule(&got, now.Add(tc.later), started); !missed {
				t.Errorf("no miss %v later with no run since", tc.later)
			}
		})
	}
}
