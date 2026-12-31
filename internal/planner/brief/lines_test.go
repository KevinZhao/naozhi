package brief

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/monitor/health"
	"github.com/naozhi/naozhi/internal/notify"
	"github.com/naozhi/naozhi/internal/planner/activity"
	"github.com/naozhi/naozhi/internal/planner/custody"
	"github.com/naozhi/naozhi/internal/planner/journal"
	"github.com/naozhi/naozhi/internal/planner/note"
	"github.com/naozhi/naozhi/internal/planner/task"
	"github.com/naozhi/naozhi/internal/sessionkey"
)

func (f *fixture) custody(ts time.Time, unit, event string, reason custody.Reason) {
	f.t.Helper()
	data, _ := json.Marshal(note.CustodyData{Event: event, Reason: string(reason)})
	if err := f.j.Append(journal.Entry{TS: ts, Kind: journal.KindCustody, Unit: unit, Data: data}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) turn(ts time.Time, unit, ws string, outcome activity.TurnOutcome) {
	f.t.Helper()
	data, _ := json.Marshal(activity.Turn{Outcome: outcome})
	if err := f.j.Append(journal.Entry{TS: ts, WS: ws, Kind: journal.KindTurn, Unit: unit, Data: data}); err != nil {
		f.t.Fatal(err)
	}
}

// What the brief makes of a unit. Finished only by a turn's end the journal
// recorded: such a session is one the morning tidy has the Planner look at
// (the brief itself lists results not looked at, which the 任务 list
// knows). Failed with what custody did, recovered no longer failed; the
// cron jobs whose result changed; a Midway credential running out before
// 09:00; what waits on the user listed, the errors counted.
func TestBriefLines(t *testing.T) {
	const s, dd = "dashboard:direct:a:general", "dashboard:direct:d:general"
	snap := func(state health.State) health.Snapshot {
		return health.Snapshot{At: at(3, 9, 0), Units: []health.Unit{{ID: s, Kind: health.KindSession, Workspace: "ws1", State: state, LastActive: at(3, 1, 0)}}}
	}
	// moved is the morning tidy's line of a session of the user's that got
	// somewhere, last at hhmm on 11-02.
	moved := func(unit, ws, hhmm string) string {
		if ws != "" {
			ws = " · 工作区 " + ws
		}
		return "\n- " + unit + ws + " · 你开的 · 最后输出 11-02 " + hhmm + "\n"
	}
	tests := []struct {
		name  string
		setup func(f *fixture)
		// want and notWant are of the brief; tidy is what the morning tidy
		// lists, nil for a morning with no session to look at.
		want    []string
		notWant []string
		tidy    []string
	}{
		{"a restart dates no turn", func(f *fixture) {
			// Only the snapshot's last activity, as a restart leaves it.
			f.snap = snap(health.Idle)
		}, nil, nil, nil},
		{"a dispatched task stopped or failed did not finish", func(f *fixture) {
			for _, id := range []string{"task:a", "task:b"} {
				f.turn(at(2, 20, 0), id, "ws1", activity.TurnDone)
			}
			f.tasks = []task.Task{
				{ID: "task:a", Kind: task.KindSession, Title: "停了的", State: task.Done, By: task.ByUser, Why: task.StoppedWhy, Retired: at(2, 21, 0)},
				{ID: "task:b", Kind: task.KindSession, Title: "挂了的", State: task.Failed, Retired: at(2, 21, 0)},
			}
		}, nil, nil, nil},
		// Every turn's end is on record, however short: a reconcile a minute
		// apart never saw this one running.
		{"a reply shorter than a reconcile", func(f *fixture) {
			f.turn(at(2, 22, 0), s, "ws1", activity.TurnDone)
			f.snap = snap(health.Idle)
		}, nil, nil, []string{"有新输出的会话（1 个）", moved(s, "ws1", "22:00")}},
		// A local session is counted from its turns, not sampled: a
		// transition with no turn's end recorded is no finish, and one with
		// it is the same finish once.
		{"a local session's sampled transition alone", func(f *fixture) {
			f.health(at(2, 22, 0), s, "ws1", health.Active, health.Idle, health.KindSession, "")
			f.snap = snap(health.Idle)
		}, nil, nil, nil},
		{"turns of one session, sampled or not, are one finish", func(f *fixture) {
			f.health(at(2, 21, 0), s, "ws1", health.Idle, health.Active, health.KindSession, "")
			f.turn(at(2, 21, 30), s, "ws1", activity.TurnDone)
			f.health(at(2, 22, 0), s, "ws1", health.Active, health.Idle, health.KindSession, "")
			f.turn(at(2, 22, 10), s, "ws1", activity.TurnDone)
			f.turn(at(2, 22, 10), s, "ws1", activity.TurnDone) // the same end written twice
			f.snap = snap(health.Idle)
		}, nil, nil, []string{"有新输出的会话（1 个）", moved(s, "ws1", "22:10")}},
		{"a turn stopped is no finish", func(f *fixture) {
			f.turn(at(2, 22, 0), s, "ws1", activity.TurnAborted)
			f.snap = snap(health.Idle)
		}, nil, nil, nil},
		// The last word is a failure health has not confirmed yet.
		{"a turn failed after the answer", func(f *fixture) {
			f.turn(at(2, 22, 0), s, "ws1", activity.TurnDone)
			f.turn(at(2, 22, 5), s, "ws1", activity.TurnFailed)
			f.snap = snap(health.Idle)
		}, nil, nil, nil},
		{"answered again after a failed turn", func(f *fixture) {
			f.turn(at(2, 22, 0), s, "ws1", activity.TurnFailed)
			f.turn(at(2, 22, 5), s, "ws1", activity.TurnDone)
			f.snap = snap(health.Idle)
		}, nil, nil, []string{moved(s, "ws1", "22:05")}},
		// What custody sends on its own (an answer it gave, a nudge) ends
		// turns like the user's: the session is one finish, at its last.
		{"custody's own sends are turns like any", func(f *fixture) {
			f.turn(at(2, 22, 0), s, "ws1", activity.TurnDone)
			f.custody(at(2, 22, 10), s, "sent", custody.ReasonSuggested)
			f.turn(at(2, 22, 11), s, "ws1", activity.TurnDone)
			f.snap = snap(health.Idle)
		}, []string{"\n托管：代答 1 次\n"}, nil, []string{"有新输出的会话（1 个）", moved(s, "ws1", "22:11")}},
		{"recovered after custody's retries", func(f *fixture) {
			f.turn(at(2, 22, 50), s, "ws1", activity.TurnDone)
			f.turn(at(2, 22, 58), s, "ws1", activity.TurnFailed)
			f.health(at(2, 23, 0), s, "ws1", health.Active, health.Failed, health.KindSession, health.ErrNetwork)
			f.custody(at(2, 23, 1), s, "sent", custody.ReasonRetry)
			f.turn(at(2, 23, 2), s, "ws1", activity.TurnFailed) // the first retry failed too
			f.custody(at(2, 23, 3), s, "sent", custody.ReasonRetry)
			f.health(at(2, 23, 4), s, "ws1", health.Failed, health.Active, health.KindSession, "")
			f.turn(at(2, 23, 6), s, "ws1", activity.TurnDone)
			f.health(at(2, 23, 6), s, "ws1", health.Active, health.Idle, health.KindSession, "")
			f.snap = snap(health.Idle)
		}, []string{"\n托管：重试 2 次（恢复 1、停下 0）\n"}, []string{"失败的"}, []string{moved(s, "ws1", "23:06")}},
		{"recovered by a retry too short to be seen active", func(f *fixture) {
			f.health(at(2, 23, 0), s, "ws1", health.Active, health.Failed, health.KindSession, health.ErrNetwork)
			f.custody(at(2, 23, 1), s, "sent", custody.ReasonRetry)
			f.turn(at(2, 23, 2), s, "ws1", activity.TurnDone)
			f.health(at(2, 23, 2), s, "ws1", health.Failed, health.Idle, health.KindSession, "")
			f.snap = snap(health.Idle)
		}, []string{"\n托管：重试 1 次（恢复 1、停下 0）\n"}, []string{"失败的"}, []string{moved(s, "ws1", "23:02")}},
		{"a retry that failed again", func(f *fixture) {
			f.health(at(2, 23, 0), s, "ws1", health.Active, health.Failed, health.KindSession, health.ErrNetwork)
			f.custody(at(2, 23, 1), s, "sent", custody.ReasonRetry)
			f.turn(at(2, 23, 2), s, "ws1", activity.TurnFailed)
			f.snap = snap(health.Failed)
		}, []string{"### 失败的（1）\n", "\n托管：重试 1 次（恢复 0、停下 0）\n"}, nil, nil},
		{"recovered by itself, not finished since", func(f *fixture) {
			f.health(at(2, 23, 0), s, "ws1", health.Active, health.Failed, health.KindSession, health.ErrNetwork)
			f.health(at(2, 23, 6), s, "ws1", health.Failed, health.Idle, health.KindSession, "")
			f.snap = snap(health.Idle)
		}, nil, []string{"失败的", "托管："}, nil},
		// Put away, a session is in no snapshot: the journal has the word.
		{"recovered, then put away", func(f *fixture) {
			f.turn(at(2, 20, 0), "task:a", "ws1", activity.TurnFailed)
			f.health(at(2, 20, 1), "task:a", "ws1", health.Active, health.Failed, health.KindSession, health.ErrNetwork)
			f.custody(at(2, 20, 2), "task:a", "sent", custody.ReasonRetry)
			f.turn(at(2, 21, 0), "task:a", "ws1", activity.TurnDone)
		}, []string{"\n托管：重试 1 次（恢复 1、停下 0）\n"}, []string{"失败的"}, []string{"\n- task:a · 工作区 ws1 · 派出的 · 最后输出 11-02 21:00\n"}},
		{"failed after an answer, then put away", func(f *fixture) {
			f.turn(at(2, 19, 0), "task:a", "ws1", activity.TurnDone)
			f.health(at(2, 20, 0), "task:a", "ws1", health.Active, health.Failed, health.KindSession, health.ErrNetwork)
		}, []string{"### 失败的（1）\n"}, nil, nil},
		{"recovered, failed again, then put away", func(f *fixture) {
			f.health(at(2, 20, 0), "task:a", "ws1", health.Active, health.Failed, health.KindSession, health.ErrNetwork)
			f.turn(at(2, 21, 0), "task:a", "ws1", activity.TurnDone)
			f.turn(at(2, 21, 5), "task:a", "ws1", activity.TurnFailed)
		}, []string{"### 失败的（1）\n"}, nil, nil},
		{"custody stopped", func(f *fixture) {
			f.health(at(2, 23, 0), s, "ws1", health.Active, health.Failed, health.KindSession, health.ErrNetwork)
			f.custody(at(2, 23, 1), s, "sent", custody.ReasonRetry)
			f.custody(at(2, 23, 9), s, "stopped", "")
			f.snap = snap(health.Failed)
		}, []string{"· 11/2 23:00 · 网络断了 · 托管已停\n", "\n托管：重试 1 次（恢复 0、停下 1）\n"}, nil, nil},
		// A chat started in the default directory belongs to no workspace:
		// still the user's, listed by name; naozhi's own units are not.
		{"no workspace, failed", func(f *fixture) {
			f.health(at(2, 23, 0), dd, "", health.Active, health.Failed, health.KindSession, health.ErrNetwork)
			f.snap = health.Snapshot{At: at(3, 9, 0), Units: []health.Unit{{ID: dd, Kind: health.KindSession, State: health.Failed}}}
		}, []string{"### 失败的（1）\n- [" + dd + "](#session=dashboard%3Adirect%3Ad%3Ageneral) · 11/2 23:00 · 网络断了\n"}, nil, nil},
		{"no workspace, finished", func(f *fixture) {
			f.turn(at(2, 22, 0), dd, "", activity.TurnDone)
		}, nil, nil, []string{moved(dd, "", "22:00")}},
		{"no workspace, naozhi's own", func(f *fixture) {
			f.health(at(2, 22, 0), "cron:orphan", "", health.Active, health.Failed, health.KindCron, health.ErrNetwork)
			f.health(at(2, 22, 0), "cron:orphan", "", health.Active, health.Idle, health.KindCron, "")
			f.turn(at(2, 22, 0), "cron:orphan", "", activity.TurnDone)
			for _, id := range []string{sessionkey.PlannerMainKey, sessionkey.ScratchKeyPrefix + "x", sessionkey.SysKeyPrefix + "gc"} {
				f.health(at(2, 22, 0), id, "", health.Active, health.Failed, health.KindSession, health.ErrNetwork)
				f.health(at(2, 23, 0), id+"2", "", health.Active, health.Idle, health.KindSession, "")
				f.turn(at(2, 23, 0), id+"2", "", activity.TurnDone)
			}
		}, nil, []string{"失败的"}, nil},
		{"rate limited", func(f *fixture) {
			f.health(at(2, 23, 0), s, "ws1", health.Active, health.Failed, health.KindSession, health.ErrRateLimit)
			f.snap = snap(health.Failed)
		}, []string{"· 11/2 23:00 · 限流，托管不重试\n"}, []string{"托管："}, nil},
		{"answered for the user", func(f *fixture) {
			f.custody(at(2, 23, 1), s, "sent", custody.ReasonSuggested)
		}, []string{"\n托管：代答 1 次\n"}, nil, nil},
		{"routine results", func(f *fixture) {
			f.routines = []Routine{
				{Unit: "cron:bill", At: at(3, 8, 20), Changed: true, FirstLine: "本月 *$130*"},
				{Unit: "cron:sps", At: at(3, 8, 0), Changed: false},
			}
		}, []string{"### 例行任务有变化（1）\n- 账单 · 11/3 08:20 · 本月 ＊＄130＊\n- 另有 1 个例行任务结果没变\n"}, nil, nil},
		{"routine results unchanged", func(f *fixture) {
			f.routines = []Routine{{Unit: "cron:sps", At: at(3, 8, 0)}}
		}, []string{"\n例行任务 1 个，结果都没变\n"}, []string{"例行任务有变化"}, nil},
		{"Midway runs out this morning", func(f *fixture) {
			f.midway = at(3, 8, 50)
		}, []string{"\nMidway 凭证 08:50 到期，先 mwinit 再开始\n"}, nil, nil},
		{"Midway already out", func(f *fixture) {
			f.midway = at(2, 22, 0)
		}, []string{"\nMidway 凭证已于 11/2 22:00 过期，先 mwinit 再开始\n"}, nil, nil},
		{"Midway good until the afternoon", func(f *fixture) {
			f.midway = at(3, 15, 0)
		}, nil, []string{"Midway"}, nil},
		// What waits on the user's say is listed, each by itself, one with
		// no session to open linked to its card; the failures still open
		// are counted, under the word the left column has for them.
		{"what waits on the user is listed", func(f *fixture) {
			f.inbox = append(f.inbox,
				notify.Item{Kind: notify.KindQuestion, State: notify.StateOpen, Unit: s, Source: "custody:stopped:" + s, Title: "托管已停", Created: at(3, 8, 0)},
				notify.Item{ID: "in_d1", Kind: notify.KindDecision, State: notify.StateOpen, Source: "d", Title: "要不要合", Created: at(3, 7, 0)},
				notify.Item{Kind: notify.KindNotice, State: notify.StateOpen, Source: "n", Title: "一条通知", Created: at(3, 8, 0)})
		}, []string{"以来：要你定 2 · 失败 1 · 通知 1\n\n### 要你定的（2）\n- [要不要合](#planner&item=in_d1) · 已等 1 小时\n" +
			"- [托管已停](#session=dashboard%3Adirect%3Aa%3Ageneral) · 已等 30 分钟\n\n「要你处理」里有 1 条失败\n\n### 通知（1）\n"},
			[]string{"未关闭的错误", "见左栏", "等你 ", "出错"}, nil},
		{"only errors", func(f *fixture) {}, []string{"以来：失败 1\n\n「要你处理」里有 1 条失败\n"}, []string{"要你定", "出错"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			// Something to report in every case, so the brief is sent.
			f.inbox = []notify.Item{{Kind: notify.KindError, State: notify.StateOpen, Source: "x", Title: "另一个错误", Created: at(3, 8, 0)}}
			tt.setup(f)
			f.now = at(3, 8, 30)
			// The Planner does not take the tidy: the brief goes out at once.
			td := &tidied{}
			b := f.tidyBriefer(td)
			b.cfg.Name = func(u string) string { return map[string]string{"cron:bill": "账单", "cron:sps": "容量"}[u] }
			b.Check()
			got := b.Recent(1)
			if len(got) != 1 {
				t.Fatal("no brief sent")
			}
			md := got[0].Markdown
			for _, w := range tt.want {
				if !strings.Contains(md, w) {
					t.Errorf("markdown lacks %q:\n%s", w, md)
				}
			}
			// A session's finishing is not the brief's to list any more.
			for _, w := range append([]string{"### 完成的", "你开的会话有新输出"}, tt.notWant...) {
				if strings.Contains(md, w) {
					t.Errorf("markdown has %q:\n%s", w, md)
				}
			}
			if len(tt.tidy) == 0 {
				if len(td.asked) != 0 {
					t.Errorf("the morning tidy has a session to look at:\n%s", td.asked[0])
				}
				return
			}
			if len(td.asked) != 1 {
				t.Fatalf("the morning tidy was asked for %d times, want once", len(td.asked))
			}
			for _, w := range tt.tidy {
				if !strings.Contains(td.asked[0], w) {
					t.Errorf("the morning tidy lacks %q:\n%s", w, td.asked[0])
				}
			}
		})
	}
}
