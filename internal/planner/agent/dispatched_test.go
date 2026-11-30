package agent

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/planner/front"
)

// A dispatch that went through starts no turn of the front's, so its next
// snapshot lists the session (title, key, the line of work it went on) once:
// after a message whose turn ran with it, it is gone. A message whose turn
// failed leaves it for the next. What waits is kept in agent.json.
func TestSnapshotListsDispatched(t *testing.T) {
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	sess := &fakeSessions{st: SessionState{Exists: true, Alive: true, SessionID: "s1"}}
	a, lay := newTestAgent(t, sess, &now)
	turns := &fakeTurns{turnErr: errors.New("boom")}
	a.turns = turns

	if strings.Contains(a.Snapshot(), "刚派出") {
		t.Fatalf("a section with nothing in it:\n%s", a.Snapshot())
	}
	a.RecordDispatched(Dispatched{Key: "task:abc", Title: "写 hello", Front: "cost", FrontName: "费用跟踪"})
	a.RecordDispatched(Dispatched{Key: "task:def", Title: "清 worktree"})
	snap := a.Snapshot()
	for _, want := range []string{"刚派出的会话（2", "- 写 hello（task:abc） · 工作线 [cost] 费用跟踪", "- 清 worktree（task:def） · 没有挂工作线"} {
		if !strings.Contains(snap, want) {
			t.Errorf("snapshot lacks %q:\n%s", want, snap)
		}
	}

	// Restarted: still there.
	if again := New(Config{Enabled: true, Layout: lay, Sessions: sess}); len(again.pendingDispatched()) != 2 {
		t.Errorf("after a restart: %+v", again.pendingDispatched())
	}

	// A message whose turn failed may never have reached the CLI.
	if err := a.Send("好", "", nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(a.Snapshot(), "task:abc") {
		t.Error("a failed turn took the line")
	}
	// One that ran carried the snapshot with it.
	turns.turnErr = nil
	if err := a.Send("再说", "", nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(turns.sent[len(turns.sent)-1], "task:abc") {
		t.Errorf("the message went without the dispatched sessions:\n%s", turns.sent[len(turns.sent)-1])
	}
	if strings.Contains(a.Snapshot(), "刚派出") {
		t.Errorf("listed twice:\n%s", a.Snapshot())
	}

	// One nobody took in two days is dropped.
	a.RecordDispatched(Dispatched{Key: "task:old", Title: "旧的", At: now.Add(-49 * time.Hour)})
	if strings.Contains(a.Snapshot(), "task:old") {
		t.Error("a stale dispatched session is listed")
	}
}

// The back's snapshot lists none: only the front's dispatches wait on it.
func TestBackSnapshotHasNoDispatched(t *testing.T) {
	now := time.Now()
	p, _, _, _ := newTestPair(t, &now)
	p.RecordDispatched(Dispatched{Key: "task:abc", Title: "写 hello"})
	if strings.Contains(p.Back.Snapshot(), "task:abc") || !strings.Contains(p.Front.Snapshot(), "task:abc") {
		t.Error("the dispatched session went to the wrong snapshot")
	}
}

// The sessions just dispatched are listed whatever else fills the snapshot:
// it is the one place the front is told their keys, and they are forgotten
// once a turn ran with it. With the lines of work, the promises and the
// standing tasks at the budget, the section is still there, whole.
func TestDispatchedKeptWhenSnapshotIsFull(t *testing.T) {
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	sess := &fakeSessions{st: SessionState{Exists: true, Alive: true, SessionID: "s1"}}
	a, _ := newTestAgent(t, sess, &now)
	long := strings.Repeat("某项开发的现状说明", 12)
	a.cfg.Fronts = func() []front.Front {
		var out []front.Front
		for i := range 10 {
			out = append(out, front.Front{ID: fmt.Sprintf("f%d", i), Name: fmt.Sprintf("事项%d", i), State: long, Next: long, Created: now, Updated: now})
		}
		return out
	}
	a.cfg.Promises = func() []Promise {
		var out []Promise
		for i := range 12 {
			out = append(out, Promise{ID: fmt.Sprintf("p%d", i), Text: strings.Repeat("费用跟踪的一条承诺", 8), Due: now.Add(time.Duration(i) * time.Hour)})
		}
		return out
	}
	a.SetRoutines(func() []Routine {
		var out []Routine
		for i := range 4 {
			out = append(out, Routine{ID: fmt.Sprintf("r%d", i), Title: strings.Repeat("每周例行检查", 6), Schedule: "0 9 * * 1"})
		}
		return out
	})
	turns := &fakeTurns{}
	a.turns = turns
	for i := range dispatchedMax {
		a.RecordDispatched(Dispatched{Key: fmt.Sprintf("task:%04d", i), Title: strings.Repeat("写 hello ", 30), Front: "f0", FrontName: "事项0"})
	}
	if err := a.Send("好", "", nil); err != nil {
		t.Fatal(err)
	}
	sent := turns.sent[len(turns.sent)-1]
	if !strings.Contains(sent, "…（截断") {
		t.Fatalf("the fixture does not fill the snapshot:\n%s", sent)
	}
	for i := range dispatchedMax {
		if key := fmt.Sprintf("（task:%04d） · 工作线 [f0] 事项0", i); !strings.Contains(sent, key) {
			t.Errorf("the message lacks %q:\n%s", key, sent)
		}
	}
	for i := range 12 {
		if id := fmt.Sprintf("[p%d]", i); !strings.Contains(sent, id) {
			t.Errorf("the message lost promise %s", id)
		}
	}
	if n := len(a.pendingDispatched()); n != 0 {
		t.Errorf("%d sessions still waiting after the turn ran with them", n)
	}
}
