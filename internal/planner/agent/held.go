package agent

import (
	"log/slog"
	"slices"
	"strings"
	"time"
)

const (
	// heldMax bounds the lines waiting, oldest dropped past it: a Planner
	// that never goes idle must not grow its state file, nor one turn's
	// message, without end.
	heldMax = 40
	// watchEvery is how often one watched session's turn ends wake the
	// Planner (§15.22 ①, D138), counted from the turn the last went in.
	watchEvery = 10 * time.Minute
	// watchBatch is how many sessions' lines go in one watch turn: each
	// carries its session's last reply (D150), and the lines that piled up
	// behind a long turn must not go as one message the size of a
	// conversation. The rest go in the next.
	watchBatch = 8
)

// heldReceipt is a line waiting in the session's state file. One that is no
// watch line rides on the next receipt and never starts a turn of its own
// (TellAlong). Watch is a watched session's turn end (TellWatch) and Key
// its session: it waits for an idle Planner and for its session's
// watchEvery, and goes in a watch turn of its own, never in a receipt's.
// Patrol is a line about a session dispatched to fix a patrol finding: the
// turn it goes in is from SourcePatrolReceipt.
type heldReceipt struct {
	Text   string    `json:"text"`
	At     time.Time `json:"at"`
	Watch  bool      `json:"watch,omitempty"`
	Patrol bool      `json:"patrol,omitempty"`
	Key    string    `json:"key,omitempty"`
}

// TellWatch tells the Planner that session key, one the user opened (观察中),
// ended a turn normally (§15.22 ①, D138): line is the gateway's JSON line of
// it. It goes as a turn from SourceWatch, which runs only note, notify and
// front blocks; the lines of several sessions go in one. One
// session's lines go at most once in watchEvery, counted from the turn the
// last one went in: until then, and while a Planner turn runs or the shift
// changes, the line waits in the state file, a later line of the same
// session replacing it, so the turns that ended meanwhile are told as one,
// the latest. The error is why the Planner takes none (off, stopped, not
// ready): nothing is kept then.
func (a *Agent) TellWatch(key, line string) error {
	line = strings.TrimSpace(line)
	if key == "" || line == "" {
		return nil
	}
	if err := a.tellable(); err != nil {
		return err
	}
	now := a.cfg.Now()
	a.mu.Lock()
	a.state.Held = slices.DeleteFunc(a.state.Held, func(h heldReceipt) bool { return h.Watch && h.Key == key })
	a.holdLocked(heldReceipt{Text: line, At: now, Watch: true, Key: key})
	at, told := a.watchSent[key]
	a.mu.Unlock()
	if due := at.Add(watchEvery); told && now.Before(due) {
		a.pokeAt(due.Sub(now))
		return nil
	}
	// A busy Planner's are sent by the loop's next reconcile.
	a.flushWatch(now)
	return nil
}

// SetWatchNow wires what a waiting watch line is checked against as it goes
// out (action.Runner.WatchNow); the runner is built after the Planner, so it
// comes in later. now returns key's line as its session stands then; ok
// false is a session no longer told of (观察 turned off, in custody, gone),
// whose line is dropped. A line may wait minutes, so the one written as it
// was handed in is not sent unchecked.
func (a *Agent) SetWatchNow(now func(key, line string) (fresh string, ok bool)) {
	a.mu.Lock()
	a.watchNow = now
	a.mu.Unlock()
}

// flushWatch sends the watch lines waiting once the Planner is idle in its
// current conversation, each as its session stands now (SetWatchNow), in
// one turn, dropped once it is submitted. A session told of within
// watchEvery keeps waiting, and so do the lines past watchBatch, the oldest
// going first.
func (a *Agent) flushWatch(now time.Time) {
	a.tellMu.Lock()
	defer a.tellMu.Unlock()
	a.mu.Lock()
	shifting, fresh := a.shifting, a.watchNow
	var due []heldReceipt
	for _, h := range a.state.Held {
		if at, ok := a.watchSent[h.Key]; h.Watch && !(ok && now.Before(at.Add(watchEvery))) {
			due = append(due, h)
		}
	}
	a.mu.Unlock()
	if len(due) == 0 || shifting {
		return
	}
	if st := a.cfg.Sessions.State(a.key); !st.Alive || st.Running {
		return
	}
	var gone, held []heldReceipt
	var lines []string
	for _, h := range due {
		line := h.Text
		if fresh != nil {
			l, ok := fresh(h.Key, h.Text)
			if !ok {
				gone = append(gone, h)
				continue
			}
			line = l
		}
		if len(held) < watchBatch {
			held, lines = append(held, h), append(lines, line)
		}
	}
	a.dropHeld(gone)
	if len(held) == 0 {
		return
	}
	// No snapshot, as a receipt: the lines name what the turn is about.
	if err := a.submit(SourceWatch, nil, watchBlock(lines), nil); err != nil {
		slog.Warn("planner: watched sessions' turn ends not sent", "err", err)
		return
	}
	a.mu.Lock()
	if a.watchSent == nil {
		a.watchSent = map[string]time.Time{}
	}
	for k, at := range a.watchSent {
		if !now.Before(at.Add(watchEvery)) {
			delete(a.watchSent, k)
		}
	}
	for _, h := range held {
		a.watchSent[h.Key] = now
	}
	a.mu.Unlock()
	a.dropHeld(held)
}

// watchBlock is the watch turn's message: one JSON line per session.
func watchBlock(lines []string) string {
	return "<naozhi-watch>\n" + strings.Join(lines, "\n") + "\n</naozhi-watch>"
}

// dropWatchLocked forgets the watch lines waiting: a stopped Planner keeps
// none, and a turn end told once it is back on would be stale. a.mu held.
func (a *Agent) dropWatchLocked() {
	a.state.Held = slices.DeleteFunc(a.state.Held, func(h heldReceipt) bool { return h.Watch })
}

// TellAlong keeps text for the next receipt, never starting a turn for it:
// what the Planner already has another way (a report its session also sent
// by SendMessage, D114), so a turn of its own would only repeat it. It is
// dropped while the Planner cannot take receipts, as a Tell then is.
func (a *Agent) TellAlong(text string) { a.tellAlong(text, false) }

// TellPatrolAlong is TellAlong for a line about a session dispatched to fix
// a patrol finding (TellPatrol): the receipt it rides on is the patrol's.
func (a *Agent) TellPatrolAlong(text string) { a.tellAlong(text, true) }

func (a *Agent) tellAlong(text string, patrol bool) {
	text = strings.TrimSpace(text)
	if text == "" || a.tellable() != nil {
		return
	}
	now := a.cfg.Now()
	a.mu.Lock()
	a.holdLocked(heldReceipt{Text: text, At: now, Patrol: patrol})
	a.mu.Unlock()
}

// holdLocked appends h to the lines waiting and saves them. a.mu held.
func (a *Agent) holdLocked(h heldReceipt) {
	a.state.Held = append(a.state.Held, h)
	if n := len(a.state.Held) - heldMax; n > 0 {
		a.state.Held = a.state.Held[n:]
	}
	a.saveLocked()
}

// pokeAt wakes the loop once d passes, for the watch lines waiting to go.
func (a *Agent) pokeAt(d time.Duration) {
	if a.cfg.Enabled {
		time.AfterFunc(d, a.poke)
	}
}

// tellable is why a receipt cannot be submitted now, nil when it can.
func (a *Agent) tellable() error {
	if !a.cfg.Enabled {
		return ErrOff
	}
	stopped := a.stopped()
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case stopped:
		return ErrStopped
	case a.turns == nil:
		return ErrNotReady
	}
	return nil
}

// withHeld is text after the lines waiting to ride on it, and the ones it
// took, oldest first, each with when it came, since it may go minutes
// after; an empty text takes none, the lines starting no turn of their own.
// The watch lines stay: in a receipt's turn they would be answered with
// blocks a watch turn may not run.
func (a *Agent) withHeld(text string) (string, []heldReceipt) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", nil
	}
	a.mu.Lock()
	held := slices.DeleteFunc(slices.Clone(a.state.Held), func(h heldReceipt) bool { return h.Watch })
	a.mu.Unlock()
	parts := make([]string, 0, len(held)+1)
	for _, h := range held {
		parts = append(parts, "（"+h.At.In(a.cfg.Now().Location()).Format("15:04")+"）"+h.Text)
	}
	return strings.Join(append(parts, text), "\n\n"), held
}

// dropHeld forgets the lines waiting that were sent, each once: the list
// may have taken more, or lost its oldest past heldMax, since they were
// read.
func (a *Agent) dropHeld(sent []heldReceipt) {
	if len(sent) == 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	kept := make([]heldReceipt, 0, len(a.state.Held))
	for _, h := range a.state.Held {
		if i := slices.IndexFunc(sent, h.same); i >= 0 {
			sent = slices.Delete(sent, i, i+1)
			continue
		}
		kept = append(kept, h)
	}
	a.state.Held = kept
	a.saveLocked()
}

// same reports whether h and o are the one line.
func (h heldReceipt) same(o heldReceipt) bool {
	return h.Text == o.Text && h.At.Equal(o.At) && h.Watch == o.Watch && h.Patrol == o.Patrol && h.Key == o.Key
}
