package agent

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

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

	if strings.Contains(a.Snapshot(), "派出的") {
		t.Fatalf("a section with nothing in it:\n%s", a.Snapshot())
	}
	a.RecordDispatched(Dispatched{Key: "task:abc", Title: "写 hello", Front: "cost"})
	a.RecordDispatched(Dispatched{Key: "task:def", Title: "清 worktree"})
	snap := a.Snapshot()
	for _, want := range []string{"上一轮派出的（2，", "- 「写 hello」（task:abc）· [cost]", "- 「清 worktree」（task:def）· 没挂到事上"} {
		if !strings.Contains(snap, want) {
			t.Errorf("snapshot lacks %q:\n%s", want, snap)
		}
	}

	// Restarted: still there.
	if again := New(Config{Enabled: true, Layout: lay, Sessions: sess, Now: func() time.Time { return now }}); len(again.pendingDispatched()) != 2 {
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
	if strings.Contains(a.Snapshot(), "派出的") {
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
// once a turn ran with it. With the things, the promises and the standing
// tasks past the cap, the section is still there, whole, and the message's
// snapshot inside its cap.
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
		a.RecordDispatched(Dispatched{Key: fmt.Sprintf("task:%012x", i), Title: strings.Repeat("写 hello ", 30), Front: "f0"})
	}
	if err := a.Send("好", "", nil); err != nil {
		t.Fatal(err)
	}
	sent := turns.sent[len(turns.sent)-1]
	snap, _, _ := strings.Cut(sent, "</naozhi-snapshot>")
	if n := utf8.RuneCountInString(snap) + utf8.RuneCountInString("</naozhi-snapshot>"); n > snapshotMaxRunes {
		t.Errorf("the message's snapshot is %d runes, cap %d", n, snapshotMaxRunes)
	}
	if !strings.Contains(sent, "没列出") {
		t.Fatalf("the fixture does not fill the snapshot:\n%s", sent)
	}
	for i := range dispatchedMax {
		if key := fmt.Sprintf("（task:%012x）· [f0]", i); !strings.Contains(sent, key) {
			t.Errorf("the message lacks %q:\n%s", key, sent)
		}
	}
	// The promises are a count and the soonest due; the rest is in a file.
	if !strings.Contains(sent, "承诺") || !strings.Contains(sent, "promises.json") {
		t.Errorf("the message says nothing of the promises:\n%s", sent)
	}
	if n := len(a.pendingDispatched()); n != 0 {
		t.Errorf("%d sessions still waiting after the turn ran with them", n)
	}
}

// A session a snapshot had no room to list stays for the next one: only what
// a turn ran with is forgotten.
func TestDispatchedNotListedIsKept(t *testing.T) {
	ds := []Dispatched{{Key: "task:aaaaaaaaaaaa", Title: "一"}, {Key: "task:bbbbbbbbbbbb", Title: "二"}}
	full := renderSnapshot(snapshotInput{Now: snapAt, Dispatched: ds[:1]})
	if got := listedDispatched(full, ds); len(got) != 1 || got[0].Key != ds[0].Key {
		t.Fatalf("listed = %+v, want the first alone", got)
	}
	// A key that stands in a text of the ledger is not its session listed.
	quoting := renderSnapshot(snapshotInput{Now: snapAt, Dispatched: ds[:1],
		Fronts: []front.Front{{ID: "x", Name: "事", State: "已派出" + dispatchedMark(ds[1].Key) + "在跑"}}})
	if got := listedDispatched(quoting, ds); !strings.Contains(quoting, ds[1].Key) || len(got) != 1 || got[0].Key != ds[0].Key {
		t.Fatalf("listed = %+v, want the first alone: the second's key is only quoted\n%s", got, quoting)
	}
	now := snapAt
	sess := &fakeSessions{st: SessionState{Exists: true, Alive: true, SessionID: "s1"}}
	a, _ := newTestAgent(t, sess, &now)
	a.RecordDispatched(ds[0])
	a.RecordDispatched(ds[1])
	a.takeDispatched(listedDispatched(full, a.pendingDispatched()))
	if left := a.pendingDispatched(); len(left) != 1 || left[0].Key != ds[1].Key {
		t.Errorf("waiting = %+v, want the one not listed", left)
	}
}
