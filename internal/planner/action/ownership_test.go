package action

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/promise"
	"github.com/naozhi/naozhi/internal/planner/sidecar"
	"github.com/naozhi/naozhi/internal/planner/task"
)

// dispatchBlock is a dispatch of title into ws, extra its further fields
// (",\"front\":\"…\"").
func dispatchBlock(ws, title, extra string) string {
	return block(`{"type":"dispatch","workspace":"` + ws + `","title":"` + title + `","model":"","message":"查一下上个月的费用"` + extra + `}`)
}

// plannerReply runs text as the Planner's reply of the turn in flight.
func plannerReply(r *Runner, text string) {
	r.Result(r.cfg.Planner, text)
	r.handle(<-r.ch)
}

// A dispatch naming a line of work puts its session on that line, whoever
// started the turn (§15.24 ①): first in the line's sessions, the line kept
// in the session's sidecar, and the receipt says where it went. The line
// must be there and open before anything is started: one the ledger lacks,
// or one the user ended, refuses the block, starts no session and reopens
// nothing.
func TestDispatchWithFront(t *testing.T) {
	r, g, _, side, dir := newRunner(t)
	s := ledger(t, r)
	ws := filepath.Base(dir)
	if _, err := s.Apply(front.Update{ID: "gateway-refactor", Sessions: []string{"dashboard:direct:a:general"}}); err != nil {
		t.Fatal(err)
	}

	// A receipt's turn: none of the user's words.
	r.Handle(dispatchBlock(ws, "迁移调用点", `,"front":"gateway-refactor"`))
	if len(g.spawned) != 1 {
		t.Fatalf("spawned = %q, notes %q", g.spawned, g.notes)
	}
	key := g.spawned[0]
	f, _ := s.Get("gateway-refactor")
	if !slices.Equal(f.Sessions, []string{key, "dashboard:direct:a:general"}) {
		t.Errorf("the line's sessions = %q, want the new session first", f.Sessions)
	}
	if m, _ := side.Get(key); m.Front != "gateway-refactor" {
		t.Errorf("sidecar front = %q", m.Front)
	}
	if got, ok := s.ByKey(key); !ok || got.ID != "gateway-refactor" {
		t.Errorf("ByKey = %+v, %v", got, ok)
	}
	if len(g.told) != 1 || !strings.Contains(g.told[0], "已派出：迁移调用点（"+key+"）") || !strings.Contains(g.told[0], "已挂到工作线「网关重构」（id gateway-refactor）") {
		t.Errorf("told = %q", g.told)
	}
	if len(s.Open()) != 1 {
		t.Errorf("lines = %+v, want no line made", s.Open())
	}

	// A line the ledger lacks, then one that is over.
	closed, err := s.Apply(front.Update{ID: "docs", Name: "文档", Close: true})
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"nope": "没有 id 为 nope 的工作线", "docs": "工作线「文档」已经结束"} {
		g.notes, g.unrun = nil, nil
		r.Handle(dispatchBlock(ws, "补文档", `,"front":"`+id+`"`))
		if len(g.spawned) != 1 || len(side.List()) != 1 {
			t.Fatalf("front %s: spawned %q, %d sidecars; want nothing started", id, g.spawned, len(side.List()))
		}
		if len(g.notes) != 1 || !strings.Contains(g.notes[0], want) || len(g.unrun) != 1 || !strings.Contains(g.unrun[0], want) {
			t.Errorf("front %s: notes %q, unrun %q, want %q", id, g.notes, g.unrun, want)
		}
	}
	if f, _ := s.Get("docs"); f.Open() || !f.Closed.Equal(closed.Closed) || len(f.Sessions) != 0 {
		t.Errorf("the closed line after a dispatch naming it: %+v", f)
	}

	// An ID of no shape a line has is the block's fault.
	if b := Parse(dispatchBlock(ws, "补文档", `,"front":"Not An ID"`))[0]; b.Err == nil || !strings.Contains(b.Err.Error(), "front 要写已有工作线的 id") {
		t.Errorf("a malformed front: %v", b.Err)
	}

	// No ledger wired: a dispatch naming a line is refused, one naming none
	// goes on as before.
	r.cfg.Fronts = nil
	g.notes = nil
	r.Handle(dispatchBlock(ws, "补文档", `,"front":"gateway-refactor"`))
	if len(g.spawned) != 1 || len(g.notes) != 1 || !strings.Contains(g.notes[0], "没有工作线台账") {
		t.Errorf("no ledger: spawned %q, notes %q", g.spawned, g.notes)
	}
}

// A dispatch naming no line, in a turn the user started, is not refused:
// the gateway makes a line named as the task is, under an ID of its own
// that a front block may name, and puts the session on it. The open line of
// that name is used when there is one; one that is over is left over.
func TestDispatchMakesFront(t *testing.T) {
	r, g, _, side, dir := newRunner(t)
	s := ledger(t, r)
	userTurn(r, said)
	ws := filepath.Base(dir)

	plannerReply(r, "好的，我派出去。\n"+dispatchBlock(ws, "费用跟踪", ""))
	if len(g.spawned) != 1 || len(g.notes)+len(g.unrun) != 0 {
		t.Fatalf("spawned %q, notes %q, unrun %q", g.spawned, g.notes, g.unrun)
	}
	first := g.spawned[0]
	m, _ := side.Get(first)
	f, ok := s.Get(m.Front)
	if !ok || f.Name != "费用跟踪" || !f.Open() || !front.ValidID(f.ID) || !slices.Equal(f.Sessions, []string{first}) {
		t.Fatalf("the line made: %+v, %v (sidecar front %q)", f, ok, m.Front)
	}
	if len(g.told) != 1 || !strings.Contains(g.told[0], "网关为它新建了工作线「费用跟踪」（id "+f.ID+"）并挂上") {
		t.Errorf("told = %q", g.told)
	}
	u := front.Update{ID: f.ID}
	if err := u.Validate(); err != nil {
		t.Errorf("the ID made is not one a front block may name: %v", err)
	}

	// The same name again: the line there is, the new session first.
	plannerReply(r, dispatchBlock(ws, "费用跟踪", ""))
	if len(g.spawned) != 2 {
		t.Fatalf("spawned = %q", g.spawned)
	}
	second := g.spawned[1]
	if m, _ := side.Get(second); m.Front != f.ID {
		t.Errorf("the second session's front = %q, want %q", m.Front, f.ID)
	}
	if got, _ := s.Get(f.ID); !slices.Equal(got.Sessions, []string{second, first}) || len(s.Open()) != 2 {
		t.Errorf("after the same name again: sessions %q, %d open lines", got.Sessions, len(s.Open()))
	}
	if !strings.Contains(g.told[1], "已挂到工作线「费用跟踪」（id "+f.ID+"）") {
		t.Errorf("told = %q", g.told[1])
	}

	// The user ended that line: the name again is a new thing.
	if _, err := s.Apply(front.Update{ID: f.ID, Close: true}); err != nil {
		t.Fatal(err)
	}
	plannerReply(r, dispatchBlock(ws, "费用跟踪", ""))
	third := g.spawned[2]
	m, _ = side.Get(third)
	if old, _ := s.Get(f.ID); old.Open() || m.Front == f.ID || m.Front == "" || slices.Contains(old.Sessions, third) {
		t.Errorf("after the line closed: old line %+v, the new session's front %q", old, m.Front)
	}

	// A start that failed leaves no line behind.
	lines := len(s.Open())
	g.spawnErr = errors.New("max_procs full")
	plannerReply(r, dispatchBlock(ws, "另一件事", ""))
	if len(s.Open()) != lines {
		t.Errorf("a failed start made a line: %+v", s.Open())
	}
}

// The gateway makes no line for a task of the patrol's, whoever started
// the turn, nor in a turn the user did not start: such a session is on no
// line, and its sidecar names none.
func TestDispatchMakesNoFront(t *testing.T) {
	t.Run("a patrol finding in the user's turn", func(t *testing.T) {
		pt := newPatrolTurn(t)
		s := ledger(t, pt.r)
		pt.patrol = false
		userTurn(pt.r, said)
		pt.run(pt.dispatch(`,"finding":"` + refA + `"`))
		if len(pt.g.spawned) != 1 {
			t.Fatalf("spawned = %q, notes %q", pt.g.spawned, pt.g.notes)
		}
		assertNoFront(t, s, pt.side, pt.g.spawned[0])
	})
	t.Run("a patrol finding in the patrol's turn", func(t *testing.T) {
		pt := newPatrolTurn(t)
		s := ledger(t, pt.r)
		pt.run(pt.dispatch(`,"finding":"` + refA + `"`))
		if len(pt.g.spawned) != 1 {
			t.Fatalf("spawned = %q, notes %q", pt.g.spawned, pt.g.notes)
		}
		assertNoFront(t, s, pt.side, pt.g.spawned[0])
	})
	// A finding the Planner files under a line it names goes on that line:
	// naming it is not making one.
	t.Run("a patrol finding naming a line", func(t *testing.T) {
		pt := newPatrolTurn(t)
		s := ledger(t, pt.r)
		pt.run(pt.dispatch(`,"finding":"` + refA + `","front":"gateway-refactor"`))
		if len(pt.g.spawned) != 1 {
			t.Fatalf("spawned = %q, notes %q", pt.g.spawned, pt.g.notes)
		}
		if f, _ := s.Get("gateway-refactor"); !slices.Contains(f.Sessions, pt.g.spawned[0]) || len(s.Open()) != 1 {
			t.Errorf("lines = %+v", s.Open())
		}
	})
	// A receipt, a reminder, a turn the CLI started by itself: none of the
	// user's words.
	t.Run("a turn the user did not start", func(t *testing.T) {
		r, g, _, side, dir := newRunner(t)
		s := ledger(t, r)
		userTurn(r)
		plannerReply(r, dispatchBlock(filepath.Base(dir), "费用跟踪", ""))
		if len(g.spawned) != 1 {
			t.Fatalf("spawned = %q", g.spawned)
		}
		assertNoFront(t, s, side, g.spawned[0])
		if len(g.told) != 1 || strings.Contains(g.told[0], "工作线") {
			t.Errorf("told = %q, want nothing said of a line", g.told)
		}
	})
}

// assertNoFront checks session key is on no line and no line was made
// beside the fixture's.
func assertNoFront(t *testing.T, s *front.Store, side *sidecar.Store, key string) {
	t.Helper()
	if m, ok := side.Get(key); !ok || m.Front != "" {
		t.Errorf("sidecar front = %q (%v), want none", m.Front, ok)
	}
	if f, ok := s.ByKey(key); ok {
		t.Errorf("the session is on line %+v", f)
	}
	if open := s.Open(); len(open) != 1 || open[0].ID != "gateway-refactor" {
		t.Errorf("lines = %+v, want no line made", open)
	}
}

// With the ledger's open lines at their cap the dispatch still goes: the
// session is on no line, and the receipt says so.
func TestDispatchLedgerFull(t *testing.T) {
	r, g, _, side, dir := newRunner(t)
	s := ledger(t, r)
	for len(s.Open()) < front.MaxOpen {
		if _, _, err := s.Ensure("线 " + string(rune('a'+len(s.Open())))); err != nil {
			t.Fatal(err)
		}
	}
	userTurn(r, said)
	plannerReply(r, dispatchBlock(filepath.Base(dir), "费用跟踪", ""))
	if len(g.spawned) != 1 || len(g.unrun) != 0 {
		t.Fatalf("spawned %q, unrun %q", g.spawned, g.unrun)
	}
	if m, _ := side.Get(g.spawned[0]); m.Front != "" {
		t.Errorf("sidecar front = %q", m.Front)
	}
	if len(g.told) != 1 || !strings.Contains(g.told[0], "没有挂到工作线上") {
		t.Errorf("told = %q", g.told)
	}
}

// What a session's report leaves is filed under the line it was dispatched
// under (§15.24 ①). A report that comes after the user ended the line does
// not bring the line back: the items are filed, under no line while it is
// over, and are the line's again if the user reopens it.
func TestLateReportKeepsFrontClosed(t *testing.T) {
	r, g, _, side, dir := newRunner(t)
	e := &endRig{t: t, r: r, g: g, side: side, now: time.Now()}
	r.grace, r.reportGrace = 0, 0
	r.after = func(d time.Duration, f func()) {
		if d <= 0 {
			f()
		}
	}
	r.cfg.Now = func() time.Time { return e.now }
	r.cfg.Tasks = task.New(task.Config{Sessions: side, OnState: r.TaskState, Now: r.cfg.Now})
	s := ledger(t, r)
	r.Handle(dispatchBlock(filepath.Base(dir), "迁移调用点", `,"front":"gateway-refactor"`))
	e.key = g.spawned[0]

	e.wait(time.Minute)
	e.end(leftReply("progress", "迁完 internal/b 的调用点"))
	if got := s.Items(); len(got) != 1 || got[0].Front != "gateway-refactor" || got[0].Source != e.key {
		t.Fatalf("filed %+v, want it under the session's line", got)
	}

	// The user ends the line; the session, still at it, reports later.
	e.wait(time.Minute)
	closed, err := s.Apply(front.Update{ID: "gateway-refactor", Close: true})
	if err != nil {
		t.Fatal(err)
	}
	e.wait(time.Hour)
	e.end(leftReply("done", "迁完 internal/b 的调用点", "更新 README"))
	f, _ := s.Get("gateway-refactor")
	if f.Open() || !f.Closed.Equal(closed.Closed) || !f.Updated.Equal(closed.Updated) || len(s.Open()) != 0 {
		t.Fatalf("the line after a late report: %+v, want it left as the user closed it", f)
	}
	got := s.Items()
	if !slices.Equal(itemTexts(got), []string{"迁完 internal/b 的调用点", "更新 README"}) || got[0].Front != "" || got[1].Front != "" {
		t.Fatalf("items after the late report: %+v, want both open, under no line", got)
	}
	if st := r.cfg.Tasks.List()[0]; st.State != task.Done || st.By != task.ByReport {
		t.Errorf("task = %+v, want done by its report", st)
	}

	// Reopened by the user's word, the line has them again.
	if _, err := s.Apply(front.Update{ID: "gateway-refactor", State: ptrTo("接着做")}); err != nil {
		t.Fatal(err)
	}
	for _, it := range s.Items() {
		if it.Front != "gateway-refactor" {
			t.Errorf("item %+v after the line reopened, want it under the line", it)
		}
	}
}

func ptrTo(s string) *string { return &s }

// A dispatched session reporting done is its task done, marked by the
// gateway as the report's (§15.24 ①): the Planner writes no status block
// for it and is asked for none, the result is new to the user (which holds
// the put-away, D136), and the Planner, having checked, can still set the
// task back to 进行中 — until the session reports done again.
func TestReportDoneMarksTask(t *testing.T) {
	e := endedRunner(t)
	e.r.cfg.Tasks = task.New(task.Config{Sessions: e.side, OnState: e.r.TaskState, Now: e.r.cfg.Now})
	state := func() task.Task {
		t.Helper()
		l := e.r.cfg.Tasks.List()
		if len(l) != 1 || l[0].ID != e.key {
			t.Fatalf("tasks = %+v", l)
		}
		return l[0]
	}

	// Not done until it says so.
	e.wait(time.Minute)
	e.end(reportReply("blocked", "CI 一直红"))
	if st := state(); st.State != task.Doing {
		t.Fatalf("after a blocked report: %+v", st)
	}

	e.wait(time.Minute)
	e.g.told = nil
	e.end(reportReply("done", "测试全部通过"))
	st := state()
	if st.State != task.Done || st.By != task.ByReport || st.Why != ReportDoneWhy || !st.At.Equal(e.now) {
		t.Fatalf("after a done report: %+v, want done by the report", st)
	}
	if !st.New || !st.ResultAt.Equal(e.now) {
		t.Errorf("result new = %v at %v, want a result the user has not looked at", st.New, st.ResultAt)
	}
	if m, _ := e.side.Get(e.key); m.Mark == nil || m.Mark.By != string(task.ByReport) {
		t.Errorf("sidecar mark = %+v", m.Mark)
	}
	if at, unseen := task.DoneResult(mustMeta(t, e.side, e.key)); !unseen || !at.Equal(e.now) {
		t.Errorf("DoneResult = %v, %v, want the put-away held on a result not looked at", at, unseen)
	}
	if len(e.g.told) != 1 || !strings.Contains(e.g.told[0], "汇报：完成 · 「测试全部通过」（网关已标完成）") {
		t.Fatalf("told = %q", e.g.told)
	}

	// The Planner's reply with no status block is asked for none.
	e.g.told = nil
	e.wait(time.Minute)
	e.planner("它做完了，测试都过了。")
	if len(e.g.told) != 0 {
		t.Errorf("told after the reply = %q, want nothing", e.g.told)
	}

	// The Planner checked: not done after all.
	e.wait(time.Minute)
	e.planner("核实了一下，还差文档。\n" + block(`{"type":"status","task":"`+e.key+`","state":"doing","why":"文档没更新"}`))
	if st := state(); st.State != task.Doing || st.By != task.ByPlanner || st.Why != "文档没更新" {
		t.Fatalf("after the Planner set it back: %+v", st)
	}

	// It reports done again: done again, as the report's.
	e.wait(time.Minute)
	e.end(reportReply("done", "文档也更新了"))
	if st := state(); st.State != task.Done || st.By != task.ByReport || !st.At.Equal(e.now) {
		t.Fatalf("after the second done report: %+v", st)
	}

	// Done already, a later done report leaves the mark as it is.
	at := e.now
	e.wait(time.Minute)
	e.g.told = nil
	e.end(reportReply("done", "顺手又清了下日志"))
	if st := state(); !st.At.Equal(at) || st.By != task.ByReport {
		t.Errorf("after a done report on a done task: %+v, want the mark of %v kept", st, at)
	}
	if len(e.g.told) != 1 || !strings.Contains(e.g.told[0], "（任务已标完成）") {
		t.Errorf("told = %q", e.g.told)
	}
}

func mustMeta(t *testing.T, side *sidecar.Store, key string) sidecar.Meta {
	t.Helper()
	m, ok := side.Get(key)
	if !ok {
		t.Fatalf("no sidecar for %s", key)
	}
	return m
}

// A task the user stopped stays theirs when its session reports done after
// the stop: the mark that puts it away at once is not replaced by the
// report's.
func TestReportDoneKeepsUsersMark(t *testing.T) {
	e := endedRunner(t)
	e.wait(time.Minute)
	if err := e.r.cfg.Tasks.Stop(e.key); err != nil {
		t.Fatal(err)
	}
	e.wait(time.Minute)
	e.end(reportReply("done", "停之前已经做完了"))
	m := mustMeta(t, e.side, e.key)
	if m.Mark == nil || m.Mark.By != string(task.ByUser) || m.Mark.Why != task.StoppedWhy {
		t.Errorf("mark = %+v, want the user's stop", m.Mark)
	}
}

// A promise citing a task its session reported done, left open by the reply
// of the turn the report's line started, is reminded of once: the gateway
// marked the task, the promise is still the Planner's to close.
func TestReportDonePromiseReminder(t *testing.T) {
	e := endedRunner(t)
	proms := promise.New(promise.Config{})
	cited, err := proms.Add(promise.Promise{Text: e.key + " 跑完后告诉用户结果"})
	if err != nil {
		t.Fatal(err)
	}
	e.r.cfg.Promises = proms
	e.wait(time.Minute)
	e.end(reportReply("done", "测试全部通过"))
	e.g.told = nil
	e.wait(time.Minute)
	e.planner("测试都过了。")
	want := e.key + "（iso 跑测试）刚向你汇报；相关的承诺 " + cited.ID + " 还没完成，条件满足了就用 status 标 done（" + statusFormat(cited.ID) + "）。"
	if !slices.Equal(e.g.told, []string{want}) {
		t.Fatalf("told = %q, want %q", e.g.told, want)
	}
	e.g.told = nil
	e.wait(time.Minute)
	e.planner("再说一句。")
	if len(e.g.told) != 0 {
		t.Errorf("reminded again: %q", e.g.told)
	}
}
