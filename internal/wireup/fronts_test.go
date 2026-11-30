package wireup

import (
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/planner/front"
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
