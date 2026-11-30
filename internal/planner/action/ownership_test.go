package action

import (
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/planner/custody"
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
	r.Result(turnKey(r), text)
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
	// An ID no line has is the block's fault; a line that is over is not,
	// the block was written right. Neither receipt offers leaving front out:
	// sent again in the receipt's turn, such a dispatch goes on no line.
	for id, c := range map[string]struct{ want, lead string }{
		"nope": {"没有 id 为 nope 的工作线", malformedLead},
		"docs": {"工作线「文档」已经结束", unrunLead},
	} {
		g.notes, g.unrun = nil, nil
		r.Handle(dispatchBlock(ws, "补文档", `,"front":"`+id+`"`))
		if len(g.spawned) != 1 || len(side.List()) != 1 {
			t.Fatalf("front %s: spawned %q, %d sidecars; want nothing started", id, g.spawned, len(side.List()))
		}
		if len(g.notes) != 1 || !strings.HasPrefix(g.notes[0], c.lead) || !strings.Contains(g.notes[0], c.want) || len(g.unrun) != 1 || !strings.Contains(g.unrun[0], c.want) {
			t.Errorf("front %s: notes %q, unrun %q, want %q led by %q", id, g.notes, g.unrun, c.want, c.lead)
		}
		if strings.Contains(g.unrun[0], "不填") || !strings.Contains(g.unrun[0], "先用 front 块") {
			t.Errorf("front %s: unrun %q, want the way out to be a line made first", id, g.unrun)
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
	if len(g.spawned) != 1 || len(g.told)+len(g.unrun) != 0 {
		t.Fatalf("spawned %q, told %q, unrun %q", g.spawned, g.told, g.unrun)
	}
	first := g.spawned[0]
	m, _ := side.Get(first)
	f, ok := s.Get(m.Front)
	if !ok || f.Name != "费用跟踪" || !f.Open() || !front.ValidID(f.ID) || !slices.Equal(f.Sessions, []string{first}) {
		t.Fatalf("the line made: %+v, %v (sidecar front %q)", f, ok, m.Front)
	}
	// Marked the gateway's own: the one kind of line it ends by itself once
	// nothing is left of it (task.Board.EndIdle).
	if !f.Auto {
		t.Error("the line the gateway made is not marked its own")
	}
	// The user's turn is the front's: no receipt, a line in the conversation
	// and the session, with its line, for the next snapshot.
	if len(g.notes) != 1 || g.notes[0] != "已派出：费用跟踪（工作线「费用跟踪」）" {
		t.Errorf("notes = %q", g.notes)
	}
	if len(g.dispatched) != 1 || g.dispatched[0] != (Dispatched{Key: first, Title: "费用跟踪", Front: f.ID, FrontName: "费用跟踪"}) {
		t.Errorf("dispatched = %+v", g.dispatched)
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
	if len(g.dispatched) != 2 || g.dispatched[1].Key != second || g.dispatched[1].Front != f.ID {
		t.Errorf("dispatched = %+v, want the second session on the same line", g.dispatched)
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
	// Nor does it go on a line the block names: the patrol's tasks are
	// listed apart. The dispatch goes all the same, whatever the line is,
	// and the receipt says the front was not used.
	for name, id := range map[string]string{"an open line": "gateway-refactor", "a line the ledger lacks": "nope"} {
		t.Run("a patrol finding naming "+name, func(t *testing.T) {
			pt := newPatrolTurn(t)
			s := ledger(t, pt.r)
			pt.run(pt.dispatch(`,"finding":"` + refA + `","front":"` + id + `"`))
			if len(pt.g.spawned) != 1 || len(pt.g.unrun) != 0 {
				t.Fatalf("spawned = %q, notes %q, unrun %q", pt.g.spawned, pt.g.notes, pt.g.unrun)
			}
			assertNoFront(t, s, pt.side, pt.g.spawned[0])
			if len(pt.g.told) != 1 || !strings.Contains(pt.g.told[0], "巡查发现的任务不挂工作线") {
				t.Errorf("told = %q, want the receipt to say the front was not used", pt.g.told)
			}
		})
	}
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
// session is on no line, and the line in the conversation says so and why:
// the turn is the user's, the front's, which gets no receipt.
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
	if len(g.told) != 0 || len(g.notes) != 1 || !strings.HasPrefix(g.notes[0], "已派出：费用跟踪，没有挂到工作线上（") {
		t.Errorf("told = %q, notes = %q", g.told, g.notes)
	}
	if len(g.dispatched) != 1 || g.dispatched[0].Front != "" {
		t.Errorf("dispatched = %+v, want the session on no line", g.dispatched)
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
	// The line has since taken more sessions than it keeps: the item is the
	// line's by the session's sidecar, not by the line's sessions.
	for i := range front.MaxSessions {
		if _, err := s.Attach("gateway-refactor", "task:later"+strconv.Itoa(i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := s.ByKey(e.key); ok {
		t.Fatal("the session is still among the line's sessions")
	}

	e.wait(time.Minute)
	g.told = nil
	e.end(leftReply("progress", "迁完 internal/b 的调用点"))
	if got := s.Items(); len(got) != 1 || got[0].Front != "gateway-refactor" || got[0].Source != e.key {
		t.Fatalf("filed %+v, want it under the session's line", got)
	}
	if len(g.told) != 1 || strings.Contains(g.told[0], "已经结束") {
		t.Fatalf("told = %q, want nothing said of an open line", g.told)
	}

	// The user ends the line; the session, still at it, reports later.
	e.wait(time.Minute)
	closed, err := s.Apply(front.Update{ID: "gateway-refactor", Close: true})
	if err != nil {
		t.Fatal(err)
	}
	e.wait(time.Hour)
	g.told = nil
	e.end(leftReply("done", "迁完 internal/b 的调用点", "更新 README"))
	// The line is not in the snapshot any more: the report's line says it
	// is over, so the reply does not write to it.
	if len(g.told) != 1 || !strings.Contains(g.told[0], "它所在的工作线「网关重构」已经结束（不用 front 块更新那条线）") {
		t.Errorf("told = %q, want the line said to be over", g.told)
	}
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

// A line that is over comes back on the user's word only (§15.24 ①): a
// front block of a turn the user did not start — the reply to a late
// report, a receipt, the morning tidy — that would update it, or file an
// item under it, is not run and the receipt says why; the same block in a
// turn the user started reopens it, and closing it again is always taken.
func TestFrontBlockLeavesClosedLine(t *testing.T) {
	r, g, _, _, _ := newRunner(t)
	s := ledger(t, r)
	closed, err := s.Apply(front.Update{ID: "gateway-refactor", Close: true})
	if err != nil {
		t.Fatal(err)
	}
	update := block(`{"type":"front","id":"gateway-refactor","state":"调用点迁完了","sessions":["task:ab12"]}`)
	item := block(`{"type":"front","id":"gateway-refactor","item":{"text":"补 README","source":"11-29 汇报"}}`)

	userTurn(r) // none of the user's words
	for name, reply := range map[string]string{"an update": update, "an item": item} {
		g.notes, g.unrun = nil, nil
		plannerReply(r, "它做完了。\n"+reply)
		f, _ := s.Get("gateway-refactor")
		if f.Open() || !f.Closed.Equal(closed.Closed) || f.State != "" || len(f.Sessions) != 0 || len(s.Items()) != 0 {
			t.Fatalf("%s in a turn the user did not start: line %+v, items %+v; want the line left over and nothing filed", name, f, s.Items())
		}
		if len(g.unrun) != 1 || !strings.Contains(g.unrun[0], "工作线「网关重构」已经结束，这一轮不是用户发起的，没有重新打开") ||
			len(g.notes) != 1 || !strings.HasPrefix(g.notes[0], unrunLead) {
			t.Errorf("%s: unrun %q, notes %q", name, g.unrun, g.notes)
		}
	}
	// Closing it again, and an item under no line, are no reopening.
	g.unrun = nil
	plannerReply(r, block(`{"type":"front","id":"gateway-refactor","close":true}`)+"\n"+block(`{"type":"front","item":{"text":"补 README","source":"11-29 汇报"}}`))
	if f, _ := s.Get("gateway-refactor"); f.Open() || len(g.unrun) != 0 || len(s.Items()) != 1 {
		t.Fatalf("after closing again: line %+v, unrun %q, items %+v", f, g.unrun, s.Items())
	}

	userTurn(r, said)
	g.unrun = nil
	plannerReply(r, "好，接着做。\n"+update)
	if f, _ := s.Get("gateway-refactor"); !f.Open() || f.State != "调用点迁完了" || !slices.Equal(f.Sessions, []string{"task:ab12"}) || len(g.unrun) != 0 {
		t.Errorf("in the user's turn: line %+v, unrun %q; want it reopened", f, g.unrun)
	}
}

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

// The Planner, having checked a done report, sends the session on through
// custody without a status block before it: the task its own report marked
// done goes back to 进行中 and the message is delivered, where the mark
// alone would have custody read off. What custody would refuse anyway
// leaves the task done; a task the user stopped is not the report's, and is
// not set back.
func TestCustodyAfterDoneReport(t *testing.T) {
	say := func(e *endRig, text string) {
		e.planner("核实了一下，文档还没更新。\n" + block(`{"type":"custody","key":"`+e.key+`","text":"`+text+`"}`))
	}
	rig := func(t *testing.T, fc *fakeCustody) *endRig {
		e := endedRunner(t)
		e.r.cfg.Custody = fc
		e.wait(time.Minute)
		e.end(reportReply("done", "测试全部通过"))
		if st := e.r.cfg.Tasks.List()[0]; st.State != task.Done || st.By != task.ByReport {
			t.Fatalf("task = %+v, want done by its report", st)
		}
		e.g.unrun, e.g.notes = nil, nil
		e.wait(time.Minute)
		return e
	}
	t.Run("sent on", func(t *testing.T) {
		fc := &fakeCustody{on: map[string]bool{}}
		e := rig(t, fc)
		say(e, "把文档也更新了")
		if len(fc.delivered) != 1 || !strings.HasPrefix(fc.delivered[0], e.key+"|Planner 继续|把文档也更新了") {
			t.Fatalf("delivered = %q, notes %q", fc.delivered, e.g.notes)
		}
		if st := e.r.cfg.Tasks.List()[0]; st.State != task.Doing || st.By != task.ByPlanner {
			t.Errorf("task = %+v, want back to doing as the Planner's", st)
		}
		if len(e.g.unrun) != 1 || !strings.Contains(e.g.unrun[0], "网关已改回进行中并送到") || len(e.g.notes) != 0 {
			t.Errorf("unrun %q, notes %q, want the receipt to say the task was set back", e.g.unrun, e.g.notes)
		}
	})
	for name, c := range map[string]struct {
		blocked error
		text    string
		why     string
	}{
		"paused":       {custody.ErrPaused, "把文档也更新了", "用户暂停了托管"},
		"switched off": {custody.ErrOff, "把文档也更新了", "不在托管中"},
		"irreversible": {nil, "文档更新后合并 PR 并发版", "托管不替用户说"},
	} {
		t.Run(name, func(t *testing.T) {
			fc := &fakeCustody{on: map[string]bool{}, blocked: c.blocked}
			e := rig(t, fc)
			say(e, c.text)
			if st := e.r.cfg.Tasks.List()[0]; len(fc.delivered) != 0 || st.State != task.Done || st.By != task.ByReport {
				t.Fatalf("delivered %q, task %+v; want nothing sent and the task left done", fc.delivered, st)
			}
			if len(e.g.unrun) != 1 || !strings.Contains(e.g.unrun[0], c.why) {
				t.Errorf("unrun = %q, want %q", e.g.unrun, c.why)
			}
		})
	}
	t.Run("stopped by the user", func(t *testing.T) {
		fc := &fakeCustody{on: map[string]bool{}, deliverErr: custody.ErrOff}
		e := endedRunner(t)
		e.r.cfg.Custody = fc
		if err := e.r.cfg.Tasks.Stop(e.key); err != nil {
			t.Fatal(err)
		}
		e.wait(time.Minute)
		e.end(reportReply("done", "停之前已经做完了"))
		say(e, "把文档也更新了")
		if m := mustMeta(t, e.side, e.key); m.Mark.By != string(task.ByUser) || m.Mark.State != string(task.Done) {
			t.Errorf("mark = %+v, want the user's stop left", m.Mark)
		}
	})
}

// A done report whose mark was never made — a restart between the report
// kept and the mark — is marked when the turn end is checked by the next
// run, so the line that tells the Planner the gateway marked it is true. A
// state someone set after the report is their answer to it, and stands.
func TestReportDoneMarkedAcrossRestart(t *testing.T) {
	for name, after := range map[string]*sidecar.Mark{
		"no mark":           nil,
		"set back to doing": {State: string(task.Doing), By: string(task.ByUser), Why: "还没完"},
		"doing from before": {State: string(task.Doing), By: string(task.ByPlanner), Why: "先前标的", At: time.Now().Add(-time.Hour)},
	} {
		t.Run(name, func(t *testing.T) {
			r, g, _, side, dir := newRunner(t)
			r.cfg.Tasks = task.New(task.Config{Sessions: side})
			r.cfg.Reports = func(time.Time, time.Time) []string { return nil }
			r.Handle(block(`{"type":"dispatch","workspace":"` + filepath.Base(dir) + `","title":"iso 写 hello","model":"","message":"写一个 hello.md"}`))
			key := g.spawned[0]
			g.told = nil
			r.Result(key, reportReply("done", "hello.md 写好了")) // the restart comes before its check
			// The mark as the restart found it.
			if _, err := side.Update(key, func(m *sidecar.Meta) bool {
				m.Mark = after
				if after != nil && after.At.IsZero() {
					m.Mark.At = m.Report.At.Add(time.Second)
				}
				return true
			}); err != nil {
				t.Fatal(err)
			}

			cfg := r.cfg
			cfg.Sessions = sidecar.Open(g.sideDir, nil)
			cfg.Tasks = task.New(task.Config{Sessions: cfg.Sessions})
			r2 := New(cfg)
			r2.grace = 0
			r2.recheck()
			select {
			case e := <-r2.endCh:
				r2.checkEnded(e)
			case <-time.After(5 * time.Second):
				t.Fatal("the turn end the restart cut short was never checked")
			}
			st := cfg.Tasks.List()[0]
			marked := st.State == task.Done && st.By == task.ByReport
			if want := name != "set back to doing"; marked != want {
				t.Fatalf("task = %+v, marked done by the report = %v, want %v", st, marked, want)
			}
			if len(g.told) != 1 || strings.Contains(g.told[0], "（网关已标完成）") != marked {
				t.Errorf("told = %q", g.told)
			}
		})
	}
}
