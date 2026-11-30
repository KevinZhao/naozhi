package action

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/monitor/health"
	"github.com/naozhi/naozhi/internal/notify"
	"github.com/naozhi/naozhi/internal/planner/brief"
	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/journal"
)

// movingClock is a notify.Clock a test moves.
type movingClock struct{ now *time.Time }

func (c movingClock) Now() time.Time    { return *c.now }
func (movingClock) Mono() time.Duration { return 0 }

// lineAsks is a runner whose inbox and ledger share a clock the test moves,
// with the lines "cost" and "trip" in progress and "old" over. Its turns are
// the back's, with none of the user's words; answers come back as told.
type lineAsks struct {
	t      *testing.T
	r      *Runner
	g      *fakeGateway
	inbox  *notify.Notifier
	fronts *front.Store
	now    time.Time
	pushes []notify.Push
}

func newLineAsks(t *testing.T) *lineAsks {
	t.Helper()
	r, g, _, _, _ := newRunner(t)
	// A weekday morning, outside quiet hours: a question is pushed.
	a := &lineAsks{t: t, r: r, g: g, now: time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local)}
	a.inbox = notify.New(notify.Config{Clock: movingClock{&a.now}, System: func(string, string) error { return nil }})
	a.inbox.SetBrowser(browserFunc(func(p notify.Push) { a.pushes = append(a.pushes, p) }))
	a.inbox.HandleDecisions(HandlerAsk, r.decideAsk)
	r.cfg.Inbox = a.inbox
	r.cfg.Now = func() time.Time { return a.now }
	a.fronts = front.New("", r.cfg.Now)
	for _, u := range []front.Update{{ID: "cost", Name: "费用跟踪"}, {ID: "trip", Name: "出差"}, {ID: "old", Name: "旧事"}, {ID: "old", Close: true}} {
		if _, err := a.fronts.Apply(u); err != nil {
			t.Fatal(err)
		}
	}
	r.cfg.Front, r.cfg.Items, r.cfg.Fronts = a.fronts.Apply, a.fronts, a.fronts
	return a
}

// ask runs one ask block of the back's and returns the receipt of what was
// not run, "" for none.
func (a *lineAsks) ask(body string) string {
	a.t.Helper()
	a.g.unrun, a.g.notes = nil, nil
	a.r.Handle("汇报里留了要你定的事。\n" + block(body))
	if len(a.g.notes) != 0 {
		a.t.Errorf("lines in the conversation: %q, want none", a.g.notes)
	}
	return strings.Join(a.g.unrun, "\n")
}

// open are the open questions about line id.
func (a *lineAsks) open(id string) []notify.Item {
	var out []notify.Item
	for _, it := range a.inbox.Sourced(front.AskSource(id)) {
		if it.State == notify.StateOpen {
			out = append(out, it)
		}
	}
	return out
}

const (
	costAsk  = `{"type":"ask","front":"cost","question":"11 月多出的 3 台实例退不退？","options":["退掉","留到月底","先不动"],"why":"它们 7 天没有流量，退掉每月省 40%"}`
	costAsk2 = `{"type":"ask","front":"cost","question":"预留实例续不续？","options":["续一年","不续"],"why":"下周到期"}`
	tripAsk  = `{"type":"ask","front":"trip","question":"周三的航班改不改签？","options":["改到周四","不改"],"why":"周三下午的会改期了"}`
)

// A question naming a line of work is that line's question of the day
// (D151): one card a line a day. The card is a question (the morning brief
// closes none), its source the line's, what the Planner would pick the first
// answer and why it would the card's line. A second one the same day is not
// asked, answered or not, and the receipt says the line was asked today so
// the Planner folds it into the next; another line's is its own; the next
// day the line may be asked again.
func TestAskFrontOnceADay(t *testing.T) {
	a := newLineAsks(t)
	if got := a.ask(costAsk); got != "" {
		t.Fatalf("the first question of the day got a receipt: %s", got)
	}
	cards := a.open("cost")
	if len(cards) != 1 {
		t.Fatalf("open questions about the line = %+v, want one", cards)
	}
	card := cards[0]
	if card.Kind != notify.KindQuestion || card.Unit != frontKey || card.Why != "它们 7 天没有流量，退掉每月省 40%" ||
		!slices.Equal(card.Decision.Actions, []notify.Action{"退掉", "留到月底", "先不动"}) {
		t.Errorf("card = %+v, want a question with the recommended answer first and its reason", card)
	}
	var payload askCard
	if err := json.Unmarshal(card.Decision.Payload, &payload); err != nil || payload.Front != "cost" || payload.By != backKey {
		t.Errorf("payload = %s (%v), want the line and the asker", card.Decision.Payload, err)
	}
	if len(a.pushes) != 1 {
		t.Errorf("pushes = %+v, want the question pushed once", a.pushes)
	}

	// The same day, the first still open: not asked, and said so.
	got := a.ask(costAsk2)
	if len(a.open("cost")) != 1 || a.open("cost")[0].ID != card.ID {
		t.Fatalf("a second question the same day changed the line's card: %+v", a.open("cost"))
	}
	for _, want := range []string{"第 1 块（ask「预留实例续不续？」）：今天这件事已经问过用户", "「11 月多出的 3 台实例退不退？」", "还没回答", "并进下一次提问"} {
		if !strings.Contains(got, want) {
			t.Errorf("receipt lacks %q: %s", want, got)
		}
	}
	if len(a.pushes) != 1 {
		t.Errorf("pushes = %d, want no second one", len(a.pushes))
	}

	// Another line is asked about all the same.
	if got := a.ask(tripAsk); got != "" || len(a.open("trip")) != 1 {
		t.Fatalf("another line's question: receipt %q, open %+v", got, a.open("trip"))
	}

	// Answered: the answer goes back to the session that asked, with the
	// question and the line it was about.
	if err := a.inbox.Decide(card.ID, "退掉"); err != nil {
		t.Fatal(err)
	}
	if len(a.g.told) != 1 || !strings.Contains(a.g.told[0], "你问用户的「11 月多出的 3 台实例退不退？」，用户的回答：退掉。问的是工作线「费用跟踪」（id cost）上的事") {
		t.Errorf("told = %q, want the answer with its question and line", a.g.told)
	}
	// Still the same day: answered is asked too.
	a.now = a.now.Add(3 * time.Hour)
	if got := a.ask(costAsk2); !strings.Contains(got, "今天这件事已经问过用户") || !strings.Contains(got, "他选了「退掉」") || len(a.open("cost")) != 0 {
		t.Errorf("a question after the day's was answered: receipt %q, open %+v", got, a.open("cost"))
	}

	// The next day the line is asked again.
	a.now = a.now.Add(24 * time.Hour)
	if got := a.ask(costAsk2); got != "" || len(a.open("cost")) != 1 || a.open("cost")[0].Title != "预留实例续不续？" {
		t.Fatalf("the next day's question: receipt %q, open %+v", got, a.open("cost"))
	}
}

// A line's question of an earlier day that was never answered gives way to
// the new one: the line keeps one card, the latest, and the old one closes
// saying why, as a question settled elsewhere does.
func TestAskFrontReplacesYesterdays(t *testing.T) {
	a := newLineAsks(t)
	a.ask(tripAsk)
	old := a.open("trip")[0]
	a.now = a.now.Add(24 * time.Hour)
	if got := a.ask(`{"type":"ask","front":"trip","question":"酒店订哪家？","options":["会场旁边","市中心"]}`); got != "" {
		t.Fatalf("the next day's question got a receipt: %s", got)
	}
	cards := a.open("trip")
	if len(cards) != 1 || cards[0].Title != "酒店订哪家？" || cards[0].Why != "Planner 问你" {
		t.Fatalf("open questions about the line = %+v, want the new one alone", cards)
	}
	if it, _ := a.inbox.Item(old.ID); it.State != notify.StateClosed || it.ClosedWhy != askSuperseded || it.Decision.Answer != "" {
		t.Errorf("yesterday's question = %+v, want closed as superseded, unanswered", it)
	}
}

// The line must be one in progress: an ID no line has is the block's fault,
// and a line that is over has nothing left to decide. A question about a
// line carries options, and none about a patrol finding names a line.
func TestAskFrontRefused(t *testing.T) {
	a := newLineAsks(t)
	for _, tc := range []struct{ body, want string }{
		{`{"type":"ask","front":"nope","question":"退不退？","options":["退","不退"]}`, "没有 id 为 nope 的工作线"},
		{`{"type":"ask","front":"old","question":"退不退？","options":["退","不退"]}`, "工作线「旧事」已经结束，这个提问没有发出"},
		{`{"type":"ask","front":"cost","question":"退不退？","options":[]}`, "带 front 的 ask 要给 options"},
		{`{"type":"ask","front":"cost","finding":"ws_abcd1234/stale-doc","question":"退不退？","options":["退"]}`, "带 finding 的 ask 不带 front"},
		{`{"type":"ask","front":"Cost!","question":"退不退？","options":["退"]}`, "front 要写已有工作线的 id"},
		{`{"type":"ask","front":"cost","question":"退不退？","options":["退"],"why":"` + strings.Repeat("长", askWhyRunes+1) + `"}`, "why 超过 200 字"},
	} {
		a.g.notes = nil
		a.g.unrun = nil
		a.r.Handle(block(tc.body))
		if got := strings.Join(a.g.unrun, "\n"); !strings.Contains(got, tc.want) {
			t.Errorf("%s: receipt %q, want %q", tc.body, got, tc.want)
		}
		if open, _ := a.inbox.List(0); len(open) != 0 {
			t.Fatalf("%s: asked all the same: %+v", tc.body, open)
		}
	}
	// With no ledger wired no line can be named.
	a.r.cfg.Fronts = nil
	a.g.unrun = nil
	a.r.Handle(block(costAsk))
	if got := strings.Join(a.g.unrun, "\n"); !strings.Contains(got, "没有工作线台账") {
		t.Errorf("receipt without a ledger = %q", got)
	}
	if open, _ := a.inbox.List(0); len(open) != 0 {
		t.Errorf("asked without a ledger: %+v", open)
	}
}

// The morning brief closes the notices it listed and leaves a line's
// question open: it waits on the user's answer, not on being read.
func TestAskFrontOutlivesTheBrief(t *testing.T) {
	a := newLineAsks(t)
	a.ask(costAsk)
	a.r.Handle(block(`{"type":"notify","title":"周报已发布","why":"顺手看一眼","level":"timely","link":""}`))
	open, _ := a.inbox.List(0)
	if len(open) != 2 {
		t.Fatalf("inbox = %+v, want the question and the notice", open)
	}
	j, err := journal.Open(filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { j.Close() })
	b := brief.New(brief.Config{
		Now:     func() time.Time { return a.now },
		Journal: j,
		Health:  func() health.Snapshot { return health.Snapshot{} },
		Inbox:   func() []notify.Item { open, _ := a.inbox.List(0); return open },
		Push:    func(notify.Push) bool { return true },
		Carried: a.inbox.Carried,
	})
	b.Check()
	if sent := b.Recent(1); len(sent) != 1 || !sent[0].Sent {
		t.Fatalf("briefs = %+v, want today's sent", sent)
	}
	open, _ = a.inbox.List(0)
	if len(open) != 1 || open[0].Source != front.AskSource("cost") || open[0].Decision == nil {
		t.Errorf("after the brief the inbox holds %+v, want the line's question alone", open)
	}
}
