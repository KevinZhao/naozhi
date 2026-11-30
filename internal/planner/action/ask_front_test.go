package action

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/naozhi/naozhi/internal/monitor/health"
	"github.com/naozhi/naozhi/internal/notify"
	"github.com/naozhi/naozhi/internal/planner/brief"
	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/journal"
	"github.com/naozhi/naozhi/internal/planner/task"
)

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
	a.inbox = notify.New(notify.Config{Clock: rigClock{&a.now}, System: func(string, string) error { return nil }})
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
// saying why, with nothing for "要你处理" to show of it.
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
	if it, _ := a.inbox.Item(old.ID); it.State != notify.StateClosed || it.ClosedWhy != askSuperseded || !it.Quiet || it.Decision.Answer != "" {
		t.Errorf("yesterday's question = %+v, want closed quietly as superseded, unanswered", it)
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

// A reason that ran long is cut to what the card shows, the question asked
// all the same: a block refused over it would cost a receipt and a turn.
func TestAskFrontLongWhy(t *testing.T) {
	a := newLineAsks(t)
	if got := a.ask(`{"type":"ask","front":"cost","question":"退不退？","options":["退"],"why":"` + strings.Repeat("长", askWhyRunes+50) + `"}`); got != "" {
		t.Fatalf("receipt = %s, want the question asked", got)
	}
	cards := a.open("cost")
	if len(cards) != 1 || utf8.RuneCountInString(cards[0].Why) != askWhyRunes || !strings.HasSuffix(cards[0].Why, "长…") {
		t.Errorf("cards = %+v, want one whose reason is cut to %d runes", cards, askWhyRunes)
	}
}

// sessions puts keys on line id.
func (a *lineAsks) sessions(id string, keys ...string) {
	a.t.Helper()
	if _, err := a.fronts.Apply(front.Update{ID: id, Sessions: keys}); err != nil {
		a.t.Fatal(err)
	}
}

// closed is the question card id as the inbox keeps it, which must be
// closed unanswered for why, and cleared (Quiet): the user spoke or ended
// the line themselves, so "要你处理" has no expired card to show for it,
// while the item — what the line's conversation shows — keeps the question
// and why it closed.
func (a *lineAsks) closed(id, why string) {
	a.t.Helper()
	it, _ := a.inbox.Item(id)
	if it.State != notify.StateClosed || it.ClosedWhy != why || it.Decision.Answer != "" || it.Title == "" {
		a.t.Errorf("the question = %+v, want closed unanswered: %s", it, why)
	}
	if !it.Quiet {
		a.t.Errorf("the question closed for %q is still one to show as expired", why)
	}
}

// What the user says to a line instead of picking an answer is their word
// on it: the question card stands over the line's input box, and the
// session has what they typed. The card expires once that session's turn
// ends, so the line no longer says it waits on them, and an answer picked
// meanwhile is not sent: the Planner would have the matter done over.
// Another session's turn, and a message from before the question, leave it.
func TestAskFrontExpiresOnceTheUserSpoke(t *testing.T) {
	a := newLineAsks(t)
	a.sessions("cost", dashKey)
	a.sessions("trip", otherKey)
	// When the user last typed into which session.
	typed := map[string]time.Time{dashKey: a.now.Add(-time.Minute)}
	a.r.cfg.UserTyped = func(key string, since time.Time) bool { return typed[key].After(since) }
	a.ask(costAsk)
	a.ask(tripAsk)
	cost, trip := a.open("cost")[0], a.open("trip")[0]

	// A turn that the user's message did not start, and another line's.
	a.now = a.now.Add(time.Minute)
	a.r.Result(dashKey, "后台任务跑完了。")
	typed[otherKey] = a.now
	a.now = a.now.Add(time.Minute)
	if len(a.open("cost")) != 1 {
		t.Fatalf("the question closed with no word from the user: %+v", a.inbox.Sourced(front.AskSource("cost")))
	}
	// The user typed into the other line's session and picks before its
	// turn ended: expired, and nothing goes to the Planner.
	if err := a.inbox.Decide(trip.ID, "不改"); !errors.Is(err, notify.ErrExpired) {
		t.Errorf("an answer after the user's own message = %v, want expired", err)
	}
	a.closed(trip.ID, expiredLineSaid)
	// The turn their message started ends: the line's question with it.
	typed[dashKey] = a.now
	a.now = a.now.Add(time.Minute)
	a.r.Result(dashKey, "好，退两台，留一台。")
	a.closed(cost.ID, expiredLineSaid)
	if len(a.g.told) != 0 {
		t.Errorf("told = %q, want nothing sent as an answer", a.g.told)
	}
	// The same day the Planner is told what came of it.
	if got := a.ask(costAsk2); !strings.Contains(got, "今天这件事已经问过用户") || !strings.Contains(got, "没等到回答就过期了："+expiredLineSaid) {
		t.Errorf("receipt = %q", got)
	}
}

// A question naming a line and one of its sessions closes one way once the
// user spoke in that session: cleared, whether their picking an answer
// found it or the sweep at the turn's end did.
func TestAskFrontAndTaskClosesOneWay(t *testing.T) {
	const both = `{"type":"ask","front":"cost","task":"` + dashKey + `","question":"退不退？","options":["退掉","先不动"]}`
	for _, by := range []string{"an answer picked", "the turn's end"} {
		t.Run(by, func(t *testing.T) {
			a := newLineAsks(t)
			a.sessions("cost", dashKey)
			typed := map[string]time.Time{}
			a.r.cfg.UserTyped = func(key string, since time.Time) bool { return typed[key].After(since) }
			a.r.cfg.Relay = func(key, text string) error { t.Errorf("relayed %q to %s", text, key); return nil }
			if got := a.ask(both); got != "" {
				t.Fatalf("receipt = %s, want the question asked", got)
			}
			card := a.open("cost")[0]
			a.now = a.now.Add(time.Minute)
			typed[dashKey] = a.now
			a.now = a.now.Add(time.Minute)
			if by == "an answer picked" {
				if err := a.inbox.Decide(card.ID, "退掉"); !errors.Is(err, notify.ErrExpired) {
					t.Fatalf("an answer after the user's own message = %v, want expired", err)
				}
			} else {
				a.r.Result(dashKey, "好，退两台。")
			}
			a.closed(card.ID, expiredLineSaid)
		})
	}
}

// Words the user said to the line that no session of it took went to the
// Planner with the line named (the ledger's word, LineSaid): the same.
func TestAskFrontExpiresOnWordsHanded(t *testing.T) {
	a := newLineAsks(t)
	a.ask(costAsk)
	a.ask(tripAsk)
	cost := a.open("cost")[0]
	a.r.LineSaid("cost")
	a.closed(cost.ID, expiredLineSaid)
	if len(a.open("trip")) != 1 {
		t.Errorf("another line's question closed with it")
	}
	var none *Runner
	none.LineSaid("cost")
	none.LineOver("cost")
}

// A line that is over has nothing left to decide: its question closes when
// the ledger says the line ended, at the start for one that ended while
// naozhi was down, and at the latest when the user picks an answer, which
// is then not sent.
func TestAskFrontExpiresWithTheLine(t *testing.T) {
	end := func(a *lineAsks, id string) {
		t.Helper()
		if _, err := a.fronts.Apply(front.Update{ID: id, Close: true}); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("the ledger's word", func(t *testing.T) {
		a := newLineAsks(t)
		a.ask(costAsk)
		a.ask(tripAsk)
		card := a.open("cost")[0]
		end(a, "cost")
		a.r.LineOver("cost")
		a.closed(card.ID, expiredLineOver)
		if len(a.open("trip")) != 1 {
			t.Errorf("another line's question closed with it")
		}
	})
	t.Run("at the start", func(t *testing.T) {
		a := newLineAsks(t)
		a.ask(costAsk)
		a.ask(tripAsk)
		card := a.open("cost")[0]
		end(a, "cost")
		a.r.expireAsks("")
		a.closed(card.ID, expiredLineOver)
		if len(a.open("trip")) != 1 {
			t.Errorf("another line's question closed with it")
		}
	})
	t.Run("an answer after", func(t *testing.T) {
		a := newLineAsks(t)
		a.ask(costAsk)
		card := a.open("cost")[0]
		end(a, "cost")
		if err := a.inbox.Decide(card.ID, "退掉"); !errors.Is(err, notify.ErrExpired) {
			t.Errorf("an answer about a line that is over = %v, want expired", err)
		}
		a.closed(card.ID, expiredLineOver)
		if len(a.g.told) != 0 {
			t.Errorf("told = %q, want nothing sent", a.g.told)
		}
	})
}

// What the user settles in the conversation with the Planner (its front
// block closing an item of the line in a turn they started) is no longer
// theirs to pick on a card: the line's question expires. The Planner
// closing an item in a turn of its own leaves it open.
func TestAskFrontExpiresOnItemSettledByUser(t *testing.T) {
	a := newLineAsks(t)
	a.sessions("cost", "task:ab12")
	var ids []string
	for _, it := range []front.Item{{Text: "多出的 3 台实例退不退", Front: "cost", From: front.FromReport}, {Text: "预留实例续不续", Source: "task:ab12", From: front.FromReport}} {
		it, _, err := a.fronts.AddItem(it)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, it.ID)
	}
	a.ask(costAsk)
	a.ask(tripAsk)
	card := a.open("cost")[0]
	a.r.Handle(block(`{"type":"front","done":["` + ids[0] + `"]}`))
	if len(a.open("cost")) != 1 {
		t.Fatalf("the Planner's own close of an item closed the question: %+v", a.inbox.Sourced(front.AskSource("cost")))
	}
	// The item of a session of the line, filed under no line by name.
	a.r.handle(reply{key: frontKey, words: []Words{{Text: "预留的不续了"}}, text: block(`{"type":"front","done":["` + ids[1] + `"]}`)})
	a.closed(card.ID, expiredLineSaid)
	if len(a.open("trip")) != 1 {
		t.Errorf("another line's question closed with it")
	}
}

// A question of an earlier day that the user is answering right now is not
// replaced under them: the new one is not asked, and the receipt says so.
func TestAskFrontKeepsTheOneBeingAnswered(t *testing.T) {
	a := newLineAsks(t)
	a.ask(tripAsk)
	old := a.open("trip")[0]
	entered, release := make(chan struct{}), make(chan struct{})
	a.inbox.HandleDecisions(HandlerAsk, func(notify.Item, notify.Action) error {
		close(entered)
		<-release
		return nil
	})
	done := make(chan error)
	go func() { done <- a.inbox.Decide(old.ID, "不改") }()
	<-entered
	a.now = a.now.Add(24 * time.Hour)
	got := a.ask(`{"type":"ask","front":"trip","question":"酒店订哪家？","options":["会场旁边","市中心"]}`)
	if !strings.Contains(got, "这件事上一次的提问（「周三的航班改不改签？」）用户正在回答，这个提问没有发出") {
		t.Errorf("receipt = %q", got)
	}
	if cards := a.open("trip"); len(cards) != 1 || cards[0].ID != old.ID {
		t.Errorf("open questions = %+v, want the one being answered alone", cards)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if it, _ := a.inbox.Item(old.ID); it.Decision.Answer != "不改" {
		t.Errorf("the answer under way = %+v, want it applied", it)
	}
}

// A line's question may also name the session whose answer it is (a watch
// turn's): the card is the line's — its source, so one a day — and the
// session's too: it holds the session from being put away, and the answer
// goes straight there in the relay envelope, the Planner told it did.
func TestAskFrontWithTask(t *testing.T) {
	a := newLineAsks(t)
	var relayed []string
	a.r.cfg.Relay = func(key, text string) error { relayed = append(relayed, key+" "+text); return nil }
	a.ask(`{"type":"ask","front":"cost","task":"` + dashKey + `","question":"迁移脚本现在跑吗？","options":["跑","等周末"],"why":"脚本已备好"}`)
	cards := a.open("cost")
	if len(cards) != 1 || cards[0].Task != dashKey || cards[0].Source != front.AskSource("cost") {
		t.Fatalf("cards = %+v, want the line's question naming the session", cards)
	}
	if !AskOpen(a.inbox, dashKey) {
		t.Error("the session is not held by the question about it")
	}
	if got := a.ask(`{"type":"ask","front":"cost","task":"` + dashKey + `","question":"再问一遍？","options":["是"]}`); !strings.Contains(got, "今天这件事已经问过用户") {
		t.Errorf("a second question the same day: receipt %q", got)
	}
	if err := a.inbox.Decide(cards[0].ID, "跑"); err != nil {
		t.Fatal(err)
	}
	if len(relayed) != 1 || !strings.HasPrefix(relayed[0], dashKey+" ") || !strings.Contains(relayed[0], "跑") {
		t.Errorf("relayed = %q, want the answer sent to the session", relayed)
	}
	if len(a.g.told) != 1 || !strings.Contains(a.g.told[0], "问的是工作线「费用跟踪」（id cost）上的事") || !strings.Contains(a.g.told[0], "网关已把这个回答原样送到 "+dashKey) {
		t.Errorf("told = %q", a.g.told)
	}
}

// funcClock is a notify.Clock read off a rig's clock function.
type funcClock func() time.Time

func (c funcClock) Now() time.Time    { return c() }
func (funcClock) Mono() time.Duration { return 0 }

// The Planner's conversation starts over now and then, and a question it
// does not remember asking would be refused, a receipt and a turn spent on
// nothing: what wakes it about a line says the line was asked about today,
// and what came of it. A watch line names the line in progress its session
// is one of and that line's question of today; the next day it says none.
func TestWatchLineSaysLineAsked(t *testing.T) {
	w := newWatchRig(t)
	w.r.cfg.Inbox = notify.New(notify.Config{Clock: funcClock(w.clock), System: func(string, string) error { return nil }})
	s := ledger(t, w.r)
	for _, u := range []front.Update{{ID: "gateway-refactor", Sessions: []string{dashKey}}, {ID: "old", Name: "旧事", Sessions: []string{otherKey}}, {ID: "old", Close: true}} {
		if _, err := s.Apply(u); err != nil {
			t.Fatal(err)
		}
	}
	w.end(0, dashKey, "迁完了，脚本现在跑还是等周末？")
	// A session of a line that is over, which may not be asked about.
	w.end(0, otherKey, "收尾了。")
	if len(w.sent) != 2 || w.sent[0].line.Front != "gateway-refactor" || w.sent[0].line.Asked != "" || w.sent[1].line.Front != "" {
		t.Fatalf("sent = %+v, want the first on its line, not asked about, the second on none", w.sent)
	}
	w.r.Handle(block(`{"type":"ask","front":"gateway-refactor","question":"迁移脚本现在跑吗？","options":["跑","等周末"]}`))
	w.end(time.Minute, dashKey, "还在等你定。")
	if got := w.sent[2].line; got.Front != "gateway-refactor" || got.Asked != "「迁移脚本现在跑吗？」，还没回答" {
		t.Errorf("line after the question = %+v", got)
	}
	// A line held meanwhile goes out as the line stands then.
	held, _ := json.Marshal(w.sent[0].line)
	if line, ok := w.r.WatchNow(dashKey, string(held)); !ok || !strings.Contains(line, `"asked":"「迁移脚本现在跑吗？」，还没回答"`) {
		t.Errorf("held line now = %s (%v)", line, ok)
	}
	w.end(24*time.Hour, dashKey, "还在等。")
	if got := w.sent[3].line; got.Front != "gateway-refactor" || got.Asked != "" {
		t.Errorf("line the next day = %+v, want the line, not asked about today", got)
	}
}

// So does the line of a dispatched session's report, when the line it was
// dispatched under was asked about today.
func TestReportLineSaysLineAsked(t *testing.T) {
	r, g, _, side, dir := newRunner(t)
	e := &endRig{t: t, r: r, g: g, side: side, now: time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local)}
	r.grace, r.reportGrace = 0, 0
	r.after = func(d time.Duration, f func()) {
		if d <= 0 {
			f()
		}
	}
	r.cfg.Now = func() time.Time { return e.now }
	r.cfg.Inbox = notify.New(notify.Config{Clock: funcClock(r.cfg.Now), System: func(string, string) error { return nil }})
	r.cfg.Inbox.HandleDecisions(HandlerAsk, r.decideAsk)
	r.cfg.Tasks = task.New(task.Config{Sessions: side, OnState: r.TaskState, Now: r.cfg.Now})
	ledger(t, r)
	r.Handle(dispatchBlock(filepath.Base(dir), "迁移调用点", `,"front":"gateway-refactor"`))
	e.key = g.spawned[0]

	e.wait(time.Minute)
	g.told = nil
	e.end(leftReply("progress", "迁移脚本现在跑还是等周末，等用户定"))
	if len(g.told) != 1 || strings.Contains(g.told[0], "今天已经问过用户") {
		t.Fatalf("told = %q, want nothing said of a line not asked about", g.told)
	}
	r.Handle(block(`{"type":"ask","front":"gateway-refactor","question":"迁移脚本现在跑吗？","options":["跑","等周末"]}`))
	open, _ := r.cfg.Inbox.List(0)
	if len(open) != 1 {
		t.Fatalf("inbox = %+v, want the line's question", open)
	}
	if err := r.cfg.Inbox.Decide(open[0].ID, "等周末"); err != nil {
		t.Fatal(err)
	}
	e.wait(time.Hour)
	g.told = nil
	e.end(leftReply("progress", "迁移脚本现在跑还是等周末，等用户定"))
	if len(g.told) != 1 || !strings.Contains(g.told[0], "它所在的工作线今天已经问过用户（「迁移脚本现在跑吗？」，他选了「等周末」），今天不要再就这条线提问") {
		t.Errorf("told = %q, want the line said to have been asked about today", g.told)
	}
	e.wait(24 * time.Hour)
	g.told = nil
	e.end(leftReply("progress", "迁移脚本现在跑还是等周末，等用户定"))
	if len(g.told) != 1 || strings.Contains(g.told[0], "今天已经问过用户") {
		t.Errorf("told the next day = %q", g.told)
	}
}
