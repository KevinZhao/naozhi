package wireup

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/notify"
	"github.com/naozhi/naozhi/internal/planner/agent"
	"github.com/naozhi/naozhi/internal/planner/habit"
	"github.com/naozhi/naozhi/internal/planner/workspace"
	"github.com/naozhi/naozhi/internal/sessionkey"
)

// answered records what HabitAnswer hands the Planner.
type answered struct {
	key, text string
	words     agent.Words
	err       error
}

func (a *answered) TellAnswerTo(key, text string, w agent.Words) error {
	a.key, a.text, a.words = key, text, w
	return a.err
}

// TestHabitAnswer: a time picked on the gateway's card goes to the front
// session as an answer of the user's — a turn they started, their pick its
// words — and to no other; a Planner that is off fails the pick, so the
// card stays for another.
func TestHabitAnswer(t *testing.T) {
	now := time.Date(2026, 11, 17, 9, 20, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	inbox := notify.New(notify.Config{System: func(string, string) error { return nil }})
	reg := workspace.Load("", "node1")
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	w, ok := reg.Ensure(dir)
	if !ok {
		t.Fatal("workspace not registered")
	}
	planner := &answered{}
	h := habit.New(habit.Config{Now: clock, Inbox: inbox, Workspace: HabitWorkspace(reg), Answer: HabitAnswer(planner, clock), Routines: HabitRoutines(nil)})
	inbox.HandleDecisions(habit.Handler, h.Decide)
	for range habit.Times {
		now = now.Add(24 * time.Hour)
		h.Dispatched(w.ID, "cost-refresh", "更新费用数据", "task:ab12")
	}
	open, _ := inbox.List(0)
	if len(open) != 1 || open[0].Why != "工作区 "+w.Name+"：11-18 09:20、11-19 09:20、11-20 09:20" {
		t.Fatalf("open = %+v", open)
	}
	card := open[0]
	pick := card.Decision.Actions[0]

	planner.err = agent.ErrOff
	var refused notify.Refused
	if err := inbox.Decide(card.ID, pick); !errors.As(err, &refused) {
		t.Fatalf("with the Planner off: %v, want the pick refused", err)
	}
	planner.err = nil
	if err := inbox.Decide(card.ID, pick); err != nil {
		t.Fatal(err)
	}
	if planner.key != sessionkey.PlannerMainKey {
		t.Errorf("the pick went to %q, want the front", planner.key)
	}
	if want := (agent.Words{Text: string(pick), Question: card.Title, At: now}); planner.words != want {
		t.Errorf("words = %+v, want %+v", planner.words, want)
	}

	if got := PlannerTopics(h)(); !slices.Equal(got, []agent.Topic{{Name: "cost-refresh", Title: "更新费用数据", N: 3}}) {
		t.Errorf("topics for the snapshot = %+v", got)
	}
	// A Planner that is off, as the real one answers.
	if err := HabitAnswer(agent.NewPair(agent.Config{}), nil)("交接", "问题", "每周一 9:00"); !errors.Is(err, agent.ErrOff) {
		t.Errorf("with the Planner off: %v, want ErrOff", err)
	}
}
