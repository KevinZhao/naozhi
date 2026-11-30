package agent

import (
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/sessionkey"
)

// pendingTurns says how many requests each key has under way.
type pendingTurns struct {
	fakeTurns
	pending map[string]int
}

func (p *pendingTurns) PlannerPending(key string) int { return p.pending[key] }

// The front's status says how much the back has under way: its requests
// running and waiting, one at least while a turn of it runs that this run
// did not count (carried over a restart), none while it is idle. The
// front's own requests are not the back's.
func TestStatusCountsTheBack(t *testing.T) {
	now := time.Now()
	p, ps, _, _ := newTestPair(t, &now)
	main, bg := sessionkey.PlannerMainKey, sessionkey.PlannerBgKey
	turns := &pendingTurns{pending: map[string]int{}}
	p.Front.turns, p.Back.turns = turns, turns

	if st := p.Front.Status(); st.Back != 0 || st.Key != main {
		t.Fatalf("idle: %+v, want nothing under way", st)
	}
	turns.pending[main] = 2
	if st := p.Front.Status(); st.Back != 0 {
		t.Errorf("the front's own requests counted as the back's: %+v", st)
	}
	turns.pending[bg] = 3
	if st := p.Front.Status(); st.Back != 3 {
		t.Errorf("Back = %d, want the back's 3", st.Back)
	}
	turns.pending[bg] = 0
	ps.f(bg).st.Running = true
	if st := p.Front.Status(); st.Back != 1 {
		t.Errorf("Back = %d, want 1 for a turn running that nothing counted", st.Back)
	}
	// The back's own status has no back behind it.
	if st := p.Back.Status(); st.Back != 0 || st.Key != bg {
		t.Errorf("the back's status = %+v", st)
	}
	// A front on its own (no Pair) says nothing of one.
	lone, _ := newTestAgent(t, &fakeSessions{key: main}, &now)
	if st := lone.Status(); st.Back != 0 {
		t.Errorf("a lone agent's Back = %d", st.Back)
	}
}
