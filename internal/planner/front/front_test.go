package front

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func ptr(s string) *string { return &s }

// A front is made by its first update, changed field by field by the later
// ones, and survives a reload; closing takes it off the open list and a
// later update reopens it.
func TestApply(t *testing.T) {
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "fronts.json")
	s := New(path, func() time.Time { return now })

	if _, err := s.Apply(Update{ID: "jd-tgw", State: ptr("x")}); !errors.Is(err, ErrNoName) {
		t.Fatalf("a new front with no name: %v", err)
	}
	f, err := s.Apply(Update{ID: "jd-tgw", Name: "JD TGW 迁移", State: ptr("EC2 VXLAN 方案被否"), Next: ptr("改迁移路线图"),
		Waiting: ptr("客户"), Sessions: []string{"dashboard:direct:a:general"}, Decision: "先把 prefix 的资源迁回 JDOS VPC"})
	if err != nil || f.Name != "JD TGW 迁移" || f.Waiting != "客户" || len(f.Decisions) != 1 || !f.Created.Equal(now) {
		t.Fatalf("made %+v, %v", f, err)
	}

	now = now.Add(time.Hour)
	f, err = s.Apply(Update{ID: "jd-tgw", Waiting: ptr(""), Sessions: []string{"dashboard:direct:b:general", "dashboard:direct:a:general"}, Decision: "终态放 8468"})
	if err != nil || f.State != "EC2 VXLAN 方案被否" || f.Next != "改迁移路线图" || f.Waiting != "" {
		t.Fatalf("a field not named changed, or waiting not cleared: %+v, %v", f, err)
	}
	if !slices.Equal(f.Sessions, []string{"dashboard:direct:b:general", "dashboard:direct:a:general"}) ||
		f.Decisions[0].Text != "终态放 8468" || len(f.Decisions) != 2 || !f.Updated.Equal(now) {
		t.Fatalf("sessions %q, decisions %+v", f.Sessions, f.Decisions)
	}

	if _, err := s.Apply(Update{ID: "blog", Name: "trn2 blog"}); err != nil {
		t.Fatal(err)
	}
	again := New(path, func() time.Time { return now })
	if open := again.Open(); len(open) != 2 || open[0].ID != "blog" || open[1].ID != "jd-tgw" || len(open[1].Decisions) != 2 {
		t.Fatalf("after a reload: %+v", open)
	}

	if f, err := again.Apply(Update{ID: "blog", Close: true}); err != nil || f.Open() {
		t.Fatalf("close: %+v, %v", f, err)
	}
	if open := again.Open(); len(open) != 1 || open[0].ID != "jd-tgw" {
		t.Fatalf("open after a close: %+v", open)
	}
	if f, err := again.Apply(Update{ID: "blog", State: ptr("同事又提了意见")}); err != nil || !f.Open() || f.Name != "trn2 blog" {
		t.Fatalf("reopen: %+v, %v", f, err)
	}
}

// What a front keeps is bounded, the closed ones go after their retention,
// and the open ones are capped.
func TestBounds(t *testing.T) {
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	s := New("", func() time.Time { return now })
	for i := range MaxSessions + 3 {
		if _, err := s.Apply(Update{ID: "a", Name: "甲", Sessions: []string{fmt.Sprintf("k%d", i)}, Decision: fmt.Sprintf("d%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	f := s.Open()[0]
	if len(f.Sessions) != MaxSessions || f.Sessions[0] != fmt.Sprintf("k%d", MaxSessions+2) || len(f.Decisions) != MaxDecisions {
		t.Fatalf("sessions %q, %d decisions", f.Sessions, len(f.Decisions))
	}
	for i := 1; i < MaxOpen; i++ {
		if _, err := s.Apply(Update{ID: fmt.Sprintf("f%d", i), Name: "乙"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Apply(Update{ID: "one-more", Name: "丙"}); !errors.Is(err, ErrTooMany) {
		t.Fatalf("past the cap: %v", err)
	}
	if _, err := s.Apply(Update{ID: "f1", Close: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(Update{ID: "one-more", Name: "丙"}); err != nil {
		t.Fatalf("after a close: %v", err)
	}
	if _, err := s.Apply(Update{ID: "f1", Next: ptr("x")}); !errors.Is(err, ErrTooMany) {
		t.Fatalf("reopening past the cap: %v", err)
	}
	now = now.Add(closedRetention + time.Hour)
	if _, err := s.Apply(Update{ID: "a", Next: ptr("y")}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	kept := slices.ContainsFunc(s.fronts, func(f Front) bool { return f.ID == "f1" })
	s.mu.Unlock()
	if kept {
		t.Error("a front closed past its retention is still kept")
	}
}

func TestValidate(t *testing.T) {
	long := strings.Repeat("字", TextRunes+1)
	for _, tc := range []struct {
		name string
		u    Update
		ok   bool
	}{
		{"plain", Update{ID: " jd-tgw ", Name: " JD ", State: ptr(" x ")}, true},
		{"bad id", Update{ID: "JD TGW", Name: "x"}, false},
		{"no id", Update{Name: "x"}, false},
		{"long name", Update{ID: "a", Name: strings.Repeat("字", NameRunes+1)}, false},
		{"long state", Update{ID: "a", State: &long}, false},
		{"long decision", Update{ID: "a", Decision: strings.Repeat("字", DecisionRunes+1)}, false},
		{"empty session", Update{ID: "a", Sessions: []string{" "}}, false},
		{"too many sessions", Update{ID: "a", Sessions: make([]string, MaxSessions+1)}, false},
	} {
		err := tc.u.Validate()
		if (err == nil) != tc.ok {
			t.Errorf("%s: %v", tc.name, err)
		}
		if tc.name == "plain" && (tc.u.ID != "jd-tgw" || tc.u.Name != "JD" || *tc.u.State != "x") {
			t.Errorf("not trimmed: %+v", tc.u)
		}
	}
}

// Get reads a line open or closed; ByKey finds the line a session is on, an
// open one before one that is over and of those the one updated last.
func TestGetAndByKey(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	s := New("", func() time.Time { return now })
	for _, u := range []Update{
		{ID: "cost", Name: "费用跟踪", Sessions: []string{"task:a", "task:shared"}},
		{ID: "dev", Name: "某项开发", Sessions: []string{"task:b", "task:shared"}},
	} {
		now = now.Add(time.Minute)
		if _, err := s.Apply(u); err != nil {
			t.Fatal(err)
		}
	}
	if f, ok := s.Get("cost"); !ok || f.Name != "费用跟踪" || !f.Open() {
		t.Errorf("Get(cost) = %+v, %v", f, ok)
	}
	if _, ok := s.Get("nope"); ok {
		t.Error("Get of an ID no line has")
	}
	if f, ok := s.ByKey("task:a"); !ok || f.ID != "cost" {
		t.Errorf("ByKey(task:a) = %+v, %v", f, ok)
	}
	if f, ok := s.ByKey("task:shared"); !ok || f.ID != "dev" {
		t.Errorf("a session on two lines: %+v, %v, want the one updated last", f, ok)
	}
	if _, ok := s.ByKey("task:none"); ok {
		t.Error("ByKey of a session on no line")
	}
	now = now.Add(time.Minute)
	if _, err := s.Apply(Update{ID: "dev", Close: true}); err != nil {
		t.Fatal(err)
	}
	if f, ok := s.Get("dev"); !ok || f.Open() {
		t.Errorf("Get of a closed line = %+v, %v", f, ok)
	}
	if f, ok := s.ByKey("task:shared"); !ok || f.ID != "cost" {
		t.Errorf("a session on an open line and a closed one: %+v, %v, want the open one", f, ok)
	}
	if f, ok := s.ByKey("task:b"); !ok || f.ID != "dev" || f.Open() {
		t.Errorf("a session on a closed line only: %+v, %v", f, ok)
	}
}

// Attach is the gateway putting a session on a line: first in its sessions,
// once, and only while the line is open. A line that is over stays over,
// where Apply would have reopened it.
func TestAttach(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "fronts.json")
	s := New(path, func() time.Time { return now })
	if _, err := s.Apply(Update{ID: "cost", Name: "费用跟踪", Sessions: []string{"dashboard:direct:a:general"}}); err != nil {
		t.Fatal(err)
	}
	made := now

	now = now.Add(time.Hour)
	f, err := s.Attach("cost", "task:1")
	if err != nil || !slices.Equal(f.Sessions, []string{"task:1", "dashboard:direct:a:general"}) || !f.Updated.Equal(now) {
		t.Fatalf("attached %+v, %v", f, err)
	}
	// Again: it stays where it is, and the line is not touched.
	now = now.Add(time.Hour)
	if _, err := s.Attach("cost", "dashboard:direct:a:general"); err != nil {
		t.Fatal(err)
	}
	if f, _ := New(path, nil).Get("cost"); !slices.Equal(f.Sessions, []string{"task:1", "dashboard:direct:a:general"}) || !f.Updated.Equal(made.Add(time.Hour)) {
		t.Fatalf("after attaching a session it holds: %+v", f)
	}

	if _, err := s.Attach("nope", "task:2"); !errors.Is(err, ErrNoFront) {
		t.Errorf("a line the ledger lacks: %v", err)
	}
	if _, err := s.Attach("cost", " "); err == nil {
		t.Error("an empty key attached")
	}

	// The user ends the line; a session attached after that does not bring
	// it back.
	closed, err := s.Apply(Update{ID: "cost", Close: true})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	if _, err := s.Attach("cost", "task:late"); !errors.Is(err, ErrClosed) {
		t.Fatalf("a closed line: %v, want ErrClosed", err)
	}
	for _, st := range []*Store{s, New(path, nil)} {
		f, _ := st.Get("cost")
		if f.Open() || !f.Closed.Equal(closed.Closed) || slices.Contains(f.Sessions, "task:late") || len(st.Open()) != 0 {
			t.Fatalf("after attaching to a closed line: %+v", f)
		}
	}
}

// The write an attach makes drops the lines closed too long ago; the line
// it returns is still the one the session went on, not the one that moved
// into its place.
func TestAttachAfterPrune(t *testing.T) {
	now := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	s := New("", func() time.Time { return now })
	for _, u := range []Update{{ID: "old", Name: "旧线", Close: true}, {ID: "a", Name: "线甲"}, {ID: "b", Name: "线乙"}} {
		if _, err := s.Apply(u); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(closedRetention + 24*time.Hour)
	for _, c := range []struct{ id, name, key string }{{"a", "线甲", "task:1"}, {"b", "线乙", "task:2"}} {
		f, err := s.Attach(c.id, c.key)
		if err != nil || f.ID != c.id || f.Name != c.name || !slices.Equal(f.Sessions, []string{c.key}) {
			t.Errorf("Attach(%s) = %+v, %v, want line %s with the session on it", c.id, f, err, c.name)
		}
	}
	if s.Has("old") {
		t.Error("the line closed 31 days ago is still kept")
	}
}

// A line keeps 30 sessions (§15.24 ①); the one past that pushes the oldest
// out, and what the oldest left stays under the line.
func TestAttachPastTheCap(t *testing.T) {
	if MaxSessions != 30 {
		t.Fatalf("MaxSessions = %d, want 30", MaxSessions)
	}
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	s := New("", func() time.Time { return now })
	if _, err := s.Apply(Update{ID: "cost", Name: "费用跟踪"}); err != nil {
		t.Fatal(err)
	}
	for i := range 30 {
		now = now.Add(time.Minute)
		if _, err := s.Attach("cost", fmt.Sprintf("task:%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if f, _ := s.Get("cost"); len(f.Sessions) != 30 || f.Sessions[0] != "task:29" || f.Sessions[29] != "task:0" {
		t.Fatalf("30 sessions attached: %q", f.Sessions)
	}
	left, _, err := s.AddItem(Item{Text: "最早那个会话留下的", Source: "task:0", From: FromReport})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	f, err := s.Attach("cost", "task:30")
	if err != nil || len(f.Sessions) != 30 || f.Sessions[0] != "task:30" || f.Sessions[29] != "task:1" || slices.Contains(f.Sessions, "task:0") {
		t.Fatalf("the 31st: %q, %v, want the oldest dropped", f.Sessions, err)
	}
	if _, ok := s.ByKey("task:0"); ok {
		t.Error("the session dropped is still found on the line")
	}
	if got := s.Items(); len(got) != 1 || got[0].ID != left.ID || got[0].Front != "cost" {
		t.Errorf("what the dropped session left: %+v, want it under the line still", got)
	}
}

// Ensure is the line of a thing the user started that was filed under
// none: the open line of that name, else a new one under an ID the store
// makes, which the Planner's own updates then take.
func TestEnsure(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "fronts.json")
	s := New(path, func() time.Time { return now })
	f, made, err := s.Ensure("  费用跟踪 ")
	if err != nil || !made || f.Name != "费用跟踪" || !ValidID(f.ID) || !f.Open() || !f.Created.Equal(now) {
		t.Fatalf("made %+v, %v, %v", f, made, err)
	}
	u := Update{ID: f.ID, State: ptr("在查")}
	if err := u.Validate(); err != nil {
		t.Fatalf("the ID the store made is not one a front block may name: %v", err)
	}
	again, made, err := s.Ensure("费用跟踪")
	if err != nil || made || again.ID != f.ID {
		t.Fatalf("the same name again: %+v, %v, %v, want the line there is", again, made, err)
	}
	if got := New(path, nil).Open(); len(got) != 1 || got[0].ID != f.ID {
		t.Fatalf("after a reload: %+v", got)
	}

	// A line of that name that is over is not the one: a new one is made,
	// and the old one stays closed.
	if _, err := s.Apply(Update{ID: f.ID, Close: true}); err != nil {
		t.Fatal(err)
	}
	fresh, made, err := s.Ensure("费用跟踪")
	if err != nil || !made || fresh.ID == f.ID {
		t.Fatalf("after the line closed: %+v, %v, %v, want a new line", fresh, made, err)
	}
	if old, _ := s.Get(f.ID); old.Open() {
		t.Error("the closed line was reopened")
	}

	long, _, err := s.Ensure(strings.Repeat("长", NameRunes+5))
	if err != nil || long.Name != strings.Repeat("长", NameRunes) {
		t.Fatalf("a name past the cap: %+v, %v", long, err)
	}
	if _, _, err := s.Ensure("  "); !errors.Is(err, ErrNoName) {
		t.Errorf("no name: %v", err)
	}
	for i := len(s.Open()); i < MaxOpen; i++ {
		if _, _, err := s.Ensure(fmt.Sprintf("线 %d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.Ensure("再来一条"); !errors.Is(err, ErrTooMany) {
		t.Errorf("past the cap of open lines: %v", err)
	}
	if _, made, err := s.Ensure("线 5"); err != nil || made {
		t.Errorf("a line there is, at the cap: %v, %v", made, err)
	}
}

// A line the gateway made (Ensure) says so, across a reload and the Planner
// writing it later; one the Planner or the user made (Apply) never does. The
// gateway ends its own once nothing was written to it for the time given
// and no open item shows under it, and no other line: not one made by
// Apply, not one written since, not one with an item under it — filed there
// or left by one of its sessions — and not one whose last item was struck
// since: that is the user at the line. End asks again as it closes, so a
// session put on the line meanwhile keeps it. An ended line is a closed
// one: a session attached later does not bring it back.
func TestIdleEnd(t *testing.T) {
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "fronts.json")
	s := New(path, func() time.Time { return now })
	ensure := func(name, key string) Front {
		t.Helper()
		f, made, err := s.Ensure(name)
		if err != nil || !made || !f.Auto {
			t.Fatalf("Ensure(%q) = %+v, %v, %v; want a line marked the gateway's", name, f, made, err)
		}
		if _, err := s.Attach(f.ID, key); err != nil {
			t.Fatal(err)
		}
		return f
	}
	quiet := ensure("费用跟踪", "task:aaaaaaaaaaaa")
	filed := ensure("某项开发", "task:bbbbbbbbbbbb")
	left := ensure("写周报", "task:cccccccccccc")
	if _, err := s.Apply(Update{ID: "planner-made", Name: "Planner 建的线", Sessions: []string{"task:dddddddddddd"}}); err != nil {
		t.Fatal(err)
	}
	if f, _ := s.Get("planner-made"); f.Auto {
		t.Fatal("a line Apply made is marked the gateway's")
	}
	// The Planner keeps the gateway's line up to date: still the gateway's.
	if f, err := s.Apply(Update{ID: quiet.ID, State: ptr("查完了")}); err != nil || !f.Auto {
		t.Fatalf("after the Planner wrote it: %+v, %v", f, err)
	}
	// One item filed under a line, one left by a line's session with no
	// line named.
	if _, _, err := s.AddItem(Item{Text: "还差一张图", Front: filed.ID, From: FromPlanner}); err != nil {
		t.Fatal(err)
	}
	it, _, err := s.AddItem(Item{Text: "周报没发", Source: "task:cccccccccccc", From: FromReport})
	if err != nil {
		t.Fatal(err)
	}
	if got := New(path, nil); len(got.Open()) != 4 {
		t.Fatalf("after a reload: %+v", got.Open())
	} else if f, _ := got.Get(quiet.ID); !f.Auto {
		t.Fatal("the mark did not survive a reload")
	}

	ids := func(fs []Front) []string {
		var out []string
		for _, f := range fs {
			out = append(out, f.ID)
		}
		return out
	}
	wrote := now
	// A second short of the time given: nothing is idle yet.
	now = now.Add(IdleEnd)
	if got := s.Idle(wrote.Add(-time.Second)); len(got) != 0 {
		t.Fatalf("idle before the time: %v", ids(got))
	}
	if got := ids(s.Idle(wrote)); !slices.Equal(got, []string{quiet.ID}) {
		t.Fatalf("idle = %v, want the quiet line alone: not the Planner's, not the two with an item", got)
	}
	for _, id := range []string{filed.ID, left.ID, "planner-made", "no-such-line"} {
		if f, ok := s.End(id, wrote); ok {
			t.Errorf("End(%s) closed %+v", id, f)
		}
	}
	// The item struck: the line has nothing open under it, but it was
	// touched just now, and is idle only the time given after that.
	if _, err := s.CloseItem(it.ID, ByUser); err != nil {
		t.Fatal(err)
	}
	if got := ids(s.Idle(wrote)); !slices.Equal(got, []string{quiet.ID}) {
		t.Fatalf("idle right after the item was struck = %v, want the struck item to count as the line written", got)
	}
	if f, ok := s.End(left.ID, wrote); ok {
		t.Fatalf("a line whose item was struck since was ended: %+v", f)
	}
	wrote = now // when the item was struck
	now = now.Add(IdleEnd)
	if got := ids(s.Idle(wrote)); !slices.Contains(got, left.ID) || len(got) != 2 {
		t.Fatalf("idle the time given after the strike = %v", got)
	}
	// A session put on the quiet one before it is ended keeps it.
	if _, err := s.Attach(quiet.ID, "task:eeeeeeeeeeee"); err != nil {
		t.Fatal(err)
	}
	if f, ok := s.End(quiet.ID, wrote); ok {
		t.Fatalf("a line a session was put on since was ended: %+v", f)
	}
	f, ok := s.End(left.ID, wrote)
	if !ok || f.Open() || !f.Closed.Equal(now) || !f.Updated.Equal(now) || !f.Auto {
		t.Fatalf("End = %+v, %v; want the line closed now, and written now as any close is", f, ok)
	}
	if got := ids(s.Open()); slices.Contains(got, left.ID) || len(got) != 3 {
		t.Fatalf("open after the end: %v", got)
	}
	if _, ok := s.End(left.ID, wrote); ok {
		t.Error("an ended line was ended again")
	}
	// What comes after the end does not reopen it.
	if _, err := s.Attach(left.ID, "task:ffffffffffff"); !errors.Is(err, ErrClosed) {
		t.Errorf("a session attached after the end: %v, want ErrClosed", err)
	}
	if got, _ := New(path, nil).Get(left.ID); got.Open() {
		t.Error("the end did not reach the file")
	}
}

// A line of the gateway's that says who it waits on is kept however long
// nothing is written to it: the one waited on may be someone outside, and
// their silence is not the line being over. Once the wait is cleared the
// line is idle the time given after that write, as after any other.
func TestIdleEndWaitingLine(t *testing.T) {
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	s := New(filepath.Join(t.TempDir(), "fronts.json"), func() time.Time { return now })
	waiting, _, err := s.Ensure("等客户确认配置")
	if err != nil {
		t.Fatal(err)
	}
	quiet, _, err := s.Ensure("登录页改版")
	if err != nil {
		t.Fatal(err)
	}
	if f, err := s.Apply(Update{ID: waiting.ID, Waiting: ptr("客户确认 2468 的配置")}); err != nil || !f.Auto {
		t.Fatalf("after the Planner wrote who it waits on: %+v, %v", f, err)
	}
	wrote := now
	now = now.Add(10 * IdleEnd)
	if got := s.Idle(wrote); len(got) != 1 || got[0].ID != quiet.ID {
		t.Fatalf("idle = %+v, want the line that waits on nobody alone", got)
	}
	if f, ok := s.End(waiting.ID, wrote); ok {
		t.Fatalf("a line waiting on someone was ended: %+v", f)
	}
	if _, err := s.Apply(Update{ID: waiting.ID, Waiting: ptr("")}); err != nil {
		t.Fatal(err)
	}
	if f, ok := s.End(waiting.ID, wrote); ok {
		t.Fatalf("ended as its wait was cleared: %+v", f)
	}
	wrote = now
	now = now.Add(IdleEnd)
	if f, ok := s.End(waiting.ID, wrote); !ok || f.Open() {
		t.Fatalf("End = %+v, %v; want the line ended the time given after its wait was cleared", f, ok)
	}
}

// What the user does at a line of the gateway's keeps it. Their words to
// it that the Planner took (Handed) are the line moving: no session holds
// them, and the Planner may answer with no block, so the line would
// otherwise be ended within the hour of the user speaking to it. A line the
// user edits on the page, or has back after it was over, is theirs from
// then on: never the gateway's to end again, which would undo their own act
// three days later with nothing said.
func TestIdleEndUsersLine(t *testing.T) {
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "fronts.json")
	s := New(path, func() time.Time { return now })
	made := now
	ensure := func(name string) Front {
		t.Helper()
		f, _, err := s.Ensure(name)
		if err != nil || !f.Auto {
			t.Fatalf("Ensure(%q) = %+v, %v", name, f, err)
		}
		return f
	}
	spoken, edited, back, quiet := ensure("费用跟踪"), ensure("某项开发"), ensure("写周报"), ensure("登录页改版")
	idle := func(before time.Time) []string {
		var out []string
		for _, f := range s.Idle(before) {
			out = append(out, f.ID)
		}
		slices.Sort(out)
		return out
	}
	all := []string{spoken.ID, edited.ID, back.ID, quiet.ID}
	slices.Sort(all)

	now = now.Add(IdleEnd + time.Hour)
	if got := idle(made); !slices.Equal(got, all) {
		t.Fatalf("idle = %v, want all four", got)
	}
	// The user speaks to one, edits another on the page, and the gateway
	// ends the third, which the user then has back through the Planner.
	s.Handed(spoken.ID, "这件事接着做，先别关")
	if f, err := s.Apply(Update{ID: edited.ID, Name: "某项开发（二期）", By: ByUser}); err != nil || f.Auto {
		t.Fatalf("after the user's edit: %+v, %v; want the mark gone", f, err)
	}
	if _, ok := s.End(back.ID, made); !ok {
		t.Fatal("the idle line was not ended")
	}
	if f, err := s.Apply(Update{ID: back.ID, State: ptr("接着写")}); err != nil || !f.Open() || f.Auto {
		t.Fatalf("after the line was brought back: %+v, %v; want it open and the mark gone", f, err)
	}
	if f, _ := s.Get(spoken.ID); !f.Updated.Equal(now) || !f.Auto {
		t.Fatalf("after the user spoke to it: %+v, want it written now and still the gateway's", f)
	}
	if got := idle(made); !slices.Equal(got, []string{quiet.ID}) {
		t.Fatalf("idle = %v, want the one nobody touched", got)
	}
	if f, ok := s.End(spoken.ID, made); ok {
		t.Fatalf("a line the user just spoke to was ended: %+v", f)
	}
	// Three days on, with nothing more: the one spoken to is the gateway's
	// to end again, the two the user took are not, across a reload.
	touched := now
	now = now.Add(IdleEnd)
	s = New(path, func() time.Time { return now })
	want := []string{spoken.ID, quiet.ID}
	slices.Sort(want)
	if got := idle(touched); !slices.Equal(got, want) {
		t.Fatalf("idle three days on = %v, want %v", got, want)
	}
	for _, id := range []string{edited.ID, back.ID} {
		if f, ok := s.End(id, touched); ok {
			t.Errorf("a line the user took was ended: %+v", f)
		}
	}
	// Words to a line that is over are kept, and do not bring it back.
	f, ok := s.End(quiet.ID, touched)
	if !ok {
		t.Fatal("the quiet line was not ended")
	}
	now = now.Add(time.Hour)
	s.Handed(quiet.ID, "这件事还有后续吗")
	if got, _ := s.Get(quiet.ID); got.Open() || !got.Updated.Equal(f.Updated) {
		t.Errorf("after words to an ended line: %+v, want it as it was ended", got)
	}
}
