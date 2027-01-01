package wireup

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/cron"
	"github.com/naozhi/naozhi/internal/planner/activity"
	"github.com/naozhi/naozhi/internal/session"
)

// TestCronSessionAdapter_SendReportsTools: a failed turn says whether it had
// called a tool; thinking is none.
func TestCronSessionAdapter_SendReportsTools(t *testing.T) {
	t.Parallel()
	r := session.NewRouter(session.RouterConfig{})
	t.Cleanup(r.Shutdown)
	for block, want := range map[string]bool{"tool_use": true, "thinking": false} {
		proc := session.NewTestProcess()
		proc.SendFunc = func(_ context.Context, _ string, _ []clievent.Attachment, onEvent clievent.EventCallback) (*clievent.SendResult, error) {
			onEvent(clievent.Event{Type: "assistant", Message: &clievent.AssistantMessage{Content: []clievent.ContentBlock{{Type: block}}}})
			return &clievent.SendResult{IsError: true, Text: "Request timed out"}, nil
		}
		a := cronSessionAdapter{s: r.InjectSession("cron:job-tools-"+block, proc)}
		if got, err := a.Send(context.Background(), "ping"); err == nil || got.UsedTools != want {
			t.Errorf("%s: UsedTools = %v (err %v), want %v and an error", block, got.UsedTools, err, want)
		}
	}
}

// expiredCron is a cron.SessionRouter whose every turn fails on an expired
// credential.
type expiredCron struct{}

func (expiredCron) RegisterCronStubWithChain(string, string, string, []string) {}
func (expiredCron) Reset(string)                                               {}
func (expiredCron) GetOrCreate(context.Context, string, cron.AgentOpts) (cron.Session, cron.SessionStatus, error) {
	return expiredSession{}, cron.SessionNew, nil
}

type expiredSession struct{}

func (expiredSession) Send(context.Context, string) (cron.SendResult, error) {
	return cron.SendResult{}, &cron.TurnFailedError{Cause: cron.TurnCauseCredentialExpired}
}
func (expiredSession) SessionID() string                          { return "" }
func (expiredSession) InterruptViaControl() cron.InterruptOutcome { return cron.InterruptUnsupported }

type nopSink struct{}

func (nopSink) Record(string, string, activity.Activity)        {}
func (nopSink) RecordTurn(string, string, activity.TurnOutcome) {}

// TestCatchUpSink: a turn that ended normally in any session has the failed
// cron run caught up; one that failed or was stopped does not.
func TestCatchUpSink(t *testing.T) {
	for outcome, want := range map[activity.TurnOutcome]bool{
		activity.TurnDone: true, activity.TurnFailed: false, activity.TurnAborted: false,
	} {
		t.Run(string(outcome), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := session.NewRouter(session.RouterConfig{})
				defer r.Shutdown()
				r.InjectSession("dashboard:direct:host:general", session.NewTestProcess())
				sched := cron.NewScheduler(cron.SchedulerConfig{MaxJobs: 1}, cron.SchedulerDeps{Router: expiredCron{}})
				if err := sched.Start(); err != nil {
					t.Fatal(err)
				}
				defer sched.Stop()
				job := &cron.Job{Schedule: "@every 2h", Prompt: "ping", Platform: "dashboard", ChatID: "c"}
				if err := sched.AddJob(job); err != nil {
					t.Fatal(err)
				}
				owed := CronCatchUp(sched)
				time.Sleep(2*time.Hour + time.Minute)
				if !owed("cron:"+job.ID) || owed("dashboard:direct:host:general") {
					t.Fatalf("owed: the job %v, a session %v; want only the job", owed("cron:"+job.ID), owed("dashboard:direct:host:general"))
				}
				CatchUpSink{ActivitySink: nopSink{}, Router: r, Sched: sched}.RecordTurn("dashboard:direct:host:general", "", outcome)
				time.Sleep(10 * time.Minute)
				if ran := !owed("cron:" + job.ID); ran != want {
					t.Errorf("caught up = %v, want %v", ran, want)
				}
			})
		})
	}
}
