package server

import (
	"slices"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/planner/agent"
	"github.com/naozhi/naozhi/internal/session"
	"github.com/naozhi/naozhi/internal/sessionkey"
)

// The back Planner's requests run one at a time as the front's do, in
// passthrough too: plannerTurns.resulted answers every request of a key with
// the one result, which holds only if no two of a key run side by side.
func TestPlannerBackRunsSerially(t *testing.T) {
	for _, key := range []string{sessionkey.PlannerMainKey, sessionkey.PlannerBgKey} {
		t.Run(key, func(t *testing.T) {
			h := newParityHarness(t, parityOpts{mode: "passthrough"})
			turns := h.session(key, true)
			e := h.engine()
			for _, text := range []string{"回执一", "回执二"} {
				if _, err := e.submitPlanner(key, agent.SourceReceipt, nil, text, nil, session.AgentOpts{}, nil); err != nil {
					t.Fatal(err)
				}
			}
			turns.next(t, "the first receipt")
			select {
			case c := <-turns.calls:
				t.Fatalf("the second request ran beside the first: %+v", c)
			case <-time.After(300 * time.Millisecond):
			}
			turns.answer(okTurn("R1"))
			turns.next(t, "the second receipt")
			turns.answer(okTurn("R2"))
			h.waitEngineIdle()
		})
	}
}

// The ledger of requests in flight keeps each session's own: a user message
// of the front's and a scout turn of the back's are judged each by its
// own, the user's words belong to the front's alone, and a result of one
// does not answer the other's carried-over requests.
func TestPlannerTurnsByKey(t *testing.T) {
	h := newParityHarness(t, parityOpts{mode: "collect"})
	front := h.session(sessionkey.PlannerMainKey, false)
	back := h.session(sessionkey.PlannerBgKey, false)
	e := h.engine()
	said := &agent.Words{Text: "做吧"}
	if _, err := e.submitPlanner(sessionkey.PlannerMainKey, agent.SourceUser, said, "做吧", nil, session.AgentOpts{}, nil); err != nil {
		t.Fatal(err)
	}
	front.next(t, "the front's turn")
	if _, err := e.submitPlanner(sessionkey.PlannerBgKey, agent.SourceScout, nil, "巡检发现", nil, session.AgentOpts{}, nil); err != nil {
		t.Fatal(err)
	}
	back.next(t, "the back's turn")

	if got := e.plannerTurns.sources(sessionkey.PlannerMainKey); !slices.Equal(got, []agent.Source{agent.SourceUser}) {
		t.Errorf("front sources = %q", got)
	}
	if got := e.plannerTurns.sources(sessionkey.PlannerBgKey); !slices.Equal(got, []agent.Source{agent.SourceScout}) {
		t.Errorf("back sources = %q", got)
	}
	if w := e.plannerTurns.words(sessionkey.PlannerMainKey); len(w) != 1 || w[0].Text != "做吧" {
		t.Errorf("front words = %+v", w)
	}
	if w := e.plannerTurns.words(sessionkey.PlannerBgKey); len(w) != 0 {
		t.Errorf("back words = %+v, want none", w)
	}
	front.answer(okTurn("R"))
	back.answer(okTurn("R"))
	h.waitEngineIdle()
}

// A request counts as pending from its submit to its finish or drop: the
// one running and those queued behind it, which the ledger of requests
// begun does not hold. The back's conversation is not started over while any
// is.
func TestPlannerPendingCountsQueue(t *testing.T) {
	h := newParityHarness(t, parityOpts{mode: "collect"})
	turns := h.session(sessionkey.PlannerBgKey, false)
	e := h.engine()
	srv := &Server{hub: &Hub{engine: e}}
	key := sessionkey.PlannerBgKey
	submit := func(text string) {
		t.Helper()
		if _, err := e.submitPlanner(key, agent.SourceReceipt, nil, text, nil, session.AgentOpts{}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if n := srv.PlannerPending(key); n != 0 {
		t.Fatalf("pending before anything = %d", n)
	}
	submit("一")
	turns.next(t, "the first")
	submit("二")
	submit("三")
	if n := srv.PlannerPending(key); n != 3 {
		t.Errorf("pending with one running and two queued = %d, want 3", n)
	}
	if n := srv.PlannerPending(sessionkey.PlannerMainKey); n != 0 {
		t.Errorf("the front's pending = %d, want 0", n)
	}
	turns.answer(okTurn("R1"))
	turns.next(t, "the queued two, merged")
	turns.answer(okTurn("R2"))
	h.waitEngineIdle()
	if n := srv.PlannerPending(key); n != 0 {
		t.Errorf("pending once everything ran = %d", n)
	}

	// A queued request discarded is no longer pending.
	submit("四")
	turns.next(t, "the fourth")
	submit("五")
	srv.DropPlannerQueue(key)
	waitFor(t, func() bool { return srv.PlannerPending(key) == 1 })
	turns.answer(okTurn("R4"))
	h.waitEngineIdle()
	waitFor(t, func() bool { return srv.PlannerPending(key) == 0 })
}

// A request is still pending while its turn's end is being told: a wake
// chain submits its next block from there, and between the two the back's
// conversation must not look idle, or it would be replaced under the chain.
func TestPlannerPendingThroughDone(t *testing.T) {
	h := newParityHarness(t, parityOpts{mode: "collect"})
	turns := h.session(sessionkey.PlannerBgKey, false)
	e := h.engine()
	srv := &Server{hub: &Hub{engine: e}}
	key := sessionkey.PlannerBgKey
	during := make(chan int, 1)
	if _, err := e.submitPlanner(key, agent.SourceScout, nil, "第一批", nil, session.AgentOpts{}, func(string, error) {
		during <- srv.PlannerPending(key)
	}); err != nil {
		t.Fatal(err)
	}
	turns.next(t, "the first block")
	turns.answer(okTurn("R1"))
	select {
	case n := <-during:
		if n != 1 {
			t.Errorf("pending inside the turn's done = %d, want 1", n)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the turn's end was not told")
	}
	h.waitEngineIdle()
	waitFor(t, func() bool { return srv.PlannerPending(key) == 0 })
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
