package agent

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/datadir"
	"github.com/naozhi/naozhi/internal/sessionkey"
)

// backRig is the back Planner alone, its conversation under way.
type backRig struct {
	p    *Pair
	b    *Agent
	sess *fakeSessions
	rt   *recTurns
	lay  datadir.Layout
	now  *time.Time
}

func newBackRig(t *testing.T) *backRig {
	t.Helper()
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, loc)
	p, ps, rt, lay := newTestPair(t, &now)
	b := p.Back
	b.cfg.ClaudeDir = t.TempDir()
	sess := ps.by[sessionkey.PlannerBgKey]
	sess.st = SessionState{Exists: true, Alive: true, SessionID: "b1"}
	r := &backRig{p: p, b: b, sess: sess, rt: rt, lay: lay, now: &now}
	b.reconcile(context.Background()) // marks today's shift
	return r
}

// grow gives the back's conversation tokens of context, its transcript
// last written quiet ago, and a shift that started age ago.
func (r *backRig) grow(t *testing.T, tokens int64, quiet, age time.Duration) {
	t.Helper()
	writeTranscript(t, r.b, r.b.cfg.ClaudeDir, "b1", tokens, r.now.Add(-quiet))
	r.b.mu.Lock()
	r.b.state.ShiftAt = r.now.Add(-age)
	r.b.mu.Unlock()
}

func (r *backRig) recreated() int {
	r.sess.mu.Lock()
	defer r.sess.mu.Unlock()
	return r.sess.recreated
}

// The back starts over, with no summary, once it is idle and its context is
// past 60k tokens or it is a day old: no handoff is asked for or stored, and
// nothing is handed to the new conversation.
func TestBackStartsOverWithoutHandoff(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		tokens int64
		quiet  time.Duration
		age    time.Duration
	}{
		{"past 60k tokens", 70_000, 5 * time.Minute, time.Hour},
		{"a day old", 5_000, time.Minute, 25 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newBackRig(t)
			r.grow(t, tc.tokens, tc.quiet, tc.age)
			r.b.reconcile(ctx)
			if r.recreated() != 1 {
				t.Fatalf("recreated %d, want 1", r.recreated())
			}
			if len(r.rt.fakeTurns.sent) != 0 {
				t.Errorf("turns sent: %q, want none (no handoff ask, no summary)", r.rt.fakeTurns.sent)
			}
			if _, err := os.Stat(r.lay.PlannerHandoffRoot()); err == nil {
				t.Error("a handoff directory was written")
			}
			r.b.mu.Lock()
			pending, shiftAt := r.b.state.Handoff, r.b.state.ShiftAt
			r.b.mu.Unlock()
			if pending != "" || !shiftAt.Equal(*r.now) {
				t.Errorf("handoff %q, shift at %v", pending, shiftAt)
			}
			// The new conversation is not started over again at once.
			r.sess.mu.Lock()
			r.sess.st.SessionID = "b2"
			r.sess.mu.Unlock()
			writeTranscript(t, r.b, r.b.cfg.ClaudeDir, "b2", 90_000, r.now.Add(-5*time.Minute))
			r.b.reconcile(ctx)
			if r.recreated() != 1 {
				t.Errorf("started over again inside the gap: recreated %d", r.recreated())
			}
		})
	}
}

// It does not while anything runs or waits: a turn running, a request
// submitted and not finished (queued behind it, or just begun), a request the
// last run carried over, the transcript just written; nor with little context
// and a young conversation, nor one that has said nothing.
func TestBackWaitsForIdle(t *testing.T) {
	ctx := context.Background()
	r := newBackRig(t)
	check := func(why string) {
		t.Helper()
		r.b.reconcile(ctx)
		if r.recreated() != 0 {
			t.Fatalf("%s: started over", why)
		}
	}

	r.grow(t, 20_000, 10*time.Minute, time.Hour)
	check("small and young")
	// (A transcript is re-read when its size or time moves: each write below
	// has its own time.)
	r.grow(t, 90_000, 11*time.Minute, 20*time.Minute)
	r.sess.mu.Lock()
	r.sess.st.Running = true
	r.sess.mu.Unlock()
	check("a turn running")
	r.sess.mu.Lock()
	r.sess.st.Running = false
	r.sess.mu.Unlock()
	r.rt.pending = 1
	check("a request pending")
	r.rt.pending = 0
	r.rt.sources = []Source{SourceReceipt}
	check("a request in flight")
	r.rt.sources = nil
	r.grow(t, 90_000, 20*time.Second, 20*time.Minute)
	check("the transcript just written")
	r.grow(t, 90_000, 10*time.Minute, 5*time.Minute)
	check("inside the gap since it began")
	r.sess.mu.Lock()
	r.sess.st.SessionID = ""
	r.sess.mu.Unlock()
	r.b.state.ShiftAt = r.now.Add(-48 * time.Hour)
	check("a conversation that said nothing")

	// The first moment nothing holds it, it goes.
	r.sess.mu.Lock()
	r.sess.st.SessionID = "b1"
	r.sess.mu.Unlock()
	r.grow(t, 90_000, 13*time.Minute, 20*time.Minute)
	r.b.reconcile(ctx)
	if r.recreated() != 1 {
		t.Fatalf("idle and past 60k: recreated %d, want 1", r.recreated())
	}
}

// A new back prompt starts a new conversation with no summary; the front's
// own prompt version does not enter into it.
func TestBackPromptChangeStartsOver(t *testing.T) {
	ctx := context.Background()
	r := newBackRig(t)
	r.b.mu.Lock()
	r.b.state.Prompt = PromptVersionBack - 1
	r.b.mu.Unlock()
	r.b.reconcile(ctx)
	if r.recreated() != 1 || len(r.rt.fakeTurns.sent) != 0 {
		t.Fatalf("recreated %d, turns %q", r.recreated(), r.rt.fakeTurns.sent)
	}
	r.b.mu.Lock()
	got := r.b.state.Prompt
	r.b.mu.Unlock()
	if got != PromptVersionBack {
		t.Errorf("prompt = %d, want %d", got, PromptVersionBack)
	}
}

// The front's conversation is long: a hundred thousand tokens and days of
// age do not replace it, a change of prompt restarts its process and does
// not replace it, and only its size (past 250k) does, with a handoff.
func TestFrontConversationIsLong(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, loc)
	sess := &fakeSessions{st: SessionState{Exists: true, Alive: true, SessionID: "s1"}}
	a, lay := newTestAgent(t, sess, &now)
	turns := &fakeTurns{reply: "## 进行中\n- 线 A"}
	a.turns = turns
	a.cfg.ClaudeDir = t.TempDir()
	ctx := context.Background()
	a.reconcile(ctx)

	writeTranscript(t, a, a.cfg.ClaudeDir, "s1", 100_000, now.Add(-time.Hour))
	a.mu.Lock()
	a.state.ShiftAt = now.Add(-72 * time.Hour)
	a.mu.Unlock()
	a.reconcile(ctx)
	if sess.recreated != 0 || len(turns.sent) != 0 {
		t.Fatalf("100k tokens and 3 days: recreated %d, turns %q", sess.recreated, turns.sent)
	}

	a.mu.Lock()
	a.state.Prompt = PromptVersionFront - 1
	a.mu.Unlock()
	a.reconcile(ctx) // released
	a.reconcile(ctx) // revived on the conversation
	if sess.recreated != 0 || len(turns.sent) != 0 || !sess.st.Alive {
		t.Fatalf("a new prompt: recreated %d, turns %q, alive %v", sess.recreated, turns.sent, sess.st.Alive)
	}

	writeTranscript(t, a, a.cfg.ClaudeDir, "s1", 260_000, now.Add(-time.Hour))
	a.reconcile(ctx)
	if sess.recreated != 1 || len(turns.sent) < 2 {
		t.Fatalf("260k tokens: recreated %d, turns %d, want a shift change with a handoff", sess.recreated, len(turns.sent))
	}
	if files, _ := os.ReadDir(lay.PlannerHandoffRoot()); len(files) != 1 {
		t.Errorf("handoffs stored: %v", files)
	}
}
