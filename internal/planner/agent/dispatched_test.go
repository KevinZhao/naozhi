package agent

import (
	"errors"
	"strings"
	"testing"
	"time"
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
