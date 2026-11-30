package agent

import (
	"context"
	"errors"
	"log/slog"

	"github.com/naozhi/naozhi/internal/planner/parked"
)

// ErrNoSession answers a message for a key that is neither of the Planner's
// two sessions.
var ErrNoSession = errors.New("不是 Planner 的会话")

// Home is the Planner session a source's turns run in (§15.24, D148).
type Home int

const (
	// HomeBack is the back session, planner:bg: what the gateway or a
	// session brings in.
	HomeBack Home = iota
	// HomeFront is the front, planner:main: what the user says.
	HomeFront
	// HomeAsker is the session the turn answers: a reply of its own whose
	// action blocks were not run, the answer to its question. The caller
	// names it.
	HomeAsker
)

// HomeOf is the session src's turns run in. The front takes the user's
// messages and the sessions they hand over, and what answers the front's own
// replies and questions; the back everything else. A web lookup's answer is
// the back's whoever asked: the front has a session's own tools (D149), so no
// turn outside content starts runs there. A source this table does not know
// is the back's: the user's conversation does not queue behind a turn nobody
// listed.
func HomeOf(src Source) Home {
	switch src {
	case SourceUser, SourceHandover, SourceShift:
		return HomeFront
	case SourceAnswer, SourceUnrun, SourceRefusal, SourcePatrolRefusal:
		return HomeAsker
	}
	return HomeBack
}

// Pair is the Planner's two sessions behind one set of methods: the layer
// that sends each source's turns to its session (HomeOf), so a caller names
// what it brings and not where it goes. A caller that must answer a session
// in particular (the action runner's receipts) names its key (the ...To and
// ...Turn methods). There is one stop switch, the front's.
type Pair struct {
	Front, Back *Agent
}

// NewPair builds the front and back Agents from cfg, which names neither
// key. What the front kept for the back before there were two (the receipts
// and watch lines waiting in agent.json) moves to the back's own state: the
// front takes none.
func NewPair(cfg Config) *Pair {
	cfg.Back, cfg.Leader, cfg.Key = false, nil, ""
	front := New(cfg)
	cfg.Back, cfg.Leader = true, front
	p := &Pair{Front: front, Back: New(cfg)}
	p.adoptHeld()
	return p
}

// adoptHeld moves the lines the front's state still holds to the back's.
func (p *Pair) adoptHeld() {
	f, b := p.Front, p.Back
	f.mu.Lock()
	moved := f.state.Held
	f.state.Held = nil
	if len(moved) > 0 {
		f.saveLocked()
	}
	f.mu.Unlock()
	if len(moved) == 0 {
		return
	}
	b.mu.Lock()
	for _, h := range moved {
		b.holdLocked(h)
	}
	b.mu.Unlock()
	slog.Info("planner: lines held for the Planner moved to the back session", "lines", len(moved))
}

// Session is the Agent keeping key, nil for a key that is neither's.
func (p *Pair) Session(key string) *Agent {
	switch key {
	case p.Front.key:
		return p.Front
	case p.Back.key:
		return p.Back
	}
	return nil
}

// For is the Agent a turn from src goes to; asker is the session a HomeAsker
// source answers, the back's when it names none.
func (p *Pair) For(src Source, asker string) *Agent {
	switch HomeOf(src) {
	case HomeFront:
		return p.Front
	case HomeAsker:
		if a := p.Session(asker); a != nil {
			return a
		}
	}
	return p.Back
}

// Enabled reports whether planner.enabled turned the Planner on.
func (p *Pair) Enabled() bool { return p != nil && p.Front.Enabled() }

// Start runs both sessions' lifecycles until ctx ends.
func (p *Pair) Start(ctx context.Context, turns Turns) {
	p.Front.Start(ctx, turns)
	p.Back.Start(ctx, turns)
}

// Status is the front's: the session the page is on.
func (p *Pair) Status() Status { return p.Front.Status() }

// Name is the cross-session name of the session the dispatched sessions
// report to: the back's.
func (p *Pair) Name() string { return p.Back.Name() }

// Busy reports whether the back is on a turn: a report may wait behind it.
func (p *Pair) Busy() bool { return p.Back.Busy() }

// ShiftName names the front's conversation's shift, which a web lookup's
// count is per (the back starts over too often to count by).
func (p *Pair) ShiftName() string { return p.Front.ShiftName() }

// Wake starts a turn from src with each block, in the session HomeOf names
// (the back's for a source that answers one: use WakeFor).
func (p *Pair) Wake(src Source, sent func(block int, err error), blocks ...string) error {
	return p.For(src, "").Wake(src, sent, blocks...)
}

// WakeFor is Wake for a source that answers a session, asker.
func (p *Pair) WakeFor(asker string, src Source, sent func(block int, err error), blocks ...string) error {
	return p.For(src, asker).Wake(src, sent, blocks...)
}

// WakeEnded is Wake with each block's turn end told.
func (p *Pair) WakeEnded(src Source, sent, ended func(block int, err error), blocks ...string) error {
	return p.For(src, "").WakeEnded(src, sent, ended, blocks...)
}

// Note shows text in the front's conversation, the one the user reads: what
// the gateway says to them, whichever session's reply it is about.
func (p *Pair) Note(text string) { p.Front.Note(text) }

// RecordDispatched keeps a session the front dispatched for its next snapshot.
func (p *Pair) RecordDispatched(d Dispatched) { p.Front.RecordDispatched(d) }

// Tell, TellLater, TellAlong, TellPatrol, TellPatrolLater, TellPatrolAlong and
// TellWatch are the receipts about sessions and what they did: the back's.
func (p *Pair) Tell(text string) error           { return p.Back.Tell(text) }
func (p *Pair) TellLater(text string) error      { return p.Back.TellLater(text) }
func (p *Pair) TellAlong(text string)            { p.Back.TellAlong(text) }
func (p *Pair) TellPatrol(text string) error     { return p.Back.TellPatrol(text) }
func (p *Pair) TellPatrolLater(t string) error   { return p.Back.TellPatrolLater(t) }
func (p *Pair) TellPatrolAlong(text string)      { p.Back.TellPatrolAlong(text) }
func (p *Pair) TellWatch(key, line string) error { return p.Back.TellWatch(key, line) }

// SetWatchNow wires what a waiting watch line is checked against (the back's).
func (p *Pair) SetWatchNow(now func(key, line string) (fresh string, ok bool)) {
	p.Back.SetWatchNow(now)
}

// Tidying reports whether the morning tidy's turn is in flight (the back's).
func (p *Pair) Tidying() bool { return p.Back.Tidying() }

// SetTaskIndex lists the 任务 for the front's handoff.
func (p *Pair) SetTaskIndex(f func() []TaskLine) { p.Front.SetTaskIndex(f) }

// SetRoutines lists the standing tasks for the front's snapshot: a routine
// block runs only in a turn the user started.
func (p *Pair) SetRoutines(f func() []Routine) { p.Front.SetRoutines(f) }

// SetTopics lists the topics lately dispatched for the front's snapshot: it
// is the front that names a dispatch's topic.
func (p *Pair) SetTopics(f func() []Topic) { p.Front.SetTopics(f) }

// session is key's Agent, or ErrNoSession.
func (p *Pair) session(key string) (*Agent, error) {
	if a := p.Session(key); a != nil {
		return a, nil
	}
	return nil, ErrNoSession
}

// TellTo is Tell for session key: the receipt of a dispatch that failed, in
// the session whose reply asked for it.
func (p *Pair) TellTo(key, text string) error {
	a, err := p.session(key)
	if err != nil {
		return err
	}
	return a.Tell(text)
}

// TellUnrunTo, TellRefusedTo, TellWatchRefusedTo and TellPatrolRefusedTo send
// the receipt of the action blocks a reply of session key did not run, to
// that session.
func (p *Pair) TellUnrunTo(key, text string) error {
	a, err := p.session(key)
	if err != nil {
		return err
	}
	return a.TellUnrun(text)
}

func (p *Pair) TellRefusedTo(key, text string) error {
	a, err := p.session(key)
	if err != nil {
		return err
	}
	return a.TellRefused(text)
}

func (p *Pair) TellWatchRefusedTo(key, text string) error {
	a, err := p.session(key)
	if err != nil {
		return err
	}
	return a.TellWatchRefused(text)
}

func (p *Pair) TellPatrolRefusedTo(key, text string) error {
	a, err := p.session(key)
	if err != nil {
		return err
	}
	return a.TellPatrolRefused(text)
}

// TellAnswerTo sends the user's answer to a question to the session that
// asked it.
func (p *Pair) TellAnswerTo(key, text string, w Words) error {
	a, err := p.session(key)
	if err != nil {
		return err
	}
	return a.TellAnswer(text, w)
}

// OutsideTurn, UnrunTurn, WatchTurn, PatrolTurn, PatrolTaskTurn and TurnWords
// are the turn state of session key (Agent's of the same names): the action
// runner judges a result by the requests in flight on the session it came
// from. Zero for a key that is neither's.
func (p *Pair) OutsideTurn(key string) string {
	if a := p.Session(key); a != nil {
		return a.OutsideTurn()
	}
	return ""
}

func (p *Pair) UnrunTurn(key string) bool {
	a := p.Session(key)
	return a != nil && a.UnrunTurn()
}

func (p *Pair) WatchTurn(key string) bool {
	a := p.Session(key)
	return a != nil && a.WatchTurn()
}

func (p *Pair) PatrolTurn(key string) bool {
	a := p.Session(key)
	return a != nil && a.PatrolTurn()
}

func (p *Pair) PatrolTaskTurn(key string) bool {
	a := p.Session(key)
	return a != nil && a.PatrolTaskTurn()
}

func (p *Pair) TurnWords(key string) []Words {
	if a := p.Session(key); a != nil {
		return a.TurnWords()
	}
	return nil
}

// Remember, Park and Parked are the front's: what the user's turns do.
// ReadRules and ReadDeny are the back's read scope, whose deny rules the
// front keeps too; they depend on neither session's state.
func (p *Pair) Remember(workspace, name, text string) (string, error) {
	return p.Front.Remember(workspace, name, text)
}
func (p *Pair) Park(text, source string) error    { return p.Front.Park(text, source) }
func (p *Pair) Parked() []parked.Entry            { return p.Front.Parked() }
func (p *Pair) ReadRules() (allow, deny []string) { return p.Back.ReadRules() }
func (p *Pair) ReadDeny() []string                { return p.Back.ReadDeny() }
