package wireup

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/bgtask"
	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/cron"
	"github.com/naozhi/naozhi/internal/monitor/health"
	"github.com/naozhi/naozhi/internal/session"
	"github.com/naozhi/naozhi/internal/session/sessionview"
	"github.com/naozhi/naozhi/internal/sysession"
)

func TestSessionFactFailure(t *testing.T) {
	tests := []struct {
		name   string
		snap   session.SessionSnapshot
		failed bool
	}{
		{"idle", session.SessionSnapshot{State: "ready"}, false},
		{"reclaimed for idling", session.SessionSnapshot{State: "ready", DeathReason: session.DeathReasonIdleTimeout}, false},
		{"evicted", session.SessionSnapshot{State: "dead", DeathReason: session.DeathReasonEvicted}, false},
		{"clean CLI exit", session.SessionSnapshot{State: "dead", DeathReason: "cli_exited"}, false},
		{"killed by naozhi", session.SessionSnapshot{State: "dead", DeathReason: "killed"}, false},
		{"stopped by the user", session.SessionSnapshot{State: "dead", DeathReason: session.DeathReasonStopped}, false},
		{"shim lost", session.SessionSnapshot{State: "dead", DeathReason: "shim_eof"}, true},
		{"watchdog", session.SessionSnapshot{State: "ready", DeathReason: "no_output_timeout"}, true},
		{"kill -9", session.SessionSnapshot{State: "dead", DeathReason: "cli_exited_code_-1"}, true},
		{"startup failures", session.SessionSnapshot{State: "dead", StartupFailure: &sessionview.StartupFailureView{Class: "auth", Streak: 2}}, true},
		{"resume dropped only", session.SessionSnapshot{State: "dead", StartupFailure: &sessionview.StartupFailureView{NewSession: true}}, false},
		{"API error reply", session.SessionSnapshot{State: "ready", LastResponse: "API Error: 403 permission_error"}, true},
		{"prose about an API error", session.SessionSnapshot{State: "ready", LastResponse: "The API Error: 403 you saw means…"}, false},
		{"API error mid-turn", session.SessionSnapshot{State: "running", LastResponse: "API Error: 429 rate_limit"}, false},
		// The CLI's own is_error: "Request timed out" has no envelope prefix.
		{"turn the CLI reported failed", session.SessionSnapshot{State: "ready", LastTurnFailed: true, LastTurnError: "Request timed out"}, true},
		{"failed turn's retry running", session.SessionSnapshot{State: "running", LastTurnFailed: true, LastTurnError: "Request timed out"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.snap.Key = "dashboard:direct:x:general"
			f := sessionFact(tt.snap, nil, "")
			if got := f.Failed != ""; got != tt.failed {
				t.Errorf("failed = %v (%q), want %v", got, f.Failed, tt.failed)
			}
		})
	}
}

// TestSessionFactTurnAtMillis: TurnAt is at the millisecond, as LastActive
// is. Custody's sidecar may hold a failure named by LastActive (unix ms)
// before an upgrade; a TurnAt with the nanoseconds the session keeps would
// never equal it, and the same failure would count again after the restart.
func TestSessionFactTurnAtMillis(t *testing.T) {
	// Before Snapshot, whose lazy default registration would make the
	// package's own registration panic in a later test.
	RegisterCLIBackends()
	r := session.NewRouter(session.RouterConfig{})
	s := r.InjectSession("task:x", nil)
	at := time.Date(2026, 11, 8, 10, 0, 0, 123456789, time.UTC)
	s.SetLastTurnAtForTest(at)
	f := sessionFact(s.Snapshot(), s, "")
	if want := time.UnixMilli(at.UnixMilli()); !f.TurnAt.Equal(want) || !f.TurnAt.Equal(f.LastActive) {
		t.Errorf("TurnAt = %v, want %v (LastActive %v)", f.TurnAt, want, f.LastActive)
	}
	if f := sessionFact(session.SessionSnapshot{Key: "task:y"}, nil, ""); !f.TurnAt.IsZero() {
		t.Errorf("no turn: TurnAt = %v, want zero", f.TurnAt)
	}
}

// TestFactInconclusive: only a turn or a run that ended normally, having done
// something, is a sign that what failed it before is over.
func TestFactInconclusive(t *testing.T) {
	daemon := func(run *sysession.DaemonRun) health.Fact {
		return daemonFact(sysession.DaemonStatus{Name: "d", Enabled: true, LastRun: run})
	}
	job := func(j cron.Job) health.Fact {
		j.ID, j.Schedule = "j", "0 * * * *"
		return cronFact(j, false, time.Time{}, time.Time{}, time.Time{})
	}
	sess := func(s session.SessionSnapshot) health.Fact {
		s.Key, s.State = "task:x", "ready"
		return sessionFact(s, nil, "")
	}
	for name, tt := range map[string]struct {
		fact health.Fact
		want bool
	}{
		"turn done":                       {sess(session.SessionSnapshot{}), false},
		"turn stopped":                    {sess(session.SessionSnapshot{LastTurnAborted: true}), true},
		"session stopped":                 {sess(session.SessionSnapshot{DeathReason: session.DeathReasonStopped}), true},
		"session reclaimed":               {sess(session.SessionSnapshot{DeathReason: session.DeathReasonIdleTimeout}), false},
		"job done":                        {job(cron.Job{}), false},
		"job held back by the budget":     {job(cron.Job{LastError: "budget", LastErrorClass: cron.ErrClassBudgetExceeded}), true},
		"daemon did something":            {daemon(&sysession.DaemonRun{Stats: map[string]int64{"acted": 1}}), false},
		"daemon had nothing to do":        {daemon(&sysession.DaemonRun{Stats: map[string]int64{"examined": 3}}), true},
		"daemon failed below the breaker": {daemon(&sysession.DaemonRun{ErrorClass: sysession.DaemonErrorClassUpstream}), true},
		"daemon not run since the start":  {daemon(nil), true},
	} {
		if tt.fact.Failed != "" || tt.fact.Inconclusive != tt.want {
			t.Errorf("%s: failed = %q, inconclusive = %v, want %v", name, tt.fact.Failed, tt.fact.Inconclusive, tt.want)
		}
	}
}

func TestRemoteFact(t *testing.T) {
	var row map[string]any
	if err := json.Unmarshal([]byte(`{"key":"dashboard:direct:x:general","state":"ready","workspace":"/srv/app",
		"user_label":"Fix CI","last_response":"done","last_active":1762246800000}`), &row); err != nil {
		t.Fatal(err)
	}
	f, ok := remoteFact("mini", false, row)
	if !ok || f.ID != "mini/dashboard:direct:x:general" || f.Node != "mini" || f.Dir != "/srv/app" || f.Register {
		t.Fatalf("fact = %+v, %v", f, ok)
	}
	if e := f.Index; e == nil || e.Key != "dashboard:direct:x:general" || e.Node != "mini" || e.Title != "Fix CI" || e.Result != "done" || !e.LastActive.Equal(f.LastActive) {
		t.Errorf("index = %+v", f.Index)
	}
}

// The task whose quiet health judges is the first open one while a turn
// waits on it; once the turn is over a Bash or a Monitor is a server or a
// watch running, open (后台中) but never stalled.
func TestWatchedTask(t *testing.T) {
	bash := bgtask.Task{ID: "b1", Kind: bgtask.KindBash, Summary: "npm run dev"}
	mon := bgtask.Task{ID: "m1", Kind: bgtask.KindMonitor, Summary: "watch CI"}
	agent := bgtask.Task{ID: "a1", Kind: bgtask.KindAgent, Summary: "review"}
	tests := []struct {
		name    string
		tasks   []bgtask.Task
		running bool
		want    string
	}{
		{"none", nil, true, ""},
		{"a Bash in a turn", []bgtask.Task{bash}, true, "b1"},
		{"a Bash in an idle session", []bgtask.Task{bash}, false, ""},
		{"a Monitor in an idle session", []bgtask.Task{mon}, false, ""},
		{"an agent after a Bash", []bgtask.Task{bash, agent}, false, "a1"},
	}
	for _, tt := range tests {
		got := ""
		if task := watchedTask(bgtask.State{Tasks: tt.tasks}, tt.running); task != nil {
			got = task.ID
		}
		if got != tt.want {
			t.Errorf("%s: watchedTask = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestFinishedTask(t *testing.T) {
	start := clievent.EventEntry{Type: clievent.KindTaskStart, TaskID: "b1", TaskType: "local_bash", Summary: "sleep 300", Time: 2000}
	done := clievent.EventEntry{Type: clievent.KindTaskDone, TaskID: "b1", Status: "completed", Time: 3000}
	text := func(s string) clievent.EventEntry {
		return clievent.EventEntry{Type: clievent.KindText, Detail: s, Time: 3100}
	}
	result := clievent.EventEntry{Type: clievent.KindResult, Time: 3200}
	user := clievent.EventEntry{Type: clievent.KindUser, Summary: "还有一件事"}
	custody := clievent.EventEntry{Type: clievent.KindUser, Summary: "继续", Source: clievent.SourceCustody}
	tests := []struct {
		name      string
		entries   []clievent.EventEntry
		want      string
		wantReply string
	}{
		{"still running", []clievent.EventEntry{start, text("在后台跑"), result}, "", ""},
		{"ended, its turn not over", []clievent.EventEntry{start, result, done, text("跑完了")}, "", ""},
		{"ended and answered", []clievent.EventEntry{start, result, done, text("\n  跑完了：3 个文件  \n细节"), result}, "sleep 300", "跑完了：3 个文件"},
		{"a turn before the end does not count", []clievent.EventEntry{start, text("在跑"), result, done}, "", ""},
		{"the user wrote while it ran", []clievent.EventEntry{start, result, user, done, text("跑完了"), result}, "", ""},
		{"the user wrote after its end", []clievent.EventEntry{start, result, done, user, text("跑完了"), result}, "", ""},
		{"the user wrote after the reply", []clievent.EventEntry{start, result, done, text("跑完了"), result, user}, "", ""},
		{"its start out of the window", []clievent.EventEntry{user, result, done, text("跑完了"), result}, "", ""},
		{"a message before its start", []clievent.EventEntry{user, start, result, done, text("跑完了"), result}, "sleep 300", "跑完了"},
		{"custody is not the user", []clievent.EventEntry{start, result, custody, done, text("跑完了"), result}, "sleep 300", "跑完了"},
	}
	for _, tt := range tests {
		task, reply := finishedTask(tt.entries)
		name := ""
		if task != nil {
			name = task.Name
		}
		if name != tt.want || reply != tt.wantReply {
			t.Errorf("%s: finishedTask = %q, %q; want %q, %q", tt.name, name, reply, tt.want, tt.wantReply)
		}
	}
}

func TestCronFact(t *testing.T) {
	now := time.Date(2026, 11, 4, 10, 30, 0, 0, time.UTC)
	ranAt := now.Add(-210 * time.Minute) // three hourly ticks ago
	tests := []struct {
		name    string
		job     cron.Job
		running bool
		since   time.Time
		failed  bool
		missed  bool
	}{
		{"never failed", cron.Job{}, false, time.Time{}, false, false},
		{"manually paused", cron.Job{Paused: true, LastError: "x", LastErrorClass: cron.ErrClassTurnFailed}, false, time.Time{}, false, false},
		{"auto-paused", cron.Job{Paused: true, PausedReason: cron.PausedReasonAutoFailures}, false, time.Time{}, true, false},
		{"last run failed", cron.Job{LastError: "boom", LastErrorClass: cron.ErrClassTurnFailed}, false, time.Time{}, true, false},
		{"last run skipped", cron.Job{LastError: "busy", LastErrorClass: cron.ErrClassOverlapSkipped}, false, time.Time{}, false, false},
		{"held back by the day's budget", cron.Job{LastRunAt: ranAt, LastError: "budget", LastErrorClass: cron.ErrClassBudgetExceeded}, false, time.Time{}, false, false},
		{"ticks went by without a run", cron.Job{LastRunAt: ranAt}, false, time.Time{}, false, true},
		{"a long run is not a miss", cron.Job{LastRunAt: ranAt}, true, time.Time{}, false, false},
		{"ticks slept through are not a miss", cron.Job{LastRunAt: ranAt}, false, now.Add(-45 * time.Minute), false, false},
	}
	for _, tt := range tests {
		tt.job.ID, tt.job.Schedule = "j", "0 * * * *"
		f := cronFact(tt.job, tt.running, now, time.Time{}, tt.since)
		if got := f.Failed != ""; got != tt.failed {
			t.Errorf("%s: failed = %v (%q), want %v", tt.name, got, f.Failed, tt.failed)
		}
		if got := !f.Missed.IsZero(); got != tt.missed {
			t.Errorf("%s: missed = %v (%v), want %v", tt.name, got, f.Missed, tt.missed)
		}
		if f.Kind != health.KindCron || f.ID != "cron:j" {
			t.Errorf("%s: fact = %+v", tt.name, f)
		}
	}
}

// TestCronFactErrText: a cron run's recorded error, led by its cause in
// words, still classifies as the backend's own text does.
func TestCronFactErrText(t *testing.T) {
	for _, tc := range []struct {
		lastError string
		want      health.ErrorClass
	}{
		{"执行失败（凭证已过期） · API Error: Could not load AWS credentials · Could not load credentials from any providers. Check or refresh your AWS credentials and try again.", health.ErrCredentialExpired},
		{"执行失败（模型拒绝了本次请求） · API Error: Opus 5.5's safeguards flagged this session (https://www.anthropic.com/legal/aup). You may be seeing this for the first time.", health.ErrRefusal},
		{"执行失败（连接模型服务超时或网络异常） · API Error: The response stopped arriving. The response above may be incomplete.", health.ErrNetwork},
		{"执行未完成（已达到最大执行步数） · (error_max_turns)", health.ErrOther},
	} {
		f := cronFact(cron.Job{ID: "j", Schedule: "0 * * * *", LastError: tc.lastError, LastErrorClass: cron.ErrClassTurnFailed}, false, time.Time{}, time.Time{}, time.Time{})
		if got := health.Classify(f.ErrText); got != tc.want {
			t.Errorf("%q: class = %q, want %q", tc.lastError, got, tc.want)
		}
	}
}
