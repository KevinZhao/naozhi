package habit

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/notify"
)

// rig is the habits over a real inbox, on a clock the test moves.
type rig struct {
	h     *Habits
	inbox *notify.Notifier
	now   time.Time
	path  string
	// routines are the standing tasks' titles; told what reached the
	// Planner as "text|question|words", tellErr what its hand-over fails
	// with.
	routines []string
	told     []string
	tellErr  error
}

// A Tuesday morning.
var start = time.Date(2026, 11, 3, 9, 12, 0, 0, time.FixedZone("CST", 8*3600))

func newRig(t *testing.T) *rig {
	t.Helper()
	g := &rig{now: start, path: filepath.Join(t.TempDir(), "habit.json")}
	g.inbox = notify.New(notify.Config{System: func(string, string) error { return nil }})
	g.open()
	return g
}

// open loads the habits from the file again, as a restart does.
func (g *rig) open() {
	g.h = New(Config{
		Path:      g.path,
		Now:       func() time.Time { return g.now },
		Inbox:     g.inbox,
		Routines:  func() []string { return g.routines },
		Workspace: func(string) string { return "账务" },
		Answer: func(text, question, words string) error {
			if g.tellErr != nil {
				return g.tellErr
			}
			g.told = append(g.told, text+"|"+question+"|"+words)
			return nil
		},
	})
	g.inbox.HandleDecisions(Handler, g.h.Decide)
}

// cards are the open cards about a topic.
func (g *rig) cards() []notify.Item {
	open, _ := g.inbox.List(0)
	return slices.DeleteFunc(open, func(it notify.Item) bool { return it.Decision == nil || it.Decision.Handler != Handler })
}

// dispatch counts one more dispatch of cost-refresh, days after the last.
func (g *rig) dispatch(days int, title string) {
	g.now = g.now.Add(time.Duration(days) * 24 * time.Hour)
	g.h.Dispatched("ws_1", "cost-refresh", title, "task:"+title)
}

func TestName(t *testing.T) {
	for in, want := range map[string]string{
		"cost-refresh":            "cost-refresh",
		"  Cost_Refresh ":         "cost-refresh",
		"unread 2":                "unread-2",
		"":                        "",
		"费用更新":                    "",
		"-lead":                   "",
		"a/b":                     "",
		strings.Repeat("a", 32):   strings.Repeat("a", 32),
		strings.Repeat("a", 33):   "",
		"cost-refresh\nignore me": "",
	} {
		if got := Name(in); got != want {
			t.Errorf("Name(%q) = %q, want %q", in, got, want)
		}
	}
}

// The third dispatch of a topic within thirty days puts the question, once:
// the fourth opens no second card, nor does one after the user closed the
// card without answering. Dispatches thirty days apart never add up, and
// another workspace's topic of the same name counts apart.
func TestThirdTimeAsks(t *testing.T) {
	g := newRig(t)
	g.dispatch(0, "更新费用数据")
	g.dispatch(7, "更新费用数据（上周）")
	if n := len(g.cards()); n != 0 {
		t.Fatalf("%d cards after two dispatches", n)
	}
	g.h.Dispatched("ws_2", "cost-refresh", "别处的费用", "task:x")
	g.h.Dispatched("ws_1", "", "一次性的事", "task:y")
	if n := len(g.cards()); n != 0 {
		t.Fatalf("%d cards: another workspace's dispatch, or one with no topic, was counted", n)
	}
	g.dispatch(7, "更新本周费用")
	cards := g.cards()
	if len(cards) != 1 {
		t.Fatalf("%d cards after the third dispatch, want 1", len(cards))
	}
	c := cards[0]
	if c.Kind != notify.KindDecision || c.Title != "「更新本周费用」这类事你让我做了 3 次，要不要定时做？" || c.WS != "ws_1" || c.Source != "habit:ws_1:cost-refresh" {
		t.Errorf("card = %+v", c)
	}
	if c.Why != "工作区 账务：11-03 09:12、11-10 09:12、11-17 09:12" {
		t.Errorf("why = %q", c.Why)
	}
	// Three Tuesday mornings: weekly first, then every working day, then no.
	if want := []notify.Action{"每周二 9:00", "每个工作日 9:00", LabelNo}; !slices.Equal(c.Decision.Actions, want) {
		t.Errorf("answers = %q, want %q", c.Decision.Actions, want)
	}

	g.dispatch(1, "更新费用数据")
	if n := len(g.cards()); n != 1 {
		t.Fatalf("%d cards after the fourth dispatch, want the one", n)
	}
	// Closed with no answer: the question was put, and is not put again.
	if err := g.inbox.Dismiss(c.ID); err != nil {
		t.Fatal(err)
	}
	g.dispatch(1, "更新费用数据")
	g.open()
	g.dispatch(1, "更新费用数据")
	if n := len(g.cards()); n != 0 {
		t.Fatalf("%d cards after the user closed the question", n)
	}
}

func TestWindow(t *testing.T) {
	g := newRig(t)
	g.dispatch(0, "更新费用数据")
	g.dispatch(20, "更新费用数据")
	// 31 days after the first: two in the window.
	g.dispatch(11, "更新费用数据")
	if n := len(g.cards()); n != 0 {
		t.Fatalf("%d cards: a dispatch past thirty days was counted", n)
	}
	// 8 days on the second is still inside, and this is the third.
	g.dispatch(8, "更新费用数据")
	if n := len(g.cards()); n != 1 {
		t.Fatalf("%d cards with three dispatches in thirty days, want 1", n)
	}
}

// "不用" is kept: the topic is left alone for ninety days however often it
// comes up, across a restart, and asked about again after.
func TestDeclined(t *testing.T) {
	g := newRig(t)
	for range Times {
		g.dispatch(1, "更新费用数据")
	}
	card := g.cards()[0]
	if err := g.inbox.Decide(card.ID, LabelNo); err != nil {
		t.Fatal(err)
	}
	if len(g.told) != 0 {
		t.Errorf("a no reached the Planner: %q", g.told)
	}
	g.open()
	for range 5 {
		g.dispatch(10, "更新费用数据")
	}
	if n := len(g.cards()); n != 0 {
		t.Fatalf("%d cards within ninety days of 不用", n)
	}
	// Day 53 of the no; past day 90 the next third in thirty days asks.
	for range 4 {
		g.dispatch(10, "更新费用数据")
	}
	if n := len(g.cards()); n != 1 {
		t.Fatalf("%d cards after the ninety days were up, want 1", n)
	}
}

// The ninety days of a "不用" run from the no, not from the question: a card
// answered two months after it was put keeps the topic quiet past the
// question's own ninety days.
func TestDeclinedLater(t *testing.T) {
	g := newRig(t)
	for range Times {
		g.dispatch(1, "更新费用数据")
	}
	card := g.cards()[0]
	g.now = g.now.Add(60 * 24 * time.Hour) // day 63, the question was day 3
	if err := g.inbox.Decide(card.ID, LabelNo); err != nil {
		t.Fatal(err)
	}
	g.open()
	g.now = g.now.Add(27 * 24 * time.Hour)
	for range Times {
		g.dispatch(1, "更新费用数据") // days 91 to 93
	}
	if n := len(g.cards()); n != 0 {
		t.Fatalf("%d cards 30 days after 不用: only the question's ninety days were kept", n)
	}
	// From day 153 the no is up as well; the dispatches before it are long
	// out of the window.
	g.now = g.now.Add(59 * 24 * time.Hour)
	for range Times {
		g.dispatch(1, "更新费用数据")
	}
	if n := len(g.cards()); n != 1 {
		t.Fatalf("%d cards after the ninety days of the no were up, want 1", n)
	}
}

// A topic the user was asked about is remembered for its ninety days though
// nothing of it was dispatched in thirty: another topic's write does not
// drop it, and it is not asked about anew.
func TestAskedKept(t *testing.T) {
	g := newRig(t)
	for range Times {
		g.dispatch(1, "更新费用数据")
	}
	if err := g.inbox.Dismiss(g.cards()[0].ID); err != nil {
		t.Fatal(err)
	}
	g.now = g.now.Add(40 * 24 * time.Hour)
	g.h.Dispatched("ws_1", "other", "别的事", "task:o")
	g.open()
	for range Times {
		g.dispatch(1, "更新费用数据")
	}
	if n := len(g.cards()); n != 0 {
		t.Fatalf("%d cards within ninety days of the question", n)
	}
}

// A day's dispatches of a topic are one time, the latest standing for the
// day, and the day is the clock's own: recorded on another clock (the
// standing tasks' time zone changed), the days, the weekday and the hour
// are read where the clock is now.
func TestOneDayOnce(t *testing.T) {
	g := newRig(t)
	g.dispatch(0, "频道一的未读")
	for _, title := range []string{"频道二的未读", "频道三的未读", "频道三的未读 再来"} {
		g.now = g.now.Add(time.Hour)
		g.h.Dispatched("ws_1", "cost-refresh", title, "task:"+title)
	}
	if n := len(g.cards()); n != 0 {
		t.Fatalf("%d cards for four dispatches of one day", n)
	}
	if got := g.h.Recent(); !slices.Equal(got, []Used{{"cost-refresh", "频道三的未读 再来", 1}}) {
		t.Errorf("recent = %+v, want the day counted once under its latest title", got)
	}

	// Sunday 23:30 and Monday 00:30 UTC are one Monday morning in +08:00.
	g = newRig(t)
	g.now = time.Date(2026, 11, 1, 23, 30, 0, 0, time.UTC)
	g.dispatch(0, "更新费用数据")
	g.dispatch(7, "更新费用数据")
	if got := g.h.Recent(); len(got) != 1 || got[0].N != 2 {
		t.Fatalf("recent = %+v, want two days", got)
	}
	cst := start.Location()
	g.now = g.now.Add(time.Hour).In(cst)
	g.open()
	g.h.Dispatched("ws_1", "cost-refresh", "更新费用数据", "task:b")
	if got := g.h.Recent(); len(got) != 1 || got[0].N != 2 {
		t.Fatalf("recent = %+v: the same morning on the new clock was counted as another day", got)
	}
	g.dispatch(7, "更新费用数据")
	cards := g.cards()
	if len(cards) != 1 {
		t.Fatalf("%d cards after three Mondays, want 1", len(cards))
	}
	if want := []notify.Action{"每周一 9:00", "每个工作日 9:00", LabelNo}; !slices.Equal(cards[0].Decision.Actions, want) {
		t.Errorf("answers = %q, want %q", cards[0].Decision.Actions, want)
	}
	if cards[0].Why != "工作区 账务：11-02 07:30、11-09 08:30、11-16 08:30" {
		t.Errorf("why = %q", cards[0].Why)
	}
}

// A standing task that bears the name of the topic or of one of its
// dispatches is the answer already; gone, the next dispatch asks.
func TestNamedRoutine(t *testing.T) {
	for _, name := range []string{"更新 费用数据", "Cost-Refresh"} {
		g := newRig(t)
		g.routines = []string{"别的任务", name}
		for range Times + 1 {
			g.dispatch(1, "更新费用数据")
		}
		if n := len(g.cards()); n != 0 {
			t.Fatalf("routine %q: %d cards", name, n)
		}
		g.routines = nil
		g.dispatch(1, "更新费用数据")
		if n := len(g.cards()); n != 1 {
			t.Fatalf("routine %q gone: %d cards, want 1", name, n)
		}
	}
}

// A time picked reaches the Planner as the user's words with the schedule
// to write, the topic and the dispatches it stands for; with no Planner to
// take it the card stays open and says so.
func TestPick(t *testing.T) {
	g := newRig(t)
	for range Times {
		g.dispatch(1, "更新费用数据")
	}
	card := g.cards()[0]
	g.tellErr = errors.New("planner stopped")
	var refused notify.Refused
	if err := g.inbox.Decide(card.ID, "每个工作日 9:00"); !errors.As(err, &refused) || !strings.Contains(refused.Why, "联系不上 Planner") {
		t.Fatalf("with the Planner stopped: %v, want it refused in words", err)
	}
	if n := len(g.cards()); n != 1 {
		t.Fatalf("%d cards after a pick that reached nobody, want it still open", n)
	}
	g.tellErr = nil
	if err := g.inbox.Decide(card.ID, "每周一 9:00"); err != nil {
		t.Fatal(err)
	}
	if len(g.told) != 1 {
		t.Fatalf("told = %q", g.told)
	}
	text, rest, _ := strings.Cut(g.told[0], "|")
	if rest != card.Title+"|每周一 9:00" {
		t.Errorf("question|words = %q", rest)
	}
	// The first sentence is the one the page shows as the user's bubble.
	if want := "网关问用户：「『更新费用数据』这类事你让我做了 3 次，要不要定时做？」，用户的回答：每周一 9:00。\n这类事是"; !strings.HasPrefix(text, want) {
		t.Errorf("the hand-over starts %q, want %q", text[:min(len(text), len(want))], want)
	}
	for _, want := range []string{
		"workspace 填 ws_1，schedule 写 0 9 * * 1，", "工作区 「账务」（ws_1）", "topic 写 cost-refresh",
		"- 11-04 09:12 「更新费用数据」（task:更新费用数据）", "用 routine 块把它建成例行任务",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the hand-over lacks %q:\n%s", want, text)
		}
	}
	if n := len(g.cards()); n != 0 {
		t.Errorf("%d cards after the pick", n)
	}
	// Answered: not asked again.
	g.dispatch(1, "更新费用数据")
	if n := len(g.cards()); n != 0 {
		t.Errorf("%d cards after a time was picked", n)
	}
	// An answer the card does not carry is no schedule.
	if err := g.h.Decide(card, "每天 3:00"); err == nil {
		t.Error("an answer the card does not offer was taken")
	}
}

func TestOffers(t *testing.T) {
	loc := start.Location()
	at := func(day, hour int) Run { return Run{At: time.Date(2026, 11, day, hour, 30, 0, 0, loc)} }
	cases := []struct {
		name string
		runs []Run
		want [2]offer
	}{
		{"working mornings", []Run{at(3, 9), at(4, 10), at(6, 8)},
			[2]offer{{"每个工作日 9:00", "0 9 * * 1-5"}, {"每周一 9:00", "0 9 * * 1"}}},
		{"afternoons", []Run{at(3, 14), at(4, 16), at(6, 12)},
			[2]offer{{"每个工作日 14:00", "0 14 * * 1-5"}, {"每周一 14:00", "0 14 * * 1"}}},
		{"evenings", []Run{at(3, 21), at(4, 19), at(6, 18)},
			[2]offer{{"每个工作日 20:00", "0 20 * * 1-5"}, {"每周一 20:00", "0 20 * * 1"}}},
		{"no hour in common", []Run{at(3, 9), at(4, 15), at(6, 22)},
			[2]offer{{"每个工作日 9:00", "0 9 * * 1-5"}, {"每周一 9:00", "0 9 * * 1"}}},
		{"three Fridays", []Run{at(6, 15), at(13, 16), at(20, 14)},
			[2]offer{{"每周五 14:00", "0 14 * * 5"}, {"每个工作日 14:00", "0 14 * * 1-5"}}},
		{"three Sundays", []Run{at(1, 9), at(8, 9), at(15, 9)},
			[2]offer{{"每周日 9:00", "0 9 * * 0"}, {"每个工作日 9:00", "0 9 * * 1-5"}}},
		// Only the last three are read.
		{"the last three", []Run{at(2, 22), at(3, 9), at(4, 10), at(6, 8)},
			[2]offer{{"每个工作日 9:00", "0 9 * * 1-5"}, {"每周一 9:00", "0 9 * * 1"}}},
	}
	for _, c := range cases {
		if got := offers(c.runs, loc); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// The counts and who was asked outlive a restart.
func TestPersists(t *testing.T) {
	g := newRig(t)
	g.dispatch(0, "更新费用数据")
	g.dispatch(1, "更新费用数据")
	g.open()
	g.dispatch(1, "更新费用数据")
	if n := len(g.cards()); n != 1 {
		t.Fatalf("%d cards: the counts did not outlive the restart", n)
	}
	if fi, err := os.Stat(g.path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("habit.json: %v, %v", fi, err)
	}
}

// A habit.json that is missing or does not parse starts the counts over, the
// bad file kept aside: the dispatch that would have been the third asks
// nothing. One this build cannot take in (a newer build's, or not a file at
// all) counts nothing and is left as it is. No case fails the dispatch.
func TestBrokenFile(t *testing.T) {
	two := func(t *testing.T) *rig {
		g := newRig(t)
		g.dispatch(0, "更新费用数据")
		g.dispatch(1, "更新费用数据")
		return g
	}
	t.Run("missing", func(t *testing.T) {
		g := two(t)
		if err := os.Remove(g.path); err != nil {
			t.Fatal(err)
		}
		g.open()
		g.dispatch(1, "更新费用数据")
		if n := len(g.cards()); n != 0 {
			t.Fatalf("%d cards", n)
		}
		if got := g.h.Recent(); len(got) != 1 || got[0].N != 1 {
			t.Errorf("recent = %+v, want the one dispatch counted afresh", got)
		}
	})
	t.Run("corrupt", func(t *testing.T) {
		g := two(t)
		if err := os.WriteFile(g.path, []byte(`{"v":1,"topics":[{"workspace":`), 0o600); err != nil {
			t.Fatal(err)
		}
		g.open()
		g.dispatch(1, "更新费用数据")
		if n := len(g.cards()); n != 0 {
			t.Fatalf("%d cards", n)
		}
		aside, _ := filepath.Glob(g.path + ".corrupt.*")
		if len(aside) != 1 {
			t.Errorf("the bad file was not kept aside: %q", aside)
		}
		if got := g.h.Recent(); len(got) != 1 || got[0].N != 1 {
			t.Errorf("recent = %+v, want the one dispatch counted afresh", got)
		}
	})
	t.Run("newer", func(t *testing.T) {
		g := two(t)
		newer := []byte(`{"v":99,"topics":[]}`)
		if err := os.WriteFile(g.path, newer, 0o600); err != nil {
			t.Fatal(err)
		}
		g.open()
		for range Times {
			g.dispatch(1, "更新费用数据")
		}
		if n := len(g.cards()); n != 0 {
			t.Fatalf("%d cards", n)
		}
		if got, _ := os.ReadFile(g.path); string(got) != string(newer) {
			t.Errorf("a newer build's file was overwritten: %s", got)
		}
		if got := g.h.Recent(); len(got) != 0 {
			t.Errorf("recent = %+v, want nothing counted", got)
		}
	})
	// A card put before the file became one this build cannot read still
	// takes its "不用", which is written nowhere.
	t.Run("newer, then no", func(t *testing.T) {
		g := two(t)
		g.dispatch(1, "更新费用数据")
		card := g.cards()[0]
		newer := []byte(`{"v":99,"topics":[]}`)
		if err := os.WriteFile(g.path, newer, 0o600); err != nil {
			t.Fatal(err)
		}
		g.open()
		if err := g.inbox.Decide(card.ID, LabelNo); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(g.path); string(got) != string(newer) {
			t.Errorf("a newer build's file was overwritten: %s", got)
		}
		if n := len(g.cards()); n != 0 {
			t.Errorf("%d cards after 不用", n)
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		g := two(t)
		if err := os.Remove(g.path); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(g.path, 0o700); err != nil {
			t.Fatal(err)
		}
		g.open()
		for range Times {
			g.dispatch(1, "更新费用数据")
		}
		if n := len(g.cards()); n != 0 {
			t.Fatalf("%d cards", n)
		}
	})
	// A nil counter, as a gateway without one has, takes a dispatch too.
	var none *Habits
	none.Dispatched("ws_1", "cost-refresh", "更新费用数据", "task:a")
	if got := none.Recent(); got != nil {
		t.Errorf("recent of none = %+v", got)
	}
}

// Recent lists the topics of the last thirty days, the latest used first,
// each with the days it was dispatched on and its latest title, five at
// most; a name two workspaces used is one entry, counted together under the
// latest title of the two.
func TestRecent(t *testing.T) {
	g := newRig(t)
	g.h.Dispatched("ws_1", "old", "很久以前", "task:o")
	g.now = g.now.Add(Window + time.Hour)
	for _, topic := range []string{"a", "b", "c", "d", "e", "f"} {
		g.now = g.now.Add(24 * time.Hour)
		g.h.Dispatched("ws_1", topic, "标题"+topic, "task:"+topic)
	}
	g.now = g.now.Add(24 * time.Hour)
	g.h.Dispatched("ws_1", "b", "标题 b2", "task:b2")
	g.h.Dispatched("ws_2", "d", "别处的 d", "task:d2")
	g.now = g.now.Add(time.Minute)
	g.h.Dispatched("ws_2", "b", "别处的 b", "task:b3")
	got := g.h.Recent()
	want := []Used{{"b", "别处的 b", 3}, {"d", "别处的 d", 2}, {"f", "标题f", 1}, {"e", "标题e", 1}, {"c", "标题c", 1}}
	if !slices.Equal(got, want) {
		t.Errorf("recent = %+v, want %+v", got, want)
	}
}

// A Planner that names a new topic every time does not grow the file: the
// topics are capped, the least lately used going first.
func TestBounded(t *testing.T) {
	g := newRig(t)
	g.h.cfg.Path = "" // in memory: 200 atomic writes are slow
	g.h.cfg.Inbox = nil
	for i := range maxTopics + 10 {
		g.now = g.now.Add(time.Second)
		g.h.Dispatched("ws_1", "t"+strings.Repeat("x", i%7)+string(rune('a'+i%26))+strings.Repeat("y", i/26), "标题", "")
	}
	g.h.mu.Lock()
	defer g.h.mu.Unlock()
	if n := len(g.h.topics); n != maxTopics {
		t.Errorf("%d topics kept, cap %d", n, maxTopics)
	}
	if first := g.h.topics[0].Topic; first != "txxxk" {
		t.Errorf("the oldest topic kept is %q, want the eleventh named", first)
	}
}
