package task

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/promise"
	"github.com/naozhi/naozhi/internal/planner/sidecar"
)

// TestTodos: the promises listed under a line of work in progress are read
// off the line, in the 任务 list's order and with its rows — the user's own
// to-dos marked as theirs — the archived ones left out. One under a line
// that is over, or under none, is under none of the lines asked for; the
// 任务 list still lists every one of them.
func TestTodos(t *testing.T) {
	now := t0
	clock := func() time.Time { return now }
	proms := promise.New(promise.Config{Now: clock})
	add := func(p promise.Promise) promise.Promise {
		t.Helper()
		p, err := proms.Add(p)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	now = t0.Add(-3 * 24 * time.Hour)
	longDone := add(promise.Promise{Text: "上周的对账", Source: promise.SourceUser, Front: "cost"})
	if err := proms.Close(longDone.ID, promise.SourceUser, ""); err != nil {
		t.Fatal(err)
	}
	now = t0.Add(-2 * time.Hour)
	remind := add(promise.Promise{Text: "对 11 月的账单（会议「周会」）", Due: t0.Add(20 * time.Hour), Source: promise.SourceUser, CloseWhen: "你做完这件事", Front: "cost"})
	planners := add(promise.Promise{Text: "复查预留实例的报价", CloseWhen: "报价回来了", Front: "cost"})
	justDone := add(promise.Promise{Text: "发报价单", Source: promise.SourceUser, Front: "cost"})
	overLine := add(promise.Promise{Text: "收尾旧项目", Source: promise.SourceUser, Front: "old"})
	loose := add(promise.Promise{Text: "订机票", Source: promise.SourceUser})
	now = t0.Add(-time.Hour)
	if err := proms.Close(justDone.ID, promise.SourceUser, ""); err != nil {
		t.Fatal(err)
	}
	now = t0
	b := New(Config{Promises: proms, Now: clock})

	cost := front.Front{ID: "cost", Name: "费用跟踪"}
	trip := front.Front{ID: "trip", Name: "出差"}
	got := b.Todos([]front.Front{cost, trip})
	if len(got) != 1 {
		t.Fatalf("todos = %+v, want only line cost to have any", got)
	}
	var rows []string
	for _, r := range got["cost"] {
		rows = append(rows, r.ID+"|"+string(r.State)+"|"+string(r.Kind))
	}
	// What is in progress, then what is yet to remind of, then what is done.
	want := []string{planners.ID + "|doing|promise", remind.ID + "|remind|promise", justDone.ID + "|done|promise"}
	if !slices.Equal(rows, want) {
		t.Fatalf("line cost's todos = %q, want %q", rows, want)
	}
	if p, r, d := got["cost"][0], got["cost"][1], got["cost"][2]; p.Mine || !r.Mine || !d.Mine ||
		r.Title != "对 11 月的账单（会议「周会」）" || !r.Due.Equal(t0.Add(20*time.Hour)) || r.CloseWhen != "你做完这件事" || d.By != ByUser {
		t.Errorf("rows = %+v", got["cost"])
	}
	// A row says whose it is to the page, never which line: the page reads
	// that off the line.
	data, err := json.Marshal(got["cost"][1])
	if err != nil {
		t.Fatal(err)
	}
	if s := string(data); !strings.Contains(s, `"mine":true`) || strings.Contains(s, "front") || strings.Contains(s, "Front") {
		t.Errorf("row on the wire = %s", s)
	}
	if data, _ := json.Marshal(got["cost"][0]); strings.Contains(string(data), "mine") {
		t.Errorf("the Planner's own promise on the wire = %s", data)
	}

	// The 任务 list lists them all as before, on a line or not.
	var listed []string
	for _, r := range b.List() {
		listed = append(listed, r.ID)
	}
	slices.Sort(listed)
	all := []string{remind.ID, planners.ID, justDone.ID, overLine.ID, loose.ID}
	slices.Sort(all)
	if !slices.Equal(listed, all) {
		t.Errorf("the list = %q, want %q", listed, all)
	}

	// With no promise store a line has none.
	if got := New(Config{Now: clock}).Todos([]front.Front{cost}); len(got) != 0 {
		t.Errorf("todos with no promises wired = %+v", got)
	}
}

// TestEndIdleHoldsTodoLine: a line of the gateway's making with an open
// promise listed under it — a to-do of the user's still to be done — is not
// ended for being quiet; once the promise is closed it is.
func TestEndIdleHoldsTodoLine(t *testing.T) {
	now := t0.Add(-4 * 24 * time.Hour)
	clock := func() time.Time { return now }
	ledger := front.New("", clock)
	proms := promise.New(promise.Config{Now: clock})
	b := New(Config{Sessions: sidecar.Open(t.TempDir(), clock), Promises: proms, Now: clock})
	held, _, err := ledger.Ensure("带着待办的事")
	if err != nil {
		t.Fatal(err)
	}
	bare, _, err := ledger.Ensure("什么都没有的事")
	if err != nil {
		t.Fatal(err)
	}
	p, err := proms.Add(promise.Promise{Text: "对账", Source: promise.SourceUser, Front: held.ID})
	if err != nil {
		t.Fatal(err)
	}
	now = t0
	ended := b.EndIdle(ledger)
	if len(ended) != 1 || ended[0].ID != bare.ID {
		t.Fatalf("ended %+v, want only the line with nothing under it", ended)
	}
	if f, _ := ledger.Get(held.ID); !f.Open() {
		t.Fatalf("the line with an open to-do was ended: %+v", f)
	}
	if err := proms.Close(p.ID, promise.SourceUser, ""); err != nil {
		t.Fatal(err)
	}
	if ended := b.EndIdle(ledger); len(ended) != 1 || ended[0].ID != held.ID {
		t.Errorf("with the to-do done: ended %+v, want its line", ended)
	}
}
