package wireup

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/notify"
	"github.com/naozhi/naozhi/internal/planner/action"
	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/journal"
	"github.com/naozhi/naozhi/internal/planner/sidecar"
	"github.com/naozhi/naozhi/internal/planner/task"
)

// The health loop calls the sweep every minute; it looks the gateway's
// lines over once an hour, the first time at once: a line that turned idle
// inside the hour is ended by the next look, not before.
func TestIdleFronts(t *testing.T) {
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	ledger := front.New("", clock)
	board := task.New(task.Config{Sessions: sidecar.Open("", clock), Now: clock})
	sweep := IdleFronts(board, ledger, clock)
	first, _, err := ledger.Ensure("费用跟踪")
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(30 * time.Minute)
	second, _, err := ledger.Ensure("某项开发")
	if err != nil {
		t.Fatal(err)
	}
	open := func(id string) bool {
		f, _ := ledger.Get(id)
		return f.Open()
	}

	now = first.Updated.Add(front.IdleEnd)
	sweep()
	if open(first.ID) || !open(second.ID) {
		t.Fatalf("three days after the first: first open %v, second open %v; want the first ended alone", open(first.ID), open(second.ID))
	}
	// The second is idle now, but the hour is not up.
	now = now.Add(idleFrontsEvery - time.Minute)
	sweep()
	if !open(second.ID) {
		t.Fatal("looked over again inside the hour")
	}
	now = now.Add(time.Minute)
	sweep()
	if open(second.ID) {
		t.Fatal("the next hour's look left an idle line of the gateway's open")
	}
}

// The Planner's question about a line of work closes with what the ledger
// journals of the line: the line ended — by a block or the user (Apply) or
// by the gateway's own sweep (End) — or the user's words to it handed to
// the Planner. Another line's question, and any other write of the line,
// leave it open.
func TestLineAsks(t *testing.T) {
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	j, err := journal.Open(filepath.Join(t.TempDir(), "journal"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { j.Close() })
	ledger := front.New("", clock)
	ledger.SetJournal(j)
	inbox := notify.New(notify.Config{System: func(string, string) error { return nil }})
	runner := action.New(action.Config{Inbox: inbox, Fronts: ledger, Now: clock})
	LineAsks(j, runner.LineOver, runner.LineSaid)
	LineAsks(nil, runner.LineOver, runner.LineSaid)

	ask := func(id string) notify.Item {
		t.Helper()
		it, opened := inbox.Add(notify.Item{Kind: notify.KindQuestion, Title: "退不退？", Source: front.AskSource(id)})
		if !opened {
			t.Fatalf("the question about %s was not opened", id)
		}
		return it
	}
	why := func(it notify.Item) string {
		t.Helper()
		got, _ := inbox.Item(it.ID)
		if got.State == notify.StateOpen {
			return "open"
		}
		return got.ClosedWhy
	}
	for _, id := range []string{"cost", "trip", "blog"} {
		if _, err := ledger.Apply(front.Update{ID: id, Name: "事 " + id}); err != nil {
			t.Fatal(err)
		}
	}
	auto, _, err := ledger.Ensure("网关自建的事")
	if err != nil {
		t.Fatal(err)
	}
	cost, trip, made, other := ask("cost"), ask("trip"), ask(auto.ID), ask("blog")

	// A write that ends nothing.
	state := "对完 11 月账单"
	if _, err := ledger.Apply(front.Update{ID: "cost", State: &state}); err != nil {
		t.Fatal(err)
	}
	if got := why(cost); got != "open" {
		t.Fatalf("a line's update closed its question: %s", got)
	}
	if _, err := ledger.Apply(front.Update{ID: "cost", Close: true, By: front.ByUser}); err != nil {
		t.Fatal(err)
	}
	ledger.Handed("trip", "先别改签")
	now = now.Add(front.IdleEnd + time.Hour)
	if _, ok := ledger.End(auto.ID, now.Add(-front.IdleEnd)); !ok {
		t.Fatal("the gateway's idle line was not ended")
	}
	if got := [...]string{why(cost), why(trip), why(made), why(other)}; got != [...]string{"这件事已经结束", "你已在对话里说了", "这件事已经结束", "open"} {
		t.Errorf("questions closed for %q", got)
	}
}
