package front

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/planner/journal"
)

// journaled is a Store whose writes go to a journal in a temp directory, on
// a clock the test moves; lines reads back what was journaled.
type journaled struct {
	t   *testing.T
	s   *Store
	j   *journal.Journal
	now time.Time
}

func newJournaled(t *testing.T) *journaled {
	t.Helper()
	j, err := journal.Open(filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { j.Close() })
	r := &journaled{t: t, j: j, now: time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)}
	r.s = New("", func() time.Time { return r.now })
	r.s.SetJournal(j)
	return r
}

// lines are the kind=front entries journaled, in order, as "line event …":
// the fields of each that are set.
func (r *journaled) lines() []string {
	r.t.Helper()
	es, err := r.j.Read(r.now.Add(-24*time.Hour), r.now.Add(24*time.Hour))
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		id, c, ok := ChangeOf(e)
		if !ok {
			r.t.Fatalf("entry %+v is no change", e)
		}
		parts := []string{id, c.Event}
		if c.Name != "" {
			parts = append(parts, "name="+c.Name)
		}
		for _, f := range []struct {
			name string
			v    *string
		}{{"state", c.State}, {"next", c.Next}, {"waiting", c.Waiting}} {
			if f.v != nil {
				parts = append(parts, f.name+"="+*f.v)
			}
		}
		if c.Decision != "" {
			parts = append(parts, "decision="+c.Decision)
		}
		if len(c.Sessions) > 0 {
			parts = append(parts, "sessions="+strings.Join(c.Sessions, ","))
		}
		if c.Text != "" {
			parts = append(parts, "text="+c.Text)
		}
		if c.By != "" {
			parts = append(parts, "by="+c.By)
		}
		out = append(out, strings.Join(parts, " "))
	}
	return out
}

func (r *journaled) want(want ...string) {
	r.t.Helper()
	if got := r.lines(); fmt.Sprint(got) != fmt.Sprint(want) {
		r.t.Fatalf("journaled:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

// Every write that changes something of a line is one journal entry about
// it, saying what changed and no more; a write that leaves the line as it
// was is none.
func TestJournalLine(t *testing.T) {
	r := newJournaled(t)
	const a, b = "task:aaaaaaaaaaaa", "task:bbbbbbbbbbbb"
	if _, err := r.s.Apply(Update{ID: "cost", Name: "费用跟踪", State: ptr("等报价"), Sessions: []string{a}}); err != nil {
		t.Fatal(err)
	}
	// The same again: nothing changed, nothing told.
	if _, err := r.s.Apply(Update{ID: "cost", Name: "费用跟踪", State: ptr("等报价"), Sessions: []string{a}}); err != nil {
		t.Fatal(err)
	}
	// Only what changed is told: the next step and a decision, not the
	// state written again as it was; the user's edit says whose it is.
	if _, err := r.s.Apply(Update{ID: "cost", State: ptr("等报价"), Next: ptr("比价"), Decision: "按账单口径"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.Apply(Update{ID: "cost", Waiting: ptr("商务"), By: ByUser}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.Apply(Update{ID: "cost", Waiting: ptr("")}); err != nil {
		t.Fatal(err)
	}
	// A session the gateway puts on it, once.
	if _, err := r.s.Attach("cost", b); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.Attach("cost", b); err != nil {
		t.Fatal(err)
	}
	// Ended, ended again (nothing), written again (reopened).
	if _, err := r.s.Apply(Update{ID: "cost", Close: true, By: ByUser}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.Apply(Update{ID: "cost", Close: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.Attach("cost", "task:cccccccccccc"); err == nil {
		t.Fatal("a session attached to a line that is over")
	}
	if _, err := r.s.Apply(Update{ID: "cost", Next: ptr("接着比价")}); err != nil {
		t.Fatal(err)
	}
	// A line the gateway makes for a dispatch; found again, nothing.
	f, made, err := r.s.Ensure("出差")
	if err != nil || !made {
		t.Fatal(made, err)
	}
	if _, made, _ := r.s.Ensure("出差"); made {
		t.Fatal("made twice")
	}
	r.want(
		"cost made name=费用跟踪 state=等报价 sessions="+a,
		"cost update next=比价 decision=按账单口径",
		"cost update waiting=商务 by=user",
		"cost update waiting=",
		"cost session sessions="+b,
		"cost closed by=user",
		"cost reopened next=接着比价",
		f.ID+" made name=出差",
	)
}

// An open item filed or closed is told under the line it shows under: the
// one it was filed under, else the open line holding its source session;
// one under no line is not told.
func TestJournalItems(t *testing.T) {
	r := newJournaled(t)
	const a = "task:aaaaaaaaaaaa"
	if _, err := r.s.Apply(Update{ID: "cost", Name: "费用跟踪", Sessions: []string{a}}); err != nil {
		t.Fatal(err)
	}
	mine, _, err := r.s.AddItem(Item{Text: "复核金额", Front: "cost", From: FromUser})
	if err != nil {
		t.Fatal(err)
	}
	// The same again files nothing.
	if _, added, _ := r.s.AddItem(Item{Text: "复核金额", Front: "cost", From: FromUser}); added {
		t.Fatal("filed twice")
	}
	// A report's leftovers, filed under no line: told under the line that
	// holds the session.
	left := func(it Item) bool { return it.From == FromReport && it.Source == a }
	r.s.ReconcileText(left, []Item{{Text: "问商务", Source: a, From: FromReport}, {Text: "补发票", Source: a, From: FromReport}}, ByReport)
	// The next report says one of them still: the other closes.
	r.s.ReconcileText(left, []Item{{Text: "补发票", Source: a, From: FromReport}}, ByReport)
	// An item of no line: the patrol's on a workspace.
	if _, _, err := r.s.AddItem(Item{Text: "默认分支 CI 红", Workspace: "ws_aaaaaaaa", Source: "check:ci", From: FromPatrol}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.CloseItem(mine.ID, ByUser); err != nil {
		t.Fatal(err)
	}
	// Closed already: nothing more.
	if _, err := r.s.CloseItem(mine.ID, ByUser); err != nil {
		t.Fatal(err)
	}
	byFact := r.s.CloseItems(left, ByFact)
	// The user striking one that closed already takes it over (not filed
	// again for a week): it closed once, and is told once.
	if len(byFact) != 1 {
		t.Fatalf("closed by fact: %+v", byFact)
	}
	if it, err := r.s.CloseItem(byFact[0].ID, ByUser); err != nil || it.ClosedBy != ByUser {
		t.Fatalf("struck after it closed: %+v, %v", it, err)
	}
	r.want(
		"cost made name=费用跟踪 sessions="+a,
		"cost item text=复核金额 by=user",
		"cost item text=问商务 by=report",
		"cost item text=补发票 by=report",
		"cost item_done text=问商务 by=report",
		"cost item_done text=复核金额 by=user",
		"cost item_done text=补发票 by=fact",
	)
}

// What the user said to a line that the gateway handed to the Planner is
// one entry, cut to what a record keeps of a message; with no journal
// nothing is written and nothing breaks.
func TestJournalHanded(t *testing.T) {
	r := newJournaled(t)
	r.s.Handed("cost", "  那几台还在吗  ")
	r.s.Handed("cost", strings.Repeat("长", HandedRunes+50))
	got := r.lines()
	if len(got) != 2 || got[0] != "cost handed text=那几台还在吗" {
		t.Fatalf("journaled %q", got)
	}
	if n := len([]rune(strings.TrimPrefix(got[1], "cost handed text="))); n > HandedRunes+3 {
		t.Errorf("the words kept are %d runes, cap %d", n, HandedRunes)
	}

	plain := New("", nil)
	plain.Handed("cost", "没有日志也不出错")
	if _, err := plain.Apply(Update{ID: "cost", Name: "费用跟踪"}); err != nil {
		t.Fatal(err)
	}
}

// An entry of another kind, or about no line, is no change.
func TestChangeOf(t *testing.T) {
	for _, e := range []journal.Entry{
		{Kind: journal.KindNote, Unit: Unit("cost"), Data: []byte(`{"event":"made"}`)},
		{Kind: journal.KindFront, Unit: "task:aaaaaaaaaaaa", Data: []byte(`{"event":"made"}`)},
		{Kind: journal.KindFront, Unit: Unit("cost"), Data: []byte(`{}`)},
		{Kind: journal.KindFront, Unit: Unit("cost"), Data: []byte(`not json`)},
	} {
		if id, c, ok := ChangeOf(e); ok {
			t.Errorf("ChangeOf(%+v) = %q, %+v", e, id, c)
		}
	}
	if id, c, ok := ChangeOf(journal.Entry{Kind: journal.KindFront, Unit: Unit("cost"), Data: []byte(`{"event":"closed","by":"user"}`)}); !ok || id != "cost" || c.Event != ChangeClosed || c.By != ByUser {
		t.Errorf("ChangeOf = %q, %+v, %v", id, c, ok)
	}
}

// The gateway ending a line of its own is journaled as the line's end, said
// to be the gateway's; an End that ends nothing tells nothing.
func TestJournalGatewayEnd(t *testing.T) {
	r := newJournaled(t)
	f, _, err := r.s.Ensure("费用跟踪")
	if err != nil {
		t.Fatal(err)
	}
	made := r.now
	if _, ok := r.s.End(f.ID, made.Add(-time.Second)); ok {
		t.Fatal("a line written since was ended")
	}
	r.now = made.Add(IdleEnd)
	if _, ok := r.s.End(f.ID, made); !ok {
		t.Fatal("the idle line was not ended")
	}
	if _, ok := r.s.End(f.ID, made); ok {
		t.Fatal("ended twice")
	}
	es, err := r.j.Read(made.Add(-time.Hour), r.now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range es {
		id, c, ok := ChangeOf(e)
		if !ok || id != f.ID {
			t.Fatalf("entry %+v", e)
		}
		got = append(got, c.Event+" by="+c.By)
	}
	if want := []string{ChangeMade + " by=", ChangeClosed + " by=" + ByGateway}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("journaled %v, want %v", got, want)
	}
}
