package action

import (
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/planner/promise"
)

// A promise block may name the line of work it is listed under and say it
// is the user's own to-do (§15.24): the fields parse, and an ID no line
// could have is the block's fault.
func TestParsePromiseFront(t *testing.T) {
	b := Parse(block(`{"type":"promise","text":"交报告","due":"2026-12-04T09:00:00+08:00","close_when":"","front":" cost ","todo":true}`))[0]
	if b.Err != nil || b.Promise == nil || b.Promise.Front != "cost" || !b.Promise.Todo {
		t.Fatalf("promise = %+v, err %v; want it on line cost, the user's own", b.Promise, b.Err)
	}
	// Neither is needed: a promise as it was written before.
	b = Parse(block(`{"type":"promise","text":"明早提醒你看 CI","due":"","close_when":""}`))[0]
	if b.Err != nil || b.Promise.Front != "" || b.Promise.Todo {
		t.Errorf("promise = %+v, err %v; want no line, the Planner's own", b.Promise, b.Err)
	}
	b = Parse(block(`{"type":"promise","text":"交报告","front":"费用 跟踪"}`))[0]
	if b.Err == nil || !strings.Contains(b.Err.Error(), "front 要写已有工作线的 id") {
		t.Errorf("err = %v, want a name in place of an ID refused", b.Err)
	}
}

// A promise naming a line in progress is listed under it. One naming a line
// the ledger does not have, or one that is over, is registered all the same
// on no line — what the user was told would be remembered does not hang on
// an ID — and the Planner is told so without being asked to send it again.
func TestPromiseFront(t *testing.T) {
	cases := []struct {
		name, front string
		line        string // the line it is registered under
		told        string // in the receipt; "" is no receipt
	}{
		{name: "a line in progress", front: "cost", line: "cost"},
		{name: "no line named"},
		{name: "a line the ledger does not have", front: "nowhere", told: "没有 id 为 nowhere 的工作线"},
		{name: "a line that is over", front: "old", told: "工作线「旧事」已经结束"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := newLineAsks(t)
			proms := promise.New(promise.Config{})
			a.r.cfg.Promises = proms
			field := ""
			if c.front != "" {
				field = `,"front":"` + c.front + `"`
			}
			a.r.Handle(block(`{"type":"promise","text":"对一下 11 月的账单","due":"2026-12-04T09:00:00+08:00","close_when":"账单对完"` + field + `}`))
			open, _ := proms.List(0)
			if len(open) != 1 || open[0].Front != c.line || open[0].Todo() || open[0].CloseWhen != "账单对完" {
				t.Fatalf("promises = %+v, want one of the Planner's own on line %q", open, c.line)
			}
			if len(a.g.notes) != 0 {
				t.Errorf("lines in the conversation: %q, want none", a.g.notes)
			}
			got := strings.Join(a.g.unrun, "\n")
			if c.told == "" {
				if got != "" {
					t.Errorf("receipt %q, want none", got)
				}
				return
			}
			for _, want := range []string{"动作块都执行了", "第 1 块（promise「对一下 11 月的账单」）：已登记，但没有挂到事上", c.told, "不用重发"} {
				if !strings.Contains(got, want) {
					t.Errorf("receipt %q lacks %q", got, want)
				}
			}
		})
	}

	// With no ledger wired the promise is kept too.
	r, g, _, _, _ := newRunner(t)
	proms := promise.New(promise.Config{})
	r.cfg.Promises = proms
	r.Handle(block(`{"type":"promise","text":"对一下账单","front":"cost"}`))
	if open, _ := proms.List(0); len(open) != 1 || open[0].Front != "" {
		t.Errorf("promises = %+v, want one on no line", open)
	}
	if len(g.unrun) != 1 || !strings.Contains(g.unrun[0], "这台网关没有工作线台账") {
		t.Errorf("receipt = %q", g.unrun)
	}
}

// A promise block marked todo is the user's own to-do: registered as theirs
// (promise.SourceUser), so its due time reminds them and wakes no Planner,
// and it stays open past its reminder. Unmarked, it is the Planner's own
// and wakes it.
func TestPromiseTodo(t *testing.T) {
	a := newLineAsks(t)
	now := a.now
	proms := promise.New(promise.Config{Now: func() time.Time { return now }})
	a.r.cfg.Promises = proms
	w := &wakes{}
	proms.SetReminder(w)
	due := now.Add(time.Hour).Format(time.RFC3339)
	a.r.Handle(block(`{"type":"promise","text":"交 11 月的报告","due":"`+due+`","close_when":"","front":"cost","todo":true}`) + "\n" +
		block(`{"type":"promise","text":"复查 CI","due":"`+due+`","close_when":"CI 绿了","front":"cost"}`))
	open, _ := proms.List(0)
	if len(open) != 2 || !open[0].Todo() || open[0].Front != "cost" || open[1].Todo() || open[1].Front != "cost" {
		t.Fatalf("promises = %+v, want the user's to-do and the Planner's own, both on line cost", open)
	}
	if len(a.g.unrun) != 0 {
		t.Errorf("receipt %q, want none", a.g.unrun)
	}
	now = now.Add(time.Hour)
	proms.Check()
	if len(w.due) != 2 || len(w.woke) != 1 || w.woke[0] != "复查 CI" {
		t.Errorf("reminded %q, woke %q: want both reminded, only the Planner's own woken", w.due, w.woke)
	}
	if got, _ := proms.Get(open[0].ID); got.State != promise.StateOpen {
		t.Errorf("the user's to-do %+v: want it open past its reminder", got)
	}
}

// wakes is a promise.Reminder and promise.Waker recording what it is given.
type wakes struct{ due, woke []string }

func (w *wakes) Due(p promise.Promise)  { w.due = append(w.due, p.Text) }
func (w *wakes) Closed(promise.Promise) {}
func (w *wakes) Wake(p promise.Promise, _ func(error)) error {
	w.woke = append(w.woke, p.Text)
	return nil
}
