package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// TestAnswerSentAgain: the user's answer whose turn failed goes again once
// its wait is over, as the turn it was — their words, from SourceAnswer —
// and says it was sent before; it is kept in the state file meanwhile, and
// not sent again once a turn went through.
func TestAnswerSentAgain(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.Local)
	a, _, turns := heldAgent(t, &now)
	turns.turnErr = errors.New("API Error: Can't reach the API server")
	w := Words{Text: "发", Question: "发版吗？", At: now}
	if err := a.TellAnswer("你问用户的「发版吗？」，用户的回答：发", w); err != nil {
		t.Fatal(err)
	}
	var st persisted
	if data, err := os.ReadFile(a.statePath()); err != nil || json.Unmarshal(data, &st) != nil || len(st.Owed) != 1 || st.Owed[0].Words.Text != "发" {
		t.Fatalf("state file keeps %+v (%v), want the answer", st.Owed, err)
	}
	a.reconcile(context.Background())
	if len(turns.sent) != 1 {
		t.Fatalf("sent %d times before its wait was over", len(turns.sent))
	}
	turns.turnErr = nil
	now = now.Add(time.Minute)
	a.reconcile(context.Background())
	a.reconcile(context.Background())
	if len(turns.sent) != 2 || turns.srcs[1] != SourceAnswer || turns.said[1] == nil || *turns.said[1] != w {
		t.Fatalf("sent %q from %q with %+v, want it once more as the user's answer", turns.sent, turns.srcs, turns.said)
	}
	if !strings.Contains(turns.sent[1], "用户的回答：发。网关重送：") {
		t.Errorf("second message does not say it was sent before: %s", turns.sent[1])
	}
	if len(a.state.Owed) != 0 {
		t.Errorf("still owed: %+v", a.state.Owed)
	}
}

// TestAnswerGivenUp: an answer no turn took is given up after answerTries,
// and the user told in the front's conversation, the back's answers too.
func TestAnswerGivenUp(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.Local)
	front, _, notes := heldAgent(t, &now)
	a, _, turns := heldAgent(t, &now)
	a.cfg.Leader = front
	turns.turnErr = errors.New("boom")
	if err := a.TellAnswer("用户的回答：发", Words{Text: "发"}); err != nil {
		t.Fatal(err)
	}
	for range 20 {
		now = now.Add(time.Hour)
		a.reconcile(context.Background())
	}
	if len(turns.sent) != answerTries || len(a.state.Owed) != 0 {
		t.Errorf("sent %d times, owed %+v; want %d and none", len(turns.sent), a.state.Owed, answerTries)
	}
	if len(notes.notes) != 1 || !strings.Contains(notes.notes[0], "「发」") {
		t.Errorf("front's notes = %q, want one naming the answer", notes.notes)
	}
}

// TestAnswerNotSentAgain: a turn somebody stopped, and one this run's end
// left to the CLI a shim holds, are not sent again; an answer still in the
// queue as the run ended is.
func TestAnswerNotSentAgain(t *testing.T) {
	for _, c := range []struct {
		name    string
		err     error
		closing bool
		owed    int
	}{
		{"interrupted", ErrAborted, false, 0},
		{"cut across by a restart", context.Canceled, true, 0},
		{"queued at a restart", ErrDropped, true, 1},
		{"dropped", ErrDropped, false, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.Local)
			a, _, turns := heldAgent(t, &now)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			a.done = ctx.Done()
			if c.closing {
				cancel()
			}
			turns.turnErr = c.err
			if err := a.TellAnswer("用户的回答：发", Words{Text: "发"}); err != nil {
				t.Fatal(err)
			}
			if len(a.state.Owed) != c.owed {
				t.Errorf("owed %+v, want %d", a.state.Owed, c.owed)
			}
		})
	}
}
