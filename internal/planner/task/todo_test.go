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

// TestEndIdleHoldsTodoLine: a promise listed under a line of the gateway's
// making holds the line while it moves — registered, due or yet to come
// due, ticked off — as an item filed or struck does, and for as long. One
// that only sits there open does not: a to-do nobody ticks would keep its
// line in progress for good.
func TestEndIdleHoldsTodoLine(t *testing.T) {
	now := t0.Add(-4 * 24 * time.Hour)
	clock := func() time.Time { return now }
	ledger := front.New("", clock)
	proms := promise.New(promise.Config{Now: clock})
	b := New(Config{Sessions: sidecar.Open(t.TempDir(), clock), Promises: proms, Now: clock})
	line := func(name string, p promise.Promise) (string, string) {
		t.Helper()
		f, _, err := ledger.Ensure(name)
		if err != nil {
			t.Fatal(err)
		}
		if p.Text == "" {
			return f.ID, ""
		}
		p.Source, p.Front = promise.SourceUser, f.ID
		if p, err = proms.Add(p); err != nil {
			t.Fatal(err)
		}
		return f.ID, p.ID
	}
	bare, _ := line("什么都没有的事", promise.Promise{})
	stale, _ := line("待办一直没人勾的事", promise.Promise{Text: "整理笔记"})
	overdue, _ := line("待办早就过期的事", promise.Promise{Text: "交报表", Due: t0.Add(-front.IdleEnd - time.Hour)})
	lately, _ := line("待办刚到期的事", promise.Promise{Text: "回邮件", Due: t0.Add(-time.Hour)})
	coming, todo := line("待办还没到期的事", promise.Promise{Text: "对账", Due: t0.Add(48 * time.Hour)})
	// Done long ago, ahead of its due time: the due time of what is done
	// holds nothing.
	early, did := line("待办早就提前做完的事", promise.Promise{Text: "订会议室", Due: t0.Add(48 * time.Hour)})
	if err := proms.Close(did, promise.SourceUser, ""); err != nil {
		t.Fatal(err)
	}
	fresh, _ := line("刚记下待办的事", promise.Promise{})
	now = t0.Add(-time.Hour)
	if _, err := proms.Add(promise.Promise{Text: "写总结", Source: promise.SourceUser, Front: fresh}); err != nil {
		t.Fatal(err)
	}
	ended := func() []string {
		var ids []string
		for _, f := range b.EndIdle(ledger) {
			ids = append(ids, f.ID)
		}
		slices.Sort(ids)
		return ids
	}
	sorted := func(ids ...string) []string { slices.Sort(ids); return ids }

	now = t0
	if got, want := ended(), sorted(bare, stale, overdue, early); !slices.Equal(got, want) {
		t.Fatalf("ended %q, want %q: the bare line and the ones whose to-do only sits there or was done long ago", got, want)
	}
	// Ticked off, the to-do is the user at its line: the line stays as long
	// as one whose last item was struck, so a tick taken back within that
	// time finds its line.
	if err := proms.Close(todo, promise.SourceUser, ""); err != nil {
		t.Fatal(err)
	}
	if got := ended(); len(got) != 0 {
		t.Fatalf("ended %q right after the to-do was ticked off", got)
	}
	now = t0.Add(front.IdleEnd - 2*time.Hour)
	if got := ended(); len(got) != 0 {
		t.Fatalf("ended %q within %v of a due time and of the tick", got, front.IdleEnd)
	}
	now = t0.Add(front.IdleEnd - time.Minute)
	if got, want := ended(), sorted(lately, fresh); !slices.Equal(got, want) {
		t.Fatalf("ended %q, want %q: their to-dos came due, or were noted down, %v ago and nobody ticked them", got, want, front.IdleEnd)
	}
	now = t0.Add(front.IdleEnd + time.Minute)
	if got := ended(); !slices.Equal(got, []string{coming}) {
		t.Errorf("ended %q, want %q: quiet for %v since its to-do was ticked off", got, coming, front.IdleEnd)
	}
}
