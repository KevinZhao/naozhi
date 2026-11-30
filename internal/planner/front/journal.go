package front

import (
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/naozhi/naozhi/internal/planner/journal"
	"github.com/naozhi/naozhi/internal/textutil"
)

// journal.go — what the ledger tells the Planner journal (docs/rfc/planner.md
// §15.24 第 2 期): one kind=front entry per write that changed something of a
// line, and one for what the user said to a line that the gateway handed to
// the Planner. The line's 活动 tab reads them back (planner/note Activity),
// and its conversation the words handed over; fronts.json keeps only how the
// ledger stands now.

// Events of a Change. Values are wire-stable: the journal keeps them.
const (
	// ChangeMade is a line made, ChangeUpdate one whose name, state, next
	// step, wait, decisions or sessions changed, ChangeClosed one ended and
	// ChangeReopened one that was over written again.
	ChangeMade     = "made"
	ChangeUpdate   = "update"
	ChangeClosed   = "closed"
	ChangeReopened = "reopened"
	// ChangeSession is a session the gateway put on the line (Attach).
	ChangeSession = "session"
	// ChangeItem is an open item filed under the line, ChangeItemDone one
	// closed.
	ChangeItem     = "item"
	ChangeItemDone = "item_done"
	// ChangeHanded is what the user said to the line when none of its
	// sessions could take it: handed to the Planner (Handed).
	ChangeHanded = "handed"
)

// HandedRunes caps the user's words a ChangeHanded keeps: what a session's
// record keeps of a message.
const HandedRunes = 2000

// Change is a kind=front journal entry's data, about the line its unit
// names (Unit).
type Change struct {
	Event string `json:"event"`
	// Name is the line's name where the write gave it one: made, renamed.
	Name string `json:"name,omitempty"`
	// State, Next and Waiting are the fields the write changed, as they now
	// are ("" for one cleared); nil for one left as it was.
	State   *string `json:"state,omitempty"`
	Next    *string `json:"next,omitempty"`
	Waiting *string `json:"waiting,omitempty"`
	// Decision is the decision the write recorded.
	Decision string `json:"decision,omitempty"`
	// Sessions are the keys the write put on the line.
	Sessions []string `json:"sessions,omitempty"`
	// Item is the ID of the open item filed or closed, Text its sentence;
	// for ChangeHanded Text is what the user said.
	Item string `json:"item,omitempty"`
	Text string `json:"text,omitempty"`
	// By is who: ByUser for the user's own edit of a line (the Planner's
	// goes unsaid), ByGateway for a line of its own the gateway ended, an
	// item's From when filed, who closed it when closed.
	By string `json:"by,omitempty"`
}

const unitPrefix = "front:"

// Unit is the journal unit of line id's entries.
func Unit(id string) string { return unitPrefix + id }

// ChangeOf reads a kind=front journal entry: the line it is about and what
// changed.
func ChangeOf(e journal.Entry) (id string, c Change, ok bool) {
	id, ok = strings.CutPrefix(e.Unit, unitPrefix)
	if !ok || e.Kind != journal.KindFront || json.Unmarshal(e.Data, &c) != nil || c.Event == "" {
		return "", Change{}, false
	}
	return id, c, true
}

// SetJournal has the ledger's writes journaled in j from now on; nil (the
// default) journals none. Called once, as the gateway is wired.
func (s *Store) SetJournal(j *journal.Journal) {
	s.mu.Lock()
	s.j = j
	s.mu.Unlock()
}

// changes are the journal entries one write of the ledger makes. They are
// collected under the store's lock and appended once it is released: an
// observer of the journal may read the ledger.
type changes struct {
	j    *journal.Journal
	list []journal.Entry
}

// noteLocked adds c about line to log; with no journal, or no line to tell
// it of, nothing.
func (s *Store) noteLocked(log *changes, line string, c Change, now time.Time) {
	if s.j == nil || line == "" {
		return
	}
	data, err := json.Marshal(c)
	if err != nil {
		return
	}
	log.j = s.j
	log.list = append(log.list, journal.Entry{TS: now, Kind: journal.KindFront, Unit: Unit(line), Data: data})
}

// write appends what was collected. Deferred before the store's lock is
// taken, so it runs after the unlock.
func (l *changes) write() {
	for _, e := range l.list {
		if err := l.j.Append(e); err != nil {
			slog.Warn("planner fronts: change not journaled", "unit", e.Unit, "err", err)
		}
	}
}

// applied is what Apply changed of a line, was before it and now after;
// false for a write that left it as it was (the Planner often writes a line
// again as it stands).
func applied(was, now Front, made bool, u Update) (Change, bool) {
	c := Change{Event: ChangeUpdate, Decision: u.Decision, By: u.By}
	switch {
	case made:
		c.Event = ChangeMade
	case !now.Open() && was.Open():
		c.Event = ChangeClosed
	case now.Open() && !was.Open():
		c.Event = ChangeReopened
	}
	if made || now.Name != was.Name {
		c.Name = now.Name
	}
	for _, p := range []struct {
		dst      **string
		was, now string
	}{{&c.State, was.State, now.State}, {&c.Next, was.Next, now.Next}, {&c.Waiting, was.Waiting, now.Waiting}} {
		if p.now != p.was {
			*p.dst = &p.now
		}
	}
	for _, k := range now.Sessions {
		if !slices.Contains(was.Sessions, k) {
			c.Sessions = append(c.Sessions, k)
		}
	}
	same := c.Event == ChangeUpdate && c.Name == "" && c.State == nil && c.Next == nil && c.Waiting == nil &&
		c.Decision == "" && len(c.Sessions) == 0
	return c, !same
}

// lineLocked is the line an item's filing or closing is told under: the one
// it was filed under, open or over (a line that ended still has its
// activity read), else the open line whose sessions hold its source (where
// Items shows it), "" for none.
func (s *Store) lineLocked(it Item) string {
	if it.Front != "" && s.hasLocked(it.Front) {
		return it.Front
	}
	found := -1
	for i, f := range s.fronts {
		if f.Open() && it.Source != "" && slices.Contains(f.Sessions, it.Source) && (found < 0 || f.Updated.After(s.fronts[found].Updated)) {
			found = i
		}
	}
	if found < 0 {
		return ""
	}
	return s.fronts[found].ID
}

// noteItemLocked adds an item filed (ChangeItem) or closed (ChangeItemDone)
// to log, under the line it shows under.
func (s *Store) noteItemLocked(log *changes, event string, it Item, now time.Time) {
	by := string(it.From)
	if event == ChangeItemDone {
		by = it.ClosedBy
	}
	s.noteLocked(log, s.lineLocked(it), Change{Event: event, Item: it.ID, Text: it.Text, By: by}, now)
}

// Handed journals what the user said to line id that none of its sessions
// could take, as the gateway hands it to the Planner: the line's
// conversation shows it from then on, whatever page reads it. An open line
// is written to by it (Updated): the user speaking to a line is the line
// moving, and no session of it holds the words for the gateway to see it by
// (End), while the Planner may answer without a block.
func (s *Store) Handed(id, text string) {
	text = textutil.TruncateRunes(strings.TrimSpace(text), HandedRunes)
	now := s.now()
	var log changes
	s.mu.Lock()
	if i := slices.IndexFunc(s.fronts, func(f Front) bool { return f.ID == id }); i >= 0 && s.fronts[i].Open() {
		s.fronts[i].Updated = now
		s.saveLocked(now)
	}
	s.noteLocked(&log, id, Change{Event: ChangeHanded, Text: text}, now)
	s.mu.Unlock()
	log.write()
}
