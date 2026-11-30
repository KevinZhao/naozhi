package action

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/naozhi/naozhi/internal/notify"
	"github.com/naozhi/naozhi/internal/planner/habit"
)

// habitRig is a split Runner whose dispatches the real habits count, over
// the Runner's own inbox. picked is what a time picked on the card handed
// the Planner.
type habitRig struct {
	*split
	h      *habit.Habits
	path   string
	picked []string
}

func newHabitRig(t *testing.T) *habitRig {
	t.Helper()
	g := &habitRig{split: newSplit(t), path: filepath.Join(t.TempDir(), "habit.json")}
	g.open()
	return g
}

// open loads the habits from their file, as a start does.
func (g *habitRig) open() {
	g.h = habit.New(habit.Config{
		Path:  g.path,
		Inbox: g.inbox,
		// What wireup.HabitAnswer and the front session do with it: the
		// pick starts a turn of the front's whose words are the user's.
		Answer: func(text, question, words string) error {
			g.picked = append(g.picked, text)
			g.words[frontKey] = []Words{{Text: words, Question: question}}
			return nil
		},
	})
	g.inbox.HandleDecisions(habit.Handler, g.h.Decide)
	g.r.cfg.Habit = g.h
}

// dispatch runs a dispatch block of the front's in a turn the user started;
// extra are more of its fields (`,"topic":"…"`).
func (g *habitRig) dispatch(title, extra string) {
	g.r.handle(reply{key: frontKey, words: []Words{{Text: "做吧"}}, text: block(
		`{"type":"dispatch","workspace":"` + filepath.Base(g.dir) + `","title":"` + title + `","message":"去做"` + extra + `}`)})
}

func (g *habitRig) cards() []notify.Item {
	open, _ := g.inbox.List(0)
	return slices.DeleteFunc(open, func(it notify.Item) bool { return it.Decision == nil || it.Decision.Handler != habit.Handler })
}

// The topic a dispatch names is read as the gateway counts it; one that is
// no short name is none, and the block still runs.
func TestDispatchTopicParse(t *testing.T) {
	for in, want := range map[string]string{`,"topic":"cost-refresh"`: "cost-refresh", `,"topic":" Cost_Refresh "`: "cost-refresh", `,"topic":"费用"`: "", `,"topic":""`: "", ``: ""} {
		b := Parse(block(`{"type":"dispatch","workspace":"naozhi","title":"更新费用数据","message":"去做"` + in + `}`))
		if len(b) != 1 || b[0].Err != nil || b[0].Dispatch == nil || b[0].Dispatch.Topic != want {
			t.Errorf("topic %s: %+v, want %q", in, b, want)
		}
	}
}

// The gateway counts the dispatches that name a topic, by workspace and
// topic: the third puts the question to the user and the fourth does not put
// it again. A dispatch with no topic, one whose topic is no short name, one
// that did not start and the patrol's own are not counted, and all but the
// one that did not start are dispatched as ever.
func TestDispatchTopicCounted(t *testing.T) {
	g := newHabitRig(t)
	topic := `,"topic":"cost-refresh"`
	g.dispatch("更新费用数据", topic)
	g.dispatch("更新费用数据 二", topic)
	g.dispatch("一次性的事", ``)
	g.dispatch("写错短名的事", `,"topic":"费用"`)
	g.spawnErr = errString("max_procs full")
	g.dispatch("没拉起来的事", topic)
	g.spawnErr = nil
	p := &fakePatrol{known: map[string]bool{refA: true}}
	w, _, _ := g.r.cfg.Workspaces.Find(filepath.Base(g.dir))
	p.ws = w.ID
	g.r.cfg.Patrol = p
	g.dispatch("修重连", topic+`,"finding":"`+refA+`"`)
	if len(g.spawned) != 5 {
		t.Fatalf("spawned %d sessions, want 5: %q", len(g.spawned), g.notes)
	}
	if n := len(g.cards()); n != 0 {
		t.Fatalf("%d cards with two dispatches of the topic counted", n)
	}

	g.dispatch("更新费用数据 三", topic)
	cards := g.cards()
	if len(cards) != 1 || cards[0].Title != "「更新费用数据 三」这类事你让我做了 3 次，要不要定时做？" || cards[0].WS != w.ID {
		t.Fatalf("cards after the third = %+v", cards)
	}
	if acts := cards[0].Decision.Actions; len(acts) != 3 || acts[2] != habit.LabelNo {
		t.Errorf("answers = %q, want two times and %s", acts, habit.LabelNo)
	}
	// The dispatches are the front's as ever: no receipt but the failed
	// start's, each session for its next snapshot.
	if len(g.told[frontKey]) != 1 || len(g.told[backKey]) != 0 || len(g.dispatched) != 6 {
		t.Errorf("told %v, dispatched %d", g.told, len(g.dispatched))
	}

	g.dispatch("更新费用数据 四", topic)
	if n := len(g.cards()); n != 1 {
		t.Fatalf("%d cards after the fourth, want the one", n)
	}
	if len(g.spawned) != 7 {
		t.Errorf("spawned %d sessions, want 7", len(g.spawned))
	}
}

// A time picked on the card reaches the front as a turn the user started,
// their pick its words: the routine block that turn writes is run, which no
// turn of the gateway's own may do.
func TestHabitPickReachesFront(t *testing.T) {
	g := newHabitRig(t)
	rt := &fakeRoutines{}
	g.r.cfg.Routines = rt
	for _, title := range []string{"更新费用数据", "更新费用数据 二", "更新费用数据 三"} {
		g.dispatch(title, `,"topic":"cost-refresh"`)
	}
	card := g.cards()[0]
	pick := card.Decision.Actions[0]
	routine := block(`{"type":"routine","title":"更新费用数据","workspace":"` + filepath.Base(g.dir) + `","schedule":"0 9 * * 1-5","prompt":"更新费用数据，回复第一行写结论"}`)

	// Before the pick the front's turn is nobody's: the block is refused.
	g.r.Result(frontKey, routine)
	g.r.handle(<-g.r.ch)
	if len(rt.added) != 0 || len(g.unrun[frontKey]) != 1 {
		t.Fatalf("a routine block in a turn the user did not start: added %q, receipts %q", rt.added, g.unrun[frontKey])
	}

	if err := g.inbox.Decide(card.ID, pick); err != nil {
		t.Fatal(err)
	}
	if len(g.picked) != 1 {
		t.Fatalf("picked = %q", g.picked)
	}
	for _, want := range []string{"用户的回答：" + string(pick), "topic 写 cost-refresh", "「更新费用数据 三」（" + g.spawned[2] + "）", "用 routine 块"} {
		if !strings.Contains(g.picked[0], want) {
			t.Errorf("the hand-over lacks %q:\n%s", want, g.picked[0])
		}
	}
	if w := g.words[frontKey]; len(w) != 1 || w[0].Text != string(pick) || w[0].Question != card.Title {
		t.Fatalf("the turn's words = %+v, want the pick in answer to the card", w)
	}
	// The front's reply to that turn.
	g.r.Result(frontKey, "好，定在每个工作日早上。\n"+routine)
	g.r.handle(<-g.r.ch)
	if len(rt.added) != 1 || rt.added[0] != [4]string{"更新费用数据", g.dir, "0 9 * * 1-5", "更新费用数据，回复第一行写结论"} {
		t.Fatalf("added = %q", rt.added)
	}
	if n := len(g.cards()); n != 0 {
		t.Errorf("%d cards after the pick", n)
	}
}

// "不用" reaches no session and is kept across a restart: the topic's next
// dispatches ask nothing.
func TestHabitDeclined(t *testing.T) {
	g := newHabitRig(t)
	topic := `,"topic":"cost-refresh"`
	for range habit.Times {
		g.dispatch("更新费用数据", topic)
	}
	if err := g.inbox.Decide(g.cards()[0].ID, habit.LabelNo); err != nil {
		t.Fatal(err)
	}
	if len(g.picked) != 0 || len(g.answered[frontKey])+len(g.answered[backKey]) != 0 {
		t.Errorf("a no reached the Planner: %q %v", g.picked, g.answered)
	}
	g.open()
	for range habit.Times {
		g.dispatch("更新费用数据", topic)
	}
	if n := len(g.cards()); n != 0 {
		t.Errorf("%d cards after 不用", n)
	}
}

// A habit.json that does not parse, or is not there, costs the dispatch
// nothing and asks nothing: the counts start over.
func TestDispatchTopicBrokenFile(t *testing.T) {
	for _, name := range []string{"corrupt", "missing"} {
		g := newHabitRig(t)
		topic := `,"topic":"cost-refresh"`
		g.dispatch("更新费用数据", topic)
		g.dispatch("更新费用数据", topic)
		if name == "corrupt" {
			if err := os.WriteFile(g.path, []byte("{not json"), 0o600); err != nil {
				t.Fatal(err)
			}
		} else if err := os.Remove(g.path); err != nil {
			t.Fatal(err)
		}
		g.open()
		g.dispatch("更新费用数据", topic)
		if len(g.spawned) != 3 || len(g.cards()) != 0 {
			t.Errorf("%s: spawned %d (want 3), cards %d (want 0)", name, len(g.spawned), len(g.cards()))
		}
	}
}
