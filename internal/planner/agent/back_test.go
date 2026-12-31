package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/claudefs"
	"github.com/naozhi/naozhi/internal/datadir"
	"github.com/naozhi/naozhi/internal/sessionkey"
)

// backStart is the context a back conversation begins with in these tests:
// what a machine with a few MCP servers measures on a first call (the system
// prompt and the tools' definitions), twice the growth that replaces it.
const backStart = 120_000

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

// grow gives the back's conversation, begun at backStart, grown tokens more
// of context, its transcript last written quiet ago, and a shift that started
// age ago.
func (r *backRig) grow(t *testing.T, grown int64, quiet, age time.Duration) {
	t.Helper()
	writeGrown(t, r.b, "b1", backStart, backStart+grown, r.now.Add(-quiet))
	r.b.mu.Lock()
	r.b.state.ShiftAt = r.now.Add(-age)
	r.b.mu.Unlock()
}

// writeGrown writes a's transcript of conversation sid: a first call sent
// with first tokens of context, a sub-agent's line, and a last call with last.
func writeGrown(t *testing.T, a *Agent, sid string, first, last int64, mod time.Time) {
	t.Helper()
	path := claudefs.SessionJSONL(a.cfg.ClaudeDir, a.workDir(), sid)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	call := func(tokens int64) string {
		return fmt.Sprintf(`{"type":"assistant","message":{"usage":{"input_tokens":10,"cache_read_input_tokens":%d,"cache_creation_input_tokens":0}}}`+"\n", tokens-10)
	}
	body := `{"type":"user","message":{"role":"user","content":"hi"}}` + "\n" + call(first) +
		`{"type":"assistant","isSidechain":true,"message":{"usage":{"input_tokens":1,"cache_read_input_tokens":900000,"cache_creation_input_tokens":0}}}` + "\n" + call(last)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mod, mod); err != nil {
		t.Fatal(err)
	}
}

func (r *backRig) recreated() int {
	r.sess.mu.Lock()
	defer r.sess.mu.Unlock()
	return r.sess.recreated
}

// The back starts over, with no summary, once it is idle and its context grew
// 60k tokens or it is a day old: no handoff is asked for or stored, and
// nothing is handed to the new conversation.
func TestBackStartsOverWithoutHandoff(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		tokens int64
		quiet  time.Duration
		age    time.Duration
	}{
		{"grown 60k tokens", 70_000, 5 * time.Minute, time.Hour},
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
			writeGrown(t, r.b, "b2", backStart, backStart+90_000, r.now.Add(-5*time.Minute))
			r.b.reconcile(ctx)
			if r.recreated() != 1 {
				t.Errorf("started over again inside the gap: recreated %d", r.recreated())
			}
		})
	}
}

// Once the back has been quiet as long as its prompt cache lives, the next
// call writes the whole conversation to the cache again: it starts over
// before that when a new one would write enough less.
func TestBackStartsOverOnceItsCacheExpired(t *testing.T) {
	for _, tc := range []struct {
		name  string
		grown int64
		quiet time.Duration
		over  bool
	}{
		{"cache still warm", 20_000, 59 * time.Minute, false},
		{"expired", 20_000, time.Hour, true},
		{"expired with little on it", 10_000, time.Hour, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newBackRig(t)
			r.grow(t, tc.grown, tc.quiet, 2*time.Hour)
			r.b.reconcile(context.Background())
			if got := r.recreated() == 1; got != tc.over {
				t.Errorf("started over = %v, want %v", got, tc.over)
			}
			if len(r.rt.fakeTurns.sent) != 0 {
				t.Errorf("turns sent: %q, want none", r.rt.fakeTurns.sent)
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
		t.Fatalf("idle and grown 60k: recreated %d, want 1", r.recreated())
	}
}

// The growth is counted from the conversation's first call. With a few MCP
// servers' tools defined that call is past 100k tokens already: a limit on
// the whole context would replace the conversation after its every turn, and
// the answer to a question the back asked would come to one that never asked.
func TestBackSizeCountsFromItsFirstCall(t *testing.T) {
	ctx := context.Background()
	r := newBackRig(t)
	for i, tc := range []struct {
		why         string
		first, last int64
		over        bool
	}{
		{"one turn in, the context it began with", backStart, backStart, false},
		{"grown a little under the limit", backStart, backStart + backGrowTokens - 1_000, false},
		// A transcript with no first call in reach has nothing to count from.
		{"no first call", 0, 0, false},
		{"grown past the limit", backStart, backStart + backGrowTokens + 1_000, true},
	} {
		// Each write has its own time: the transcript is read again when it moves.
		mod := r.now.Add(-time.Duration(10+i) * time.Minute)
		if tc.first == 0 {
			path := claudefs.SessionJSONL(r.b.cfg.ClaudeDir, r.b.workDir(), "b1")
			if err := os.WriteFile(path, []byte(`{"type":"user","message":{"role":"user","content":"hi"}}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, mod, mod); err != nil {
				t.Fatal(err)
			}
		} else {
			writeGrown(t, r.b, "b1", tc.first, tc.last, mod)
		}
		r.b.mu.Lock()
		r.b.state.ShiftAt = r.now.Add(-time.Hour)
		r.b.mu.Unlock()
		r.b.reconcile(ctx)
		if got := r.recreated() == 1; got != tc.over {
			t.Fatalf("%s (first call %d, last %d): started over = %v, want %v", tc.why, tc.first, tc.last, got, tc.over)
		}
	}
}

// A conversation whose first call failed (an expired credential, the network)
// begins, in its transcript, with an assistant line whose usage is all zeros.
// That line is no first call: counted from it, everything the conversation
// began with would be growth, and it would be replaced after its first turn.
func TestBackSizeSkipsAFailedFirstCall(t *testing.T) {
	ctx := context.Background()
	r := newBackRig(t)
	failed := `{"type":"assistant","isApiErrorMessage":true,"message":{"model":"<synthetic>","usage":{"input_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"output_tokens":0}}}` + "\n"
	write := func(grown int64, mod time.Time) {
		t.Helper()
		writeGrown(t, r.b, "b1", backStart, backStart+grown, mod)
		path := claudefs.SessionJSONL(r.b.cfg.ClaudeDir, r.b.workDir(), "b1")
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append([]byte(failed), body...), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mod, mod); err != nil {
			t.Fatal(err)
		}
		r.b.mu.Lock()
		r.b.state.ShiftAt = r.now.Add(-time.Hour)
		r.b.mu.Unlock()
	}
	write(1_000, r.now.Add(-10*time.Minute))
	r.b.reconcile(ctx)
	if r.recreated() != 0 {
		t.Fatal("a conversation one turn in started over: its failed first call was counted from")
	}
	write(backGrowTokens+1_000, r.now.Add(-11*time.Minute))
	r.b.reconcile(ctx)
	if r.recreated() != 1 {
		t.Fatalf("grown past the limit from its first call that went through: recreated %d, want 1", r.recreated())
	}
}

// A back whose process is gone when its prompt changes (stopped and resumed,
// a shim that did not survive, a reboot) resumes a conversation still on the
// prompt it began with: the revival records no new version, and the
// conversation is replaced as a live one's is.
func TestBackPromptChangeWhileDead(t *testing.T) {
	ctx := context.Background()
	r := newBackRig(t)
	r.b.mu.Lock()
	r.b.state.Prompt = PromptVersionBack - 1
	r.b.mu.Unlock()
	r.sess.mu.Lock()
	r.sess.st.Alive = false
	r.sess.mu.Unlock()
	r.b.reconcile(ctx)
	r.b.reconcile(ctx)
	r.b.mu.Lock()
	got := r.b.state.Prompt
	r.b.mu.Unlock()
	if r.recreated() != 1 || got != PromptVersionBack || len(r.rt.fakeTurns.sent) != 0 {
		t.Errorf("recreated %d, prompt recorded %d (current %d), turns %q; want the old conversation replaced with no summary",
			r.recreated(), got, PromptVersionBack, r.rt.fakeTurns.sent)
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
