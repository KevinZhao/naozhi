package agent

import (
	"errors"
	"slices"
	"testing"
	"time"
)

// The Planner page folds a turn into 动态 by its entry's source alone
// (§15.14 ②, D113): your turns (your message, a session you handed over,
// your answer) never fold, nor does the shift change, its separator; every
// turn the gateway, a session or outside content started does. A source is
// a turn of its own, never merged with the user's message (Alone), when its
// limits differ from a user turn's: outside content (scout, briefing, the
// receipts of what those were refused), a watched
// session's turn end (D138; not outside even when the session read outside
// content, D150) and the patrol's findings and receipts (§15.23 ③: the
// user's own repository, so not outside).
func TestSourceEntryAndDynamic(t *testing.T) {
	dynamic := DynamicSources()
	for _, tc := range []struct {
		src            Source
		entry          string
		folds          bool
		alone, outside bool
	}{
		{SourceUser, "", false, false, false},
		{SourceHandover, "", false, false, false},
		{SourceAnswer, "answer", false, false, false},
		{SourceShift, "shift", false, false, false},
		{SourceReceipt, "receipt", true, false, false},
		{SourceReminder, "reminder", true, false, false},
		{SourceScout, "scout", true, true, true},
		{SourceBriefing, "briefing", true, true, true},
		{SourceRefusal, "refusal", true, true, true},
		{SourceUnrun, "unrun", true, false, false},
		{SourceMorning, "morning", true, false, false},
		{SourceWatch, "watch", true, true, false},
		{SourcePatrol, "patrol", true, true, false},
		{SourcePatrolRefusal, "refusal", true, true, false},
		{SourcePatrolReceipt, "receipt", true, true, false},
	} {
		if got := tc.src.Entry(); got != tc.entry {
			t.Errorf("%s.Entry() = %q, want %q", tc.src, got, tc.entry)
		}
		if got := slices.Contains(dynamic, tc.src.Entry()); got != tc.folds {
			t.Errorf("%s folds into 动态 = %v, want %v", tc.src, got, tc.folds)
		}
		if tc.src.Alone() != tc.alone || tc.src.Outside() != tc.outside {
			t.Errorf("%s: alone %v outside %v, want %v %v", tc.src, tc.src.Alone(), tc.src.Outside(), tc.alone, tc.outside)
		}
	}
	if !slices.IsSorted(dynamic) {
		t.Errorf("DynamicSources() = %q, not sorted", dynamic)
	}
}

// TestTurnSourceJudgement: the turn in flight is judged by every source of
// its requests, which is what the action runner limits it by. Outside
// content names it; a receipt of blocks not run (outside or not) makes it
// that receipt's own turn, so what was refused gets no receipt again; a
// watch turn (D138), a patrol turn and a receipt about a session the patrol
// dispatched (§15.23 ③) are each told apart; the morning tidy is what the
// brief waits on (§15.18). Before Start nothing is in flight.
func TestTurnSourceJudgement(t *testing.T) {
	now := time.Now()
	a, _ := newTestAgent(t, &fakeSessions{}, &now)
	if a.OutsideTurn() != "" || a.UnrunTurn() || a.WatchTurn() || a.PatrolTurn() || a.PatrolTaskTurn() || a.Tidying() {
		t.Fatal("a turn judged before Start")
	}
	turns := &fakeTurns{}
	a.turns = turns
	for _, tc := range []struct {
		sources              []Source
		outside              string
		unrun, watch, patrol bool
		patrolTask, tidying  bool
	}{
		{sources: nil},
		{sources: []Source{SourceReceipt, SourceUser}},
		{sources: []Source{SourceReminder}},
		{sources: []Source{SourceUnrun, SourceUser}, unrun: true},
		{sources: []Source{SourceRefusal}, outside: "被拒动作的回执", unrun: true},
		{sources: []Source{SourceBriefing, SourceScout}, outside: "会前简报、巡检"},
		{sources: []Source{SourceMorning}, tidying: true},
		{sources: []Source{SourceWatch}, watch: true},
		// A watch turn beside one outside content started (a request carried
		// over a restart) is judged by both: the ledger stays shut.
		{sources: []Source{SourceScout, SourceWatch}, outside: "巡检", watch: true},
		{sources: []Source{SourcePatrol}, patrol: true},
		{sources: []Source{SourceUser, SourcePatrol}, patrol: true},
		{sources: []Source{SourcePatrolRefusal}, unrun: true, patrol: true},
		{sources: []Source{SourcePatrolReceipt}, patrolTask: true},
	} {
		turns.sources = tc.sources
		if got := a.OutsideTurn(); got != tc.outside || a.UnrunTurn() != tc.unrun || a.WatchTurn() != tc.watch ||
			a.PatrolTurn() != tc.patrol || a.PatrolTaskTurn() != tc.patrolTask || a.Tidying() != tc.tidying {
			t.Errorf("%v: outside %q unrun %v watch %v patrol %v patrol task %v tidying %v", tc.sources, got,
				a.UnrunTurn(), a.WatchTurn(), a.PatrolTurn(), a.PatrolTaskTurn(), a.Tidying())
		}
	}
}

// A due promise's wake (wireup.PromiseReminder) is a turn from
// SourceReminder with no user words: not outside content, so its dispatch
// and status run (§15.6 limits only scout, briefing and refusal turns),
// and not the user's, so relay, remember and the like are refused
// (D98). Wake errors when the Planner cannot take it, for the caller to owe.
func TestReminderTurnFooting(t *testing.T) {
	now := time.Now()
	a, _ := newTestAgent(t, &fakeSessions{}, &now)
	if err := a.Wake(SourceReminder, nil, "<naozhi-reminder>x</naozhi-reminder>"); !errors.Is(err, ErrNotReady) {
		t.Fatalf("wake before Start: %v, want ErrNotReady", err)
	}
	turns := &fakeTurns{sources: []Source{SourceReminder}}
	a.turns = turns
	if err := a.Wake(SourceReminder, nil, "<naozhi-reminder>x</naozhi-reminder>"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(turns.srcs, []Source{SourceReminder}) || turns.said[0] != nil {
		t.Errorf("submitted from %q with words %v", turns.srcs, turns.said[0])
	}
	if err := a.SetStopped(true); err != nil {
		t.Fatal(err)
	}
	if err := a.Wake(SourceReminder, nil, "<naozhi-reminder>x</naozhi-reminder>"); !errors.Is(err, ErrStopped) {
		t.Errorf("wake while stopped: %v, want ErrStopped", err)
	}
}

// The receipt of a turn's blocks not run starts a turn with no user words,
// from a source that holds it to the limits of the turn refused: an outside
// turn's and a patrol turn's (TellPatrolRefused) from sources of their own,
// which also mark the turn a receipt's, so it gets none again and the two do
// not go round; a watch turn's (TellWatchRefused) from SourceWatch itself
// (D150), a watch turn like the one it answers, so what was refused is not
// run there either.
func TestRefusedReceipts(t *testing.T) {
	for _, tc := range []struct {
		tell func(*Agent, string) error
		src  Source
	}{
		{(*Agent).TellRefused, SourceRefusal},
		{(*Agent).TellUnrun, SourceUnrun},
		{(*Agent).TellWatchRefused, SourceWatch},
		{(*Agent).TellPatrolRefused, SourcePatrolRefusal},
	} {
		now := time.Now()
		a, _ := newTestAgent(t, &fakeSessions{}, &now)
		turns := &fakeTurns{}
		a.turns = turns
		if err := tc.tell(a, "第 1 块（dispatch）没有执行"); err != nil {
			t.Fatal(err)
		}
		if len(turns.sent) != 1 || turns.srcs[0] != tc.src || turns.said[0] != nil ||
			turns.sent[0] != "<naozhi-receipt>\n第 1 块（dispatch）没有执行\n</naozhi-receipt>" {
			t.Errorf("sent %q from %q with words %v, want the receipt from %s", turns.sent, turns.srcs, turns.said, tc.src)
		}
	}
}

// TestWatchReceiptTurn (D150): the receipt of a watch turn's blocks has no
// source of its own. It goes from SourceWatch, so the turn it starts is
// judged a watch turn by the ledger of requests in flight, across a restart
// too: what the watch turn was refused is refused there again. It is not a
// receipt's own turn and not an outside one, which would let it promise and
// ask; and it runs alone, as the watch turn did.
func TestWatchReceiptTurn(t *testing.T) {
	now := time.Now()
	a, _ := newTestAgent(t, &fakeSessions{}, &now)
	turns := &fakeTurns{}
	a.turns = turns
	if err := a.TellWatchRefused("第 1 块（dispatch）没有执行"); err != nil {
		t.Fatal(err)
	}
	if len(turns.srcs) != 1 || !turns.srcs[0].Alone() {
		t.Fatalf("submitted from %q, want one turn of its own", turns.srcs)
	}
	turns.sources = turns.srcs
	if !a.WatchTurn() || a.UnrunTurn() || a.OutsideTurn() != "" || a.PatrolTurn() || a.PatrolTaskTurn() {
		t.Errorf("the receipt's turn: watch %v unrun %v outside %q patrol %v %v; want a watch turn and nothing else",
			a.WatchTurn(), a.UnrunTurn(), a.OutsideTurn(), a.PatrolTurn(), a.PatrolTaskTurn())
	}
}

// TestSourceCarried: a request the turn ledger kept from a build before
// D150 under a watch source this build no longer has is a watch turn's, and
// a web lookup's answer from a build that still ran them an outside turn's,
// not one of no source, which no limit would hold; the rest are themselves.
func TestSourceCarried(t *testing.T) {
	if !Source("lookup").Carried().Outside() {
		t.Error("a lookup's answer carried over is not held as outside content")
	}
	for src, want := range map[Source]Source{
		"watch_outside": SourceWatch, "watch_refusal": SourceWatch, "lookup": SourceScout,
		SourceWatch: SourceWatch, SourceScout: SourceScout, SourceRefusal: SourceRefusal, SourceUser: SourceUser, SourcePatrolRefusal: SourcePatrolRefusal,
	} {
		if got := src.Carried(); got != want {
			t.Errorf("%q carried over is %q, want %q", src, got, want)
		}
	}
}
