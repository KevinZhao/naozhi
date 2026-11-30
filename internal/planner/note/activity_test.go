package note

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/notify"
	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/journal"
)

// append writes one journal entry about unit at the rig's clock.
func (r *plannerRig) append(kind journal.Kind, unit string, data any) {
	r.t.Helper()
	b, err := json.Marshal(data)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.j.Append(journal.Entry{TS: r.now, Kind: kind, Unit: unit, Data: b}); err != nil {
		r.t.Fatal(err)
	}
}

// A line's activity is what the journal holds of its sessions and of the
// line itself, each kind in the user's words, the latest first; what was
// done on other sessions and other lines is not among it, nor what is no
// one's doing (a health transition, a switch turned, a message held back).
func TestActivity(t *testing.T) {
	r := newPlannerRig(t)
	const a, b, other = "task:aaaaaaaaaaaa", "dashboard:direct:u:general", "task:cccccccccccc"
	const line = "cost"
	dispatched := r.now.Add(-time.Hour)
	reported := r.now.Add(75 * time.Minute)
	r.n = New(Config{
		Journal: r.j,
		Now:     func() time.Time { return r.now },
		Item: func(id string) (string, bool) {
			return map[string]string{"in_ask": "金额按哪个口径", "in_planner": "要不要顺手清理", "in_other": "别的事的提问",
				"in_line": "多出的实例退不退", "in_trip": "航班改不改签"}[id], true
		},
		About: func(id string) string {
			return map[string]string{"in_planner": a, "in_other": other}[id]
		},
		Dispatched: func(key string) time.Time {
			if key == a {
				return dispatched
			}
			return time.Time{}
		},
		Reports: func(key string) []time.Time {
			if key == a {
				return []time.Time{reported}
			}
			return nil
		},
	})
	step := func() { r.now = r.now.Add(10 * time.Minute) }
	state := "等报价"

	r.append(journal.KindFront, front.Unit(line), front.Change{Event: front.ChangeMade, Name: "费用跟踪"})
	step()
	r.append(journal.KindFront, front.Unit(line), front.Change{Event: front.ChangeSession, Sessions: []string{a}})
	step()
	if _, err := r.n.Write(a, "账单比上月多了三成", "账单第 3 行"); err != nil {
		t.Fatal(err)
	}
	step()
	r.append(journal.KindFront, front.Unit(line), front.Change{Event: front.ChangeUpdate, State: &state, Decision: "按账单口径"})
	step()
	r.append(journal.KindNotify, a, map[string]string{"event": "open", "id": "in_ask", "kind": "question"})
	step()
	r.append(journal.KindNotify, a, map[string]string{"event": "close", "id": "in_ask", "kind": "question", "closed_by": "user"})
	step()
	// The Planner's own question about a session of the line, and one
	// about another line's session.
	r.append(journal.KindNotify, "planner:main", map[string]string{"event": "open", "id": "in_planner", "kind": "decision"})
	r.append(journal.KindNotify, "planner:main", map[string]string{"event": "open", "id": "in_other", "kind": "decision"})
	step()
	// The Planner's question about the line itself (D151), of no session,
	// and one about another line.
	r.append(journal.KindNotify, "planner:main", map[string]string{"event": "open", "id": "in_line", "kind": "question", "source": front.AskSource(line)})
	r.append(journal.KindNotify, "planner:main", map[string]string{"event": "open", "id": "in_trip", "kind": "question", "source": front.AskSource("trip")})
	step()
	r.append(journal.KindNotify, "planner:main", map[string]string{"event": "close", "id": "in_line", "kind": "question", "source": front.AskSource(line), "closed_by": "user"})
	step()
	r.append(journal.KindCustody, a, CustodyData{Event: "sent", Reason: "出错重试", N: 2})
	step()
	r.append(journal.KindFront, front.Unit(line), front.Change{Event: front.ChangeItem, Item: "i1234567", Text: "复核金额", By: string(front.FromReport)})
	step()
	r.append(journal.KindFront, front.Unit(line), front.Change{Event: front.ChangeItemDone, Item: "i1234567", Text: "复核金额", By: front.ByUser})
	step()
	r.append(journal.KindNotify, a, map[string]string{"event": "task_state", "id": a, "state": "done", "by": "report"})
	step()
	r.append(journal.KindReap, a, map[string]string{"event": "reaped", "key": a})
	step()
	r.append(journal.KindFront, front.Unit(line), front.Change{Event: front.ChangeHanded, Text: "那几台还在吗"})
	step()
	r.append(journal.KindFront, front.Unit(line), front.Change{Event: front.ChangeClosed, By: front.ByUser})

	// Not the line's: another line's writes, another session's notes and
	// marks. Nobody's doing: a health transition, custody's switch and a
	// message it held back, a worktree removed, a push.
	r.append(journal.KindFront, front.Unit("trip"), front.Change{Event: front.ChangeMade, Name: "出差"})
	// A question that expired says why it closed.
	r.append(journal.KindNotify, "planner:main", map[string]string{"event": "close", "id": "in_trip", "kind": "question", "source": front.AskSource("trip"), "closed_by": "auto", "reason": "Planner 就这件事重新问了"})
	r.append(journal.KindNotify, other, map[string]string{"event": "task_state", "id": other, "state": "done", "by": "user"})
	r.append(journal.KindCustody, other, CustodyData{Event: "sent", Reason: "出错重试", N: 1})
	if _, err := r.n.Write(other, "别的事的旁注", ""); err != nil {
		t.Fatal(err)
	}
	r.append(journal.KindHealth, a, map[string]string{"from": "active", "to": "waiting"})
	r.append(journal.KindCustody, a, CustodyData{Event: "on", By: "auto"})
	r.append(journal.KindCustody, a, CustodyData{Event: "deferred", Reason: "你在看"})
	r.append(journal.KindReap, a, map[string]string{"event": "worktree", "key": a})
	r.append(journal.KindNotify, a, map[string]string{"event": "push", "id": "in_ask"})
	r.append(journal.KindNote, a, PlannerData{Event: EventProgress, ID: "p1", Text: "第 2 阶段", Run: "r1"})
	step()

	got := r.n.Activity([]string{a, b}, line, r.now)
	var lines []string
	for _, x := range got {
		l := string(x.Kind) + " | " + x.Text
		if x.Why != "" {
			l += " | " + x.Why
		}
		if x.Key != "" {
			l += " @" + x.Key
		}
		lines = append(lines, l)
	}
	want := []string{
		"ledger | 你结束了这件事",
		"handed | 这件事没有能接着聊的会话，你的话交给了 Planner 续派 | 那几台还在吗",
		"reap | 做完后收起了会话，记录还在 @" + a,
		"task | 标为已完成（会话汇报完成） @" + a,
		"ledger | 了结一条未了：复核金额（你划掉）",
		"ledger | 记一条未了：复核金额（会话汇报留下的）",
		"custody | 托管替你发了一条消息（出错重试） · 第 2 次 @" + a,
		"ask | 你处理了提问 | 多出的实例退不退",
		"report | 会话向 Planner 汇报 @" + a,
		"ask | 提问：多出的实例退不退",
		"ask | 待你决定：要不要顺手清理 @" + a,
		"ask | 你处理了提问 | 金额按哪个口径 @" + a,
		"ask | 提问：金额按哪个口径 @" + a,
		"ledger | Planner 更新台账：现状：等报价；定了：按账单口径",
		"note | 账单比上月多了三成 | 账单第 3 行 @" + a,
		"ledger | 会话挂到这件事上 @" + a,
		"ledger | 建了这件事「费用跟踪」",
		"dispatch | Planner 派出了这个会话 @" + a,
	}
	if fmt.Sprint(lines) != fmt.Sprint(want) {
		t.Fatalf("activity =\n%s\nwant\n%s", joinLines(lines), joinLines(want))
	}
	ids := map[string]bool{}
	for _, x := range got {
		if x.ID == "" || ids[x.ID] {
			t.Errorf("act %q has no ID of its own: %q", x.Text, x.ID)
		}
		ids[x.ID] = true
		if x.Time.IsZero() {
			t.Errorf("act %q has no time", x.Text)
		}
	}

	// A line with no session yet has its own writes; another line's are its
	// own.
	got = r.n.Activity(nil, "trip", r.now)
	var trip []string
	for _, x := range got {
		trip = append(trip, x.Text+" | "+x.Why)
	}
	if want := []string{"建了这件事「出差」 | ", "已关闭（Planner 就这件事重新问了） | 航班改不改签", "提问：航班改不改签 | "}; !slices.Equal(trip, want) {
		t.Errorf("another line's activity = %q, want %q", trip, want)
	}
	// Past the window nothing is left, and with no journal nothing is read.
	if got := r.n.Activity([]string{a}, line, r.now.Add(ActivityWindow+3*time.Hour)); len(got) != 0 {
		t.Errorf("activity past the window = %+v", got)
	}
	if got := New(Config{}).Activity([]string{a}, line, r.now); got == nil || len(got) != 0 {
		t.Errorf("activity with no journal = %+v, want an empty list", got)
	}
}

// A session put on the line as it was dispatched is one act, the dispatch:
// the ledger's write of it is not listed beside it. One put there with no
// dispatch, or long after its own, is.
func TestActivityDispatchJoin(t *testing.T) {
	r := newPlannerRig(t)
	const a, b, c = "task:aaaaaaaaaaaa", "task:bbbbbbbbbbbb", "dashboard:direct:u:general"
	const line = "cost"
	start := r.now
	r.n = New(Config{
		Journal: r.j,
		Now:     func() time.Time { return r.now },
		Dispatched: func(key string) time.Time {
			return map[string]time.Time{a: start, b: start.Add(-time.Hour)}[key]
		},
	})
	r.now = start.Add(3 * time.Second)
	r.append(journal.KindFront, front.Unit(line), front.Change{Event: front.ChangeMade, Name: "费用跟踪"})
	r.append(journal.KindFront, front.Unit(line), front.Change{Event: front.ChangeSession, Sessions: []string{a}})
	r.append(journal.KindFront, front.Unit(line), front.Change{Event: front.ChangeSession, Sessions: []string{b}})
	r.append(journal.KindFront, front.Unit(line), front.Change{Event: front.ChangeSession, Sessions: []string{c}})
	r.now = r.now.Add(time.Minute)
	var lines []string
	for _, x := range r.n.Activity([]string{a, b, c}, line, r.now) {
		lines = append(lines, string(x.Kind)+" | "+x.Text+" @"+x.Key)
	}
	want := []string{
		"ledger | 建了这件事「费用跟踪」 @",
		"ledger | 会话挂到这件事上 @" + b,
		"ledger | 会话挂到这件事上 @" + c,
		"dispatch | Planner 派出了这个会话 @" + a,
		"dispatch | Planner 派出了这个会话 @" + b,
	}
	if fmt.Sprint(lines) != fmt.Sprint(want) {
		t.Fatalf("activity =\n%s\nwant\n%s", joinLines(lines), joinLines(want))
	}
}

func joinLines(lines []string) string {
	out := ""
	for _, l := range lines {
		out += "  " + l + "\n"
	}
	return out
}

// Entries journaled at one instant (a report leaving several items in one
// write) are told apart: each has an ID of its own, the same on every read.
func TestActivityIDsAtOneInstant(t *testing.T) {
	r := newPlannerRig(t)
	const line = "cost"
	for _, text := range []string{"问商务", "补发票", "对一遍九月"} {
		r.append(journal.KindFront, front.Unit(line), front.Change{Event: front.ChangeItem, Text: text})
	}
	r.now = r.now.Add(time.Minute)
	first := r.n.Activity(nil, line, r.now)
	if len(first) != 3 {
		t.Fatalf("activity = %+v", first)
	}
	ids := map[string]string{}
	for _, a := range first {
		if other, dup := ids[a.ID]; dup {
			t.Errorf("%q and %q share the ID %q", a.Text, other, a.ID)
		}
		ids[a.ID] = a.Text
	}
	for i, a := range r.n.Activity(nil, line, r.now.Add(time.Hour)) {
		if a.ID != first[i].ID || a.Text != first[i].Text {
			t.Errorf("entry %d read again = %q %q, was %q %q", i, a.ID, a.Text, first[i].ID, first[i].Text)
		}
	}
}

// The latest ActivityLimit are kept, the latest first.
func TestActivityLimit(t *testing.T) {
	r := newPlannerRig(t)
	const line = "cost"
	for i := range ActivityLimit + 5 {
		r.append(journal.KindFront, front.Unit(line), front.Change{Event: front.ChangeItem, Text: fmt.Sprintf("第 %d 条", i)})
		r.now = r.now.Add(time.Second)
	}
	got := r.n.Activity(nil, line, r.now)
	if len(got) != ActivityLimit {
		t.Fatalf("len = %d, want %d", len(got), ActivityLimit)
	}
	if got[0].Text != fmt.Sprintf("记一条未了：第 %d 条", ActivityLimit+4) || got[len(got)-1].Text != "记一条未了：第 5 条" {
		t.Errorf("first = %q, last = %q", got[0].Text, got[len(got)-1].Text)
	}
}

// What a write of the ledger reads as, field by field; a write that says
// nothing is no act.
func TestLedgerAct(t *testing.T) {
	s := func(v string) *string { return &v }
	for _, tc := range []struct {
		name string
		c    front.Change
		text string
		why  string
		none bool
	}{
		{name: "made with its fields", c: front.Change{Event: front.ChangeMade, Name: "出差", Next: s("订机票")}, text: "建了这件事「出差」", why: "下一步：订机票"},
		{name: "the user's edit", c: front.Change{Event: front.ChangeUpdate, By: front.ByUser, Waiting: s("")}, text: "你更新台账：不再等谁"},
		{name: "renamed and sessions put", c: front.Change{Event: front.ChangeUpdate, Name: "费用", Sessions: []string{"task:a", "task:b"}}, text: "Planner 更新台账：改名为「费用」；挂上 2 个会话"},
		{name: "reopened", c: front.Change{Event: front.ChangeReopened, State: s("接着做")}, text: "Planner 重新打开了这件事", why: "现状：接着做"},
		{name: "ended by the user", c: front.Change{Event: front.ChangeClosed, By: front.ByUser}, text: "你结束了这件事"},
		{name: "ended by the gateway, a line of its own", c: front.Change{Event: front.ChangeClosed, By: front.ByGateway}, text: "网关结束了这件事", why: "名下的会话都做完并看过，没有未了事项，三天没有动静"},
		{name: "an update of nothing", c: front.Change{Event: front.ChangeUpdate}, none: true},
		{name: "an event not known", c: front.Change{Event: "later"}, none: true},
	} {
		got, ok := ledgerAct(tc.c)
		if ok == tc.none || got.Text != tc.text || got.Why != tc.why {
			t.Errorf("%s: act = %+v (ok %v), want %q / %q", tc.name, got, ok, tc.text, tc.why)
		}
	}
}

// inboxClock is the inbox's clock read off the rig's.
type inboxClock struct{ r *plannerRig }

func (c inboxClock) Now() time.Time    { return c.r.now }
func (inboxClock) Mono() time.Duration { return 0 }

// A line's question the user settled by speaking, or by ending the line, is
// cleared from "要你处理" (notify.Settle, planner RFC D153): the line's
// activity, read off what the inbox itself journaled, is where it stays —
// what was asked, and why it closed.
func TestActivityKeepsSettledQuestion(t *testing.T) {
	r := newPlannerRig(t)
	inbox := notify.New(notify.Config{Clock: inboxClock{r}, Journal: r.j, System: func(string, string) error { return nil }})
	r.n = New(Config{
		Journal: r.j,
		Now:     func() time.Time { return r.now },
		Item: func(id string) (string, bool) {
			it, ok := inbox.Item(id)
			return it.Title, ok
		},
	})
	ask := func(line, title string) notify.Item {
		t.Helper()
		it, opened := inbox.Add(notify.Item{Kind: notify.KindQuestion, Unit: "planner:main", Title: title, Source: front.AskSource(line)})
		if !opened {
			t.Fatalf("%s not opened", title)
		}
		return it
	}
	said, over := ask("cost", "多出的 3 台实例退不退"), ask("trip", "航班改不改签")
	r.now = r.now.Add(10 * time.Minute)
	if err := inbox.Settle(said.ID, "你已在对话里说了"); err != nil {
		t.Fatal(err)
	}
	if err := inbox.Settle(over.ID, "这件事已经结束"); err != nil {
		t.Fatal(err)
	}
	if _, closed := inbox.List(10); len(closed) != 2 || !closed[0].Quiet || !closed[1].Quiet {
		t.Fatalf("the inbox's closed list = %+v, want both marked quiet", closed)
	}
	r.now = r.now.Add(time.Minute)
	for line, want := range map[string][]string{
		"cost": {"已关闭（你已在对话里说了） | 多出的 3 台实例退不退", "提问：多出的 3 台实例退不退 | "},
		"trip": {"已关闭（这件事已经结束） | 航班改不改签", "提问：航班改不改签 | "},
	} {
		var got []string
		for _, x := range r.n.Activity(nil, line, r.now) {
			got = append(got, x.Text+" | "+x.Why)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: activity = %q, want %q", line, got, want)
		}
	}
}
