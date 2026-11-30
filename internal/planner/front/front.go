// Package front keeps the Planner's ledger of the user's lines of work
// (工作线台账, docs/rfc/planner.md §15.17, D132): one entry per thing the user
// is driving — its state now, the next step, who it waits on, the sessions
// it was worked in and what was decided. The Planner writes it with front
// action blocks; the open ones ride in every snapshot, so what is in
// progress is the same answer each time it is asked, across changes of
// shift. The gateway puts the sessions it dispatches on their line itself
// (Attach, Ensure; §15.24 ①), and never reopens a line doing so; a line it
// made itself it also ends, once nothing is left of it (Idle, End).
//
// State is fronts.json in the Planner state root, written atomically and
// inside the Planner's read scope.
package front

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/naozhi/naozhi/internal/osutil"
	"github.com/naozhi/naozhi/internal/osutil/jsonfile"
	"github.com/naozhi/naozhi/internal/planner/journal"
	"github.com/naozhi/naozhi/internal/textutil"
)

// Version is the fronts.json format this build reads and writes.
const Version = 1

// Bounds.
const (
	// MaxOpen caps the open fronts: more than a person drives at once, and
	// what the snapshot can list.
	MaxOpen = 30
	// NameRunes, TextRunes and DecisionRunes cap a front's name, each of
	// its state / next / waiting, and one decision.
	NameRunes     = 40
	TextRunes     = 200
	DecisionRunes = 300
	// MaxSessions and MaxDecisions are what a front keeps, newest first. A
	// line is one conversation over the sessions it was worked in (§15.24
	// ①): one the line no longer keeps is out of that conversation, unless
	// its sidecar names the line.
	MaxSessions  = 30
	MaxDecisions = 20
	// sessionKeyRunes caps a session key named in a front.
	sessionKeyRunes = 200
	// closedRetention is how long a closed front is kept.
	closedRetention = 30 * 24 * time.Hour
	maxBytes        = 4 << 20
	// IdleEnd is how long a line the gateway made stays in progress with
	// nothing left of it and nothing happening on it (Idle): nobody else
	// closes a line nobody made, and the list of things in progress would
	// only grow.
	IdleEnd = 3 * 24 * time.Hour
)

// ByGateway is who ended a line the gateway made once nothing was left of
// it (End), as the journal says it (Change.By).
const ByGateway = "gateway"

// Decision is something the user decided on a front.
type Decision struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

// Front is one line of work.
type Front struct {
	// ID is the Planner's own slug for it, stable across updates.
	ID   string `json:"id"`
	Name string `json:"name"`
	// State is where it stands, Next the next step, Waiting who or what it
	// waits on; each may be empty.
	State   string `json:"state,omitempty"`
	Next    string `json:"next,omitempty"`
	Waiting string `json:"waiting,omitempty"`
	// Sessions are the keys of the sessions it was worked in, newest first.
	Sessions []string `json:"sessions,omitempty"`
	// Decisions are what the user decided on it, newest first.
	Decisions []Decision `json:"decisions,omitempty"`
	Created   time.Time  `json:"created"`
	Updated   time.Time  `json:"updated"`
	// Closed is when it was closed; zero while open.
	Closed time.Time `json:"closed,omitzero"`
	// Auto is a line the gateway made (Ensure) for a dispatch that named
	// none: the gateway's own to end once nothing is left of it (End). A
	// line the Planner or the user made is theirs to close, and is never
	// marked. The mark goes once the user takes the line for their own
	// (Apply): edits it on the page, or has it back after it was over.
	// Ended again three days on, their own act would be undone with
	// nothing said. The Planner writing to it leaves the mark.
	Auto bool `json:"auto,omitempty"`
}

// Open reports whether f is still in progress.
func (f Front) Open() bool { return f.Closed.IsZero() }

// Update is one change to a front. A nil State, Next or Waiting leaves the
// field; one pointing at "" clears it.
type Update struct {
	ID   string
	Name string
	// State, Next, Waiting: nil leaves, "" clears.
	State, Next, Waiting *string
	// Sessions are keys to put first in the front's sessions.
	Sessions []string
	// Decision is one more decision, "" for none.
	Decision string
	// Close closes the front; an update without it reopens a closed one.
	Close bool
	// By is who makes the change, for the journal: ByUser for the user's
	// own edit on the page, "" for the Planner's.
	By string
}

var idRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)

// Validate trims u and reports what is wrong with it, in the words the
// Planner's receipt uses.
func (u *Update) Validate() error {
	u.ID, u.Name, u.Decision = strings.TrimSpace(u.ID), strings.TrimSpace(u.Name), strings.TrimSpace(u.Decision)
	if !idRE.MatchString(u.ID) {
		return errors.New("front 的 id 只能用小写字母、数字、- 和 _，以字母或数字开头，不超过 40 个")
	}
	if utf8.RuneCountInString(u.Name) > NameRunes {
		return fmt.Errorf("name 超过 %d 字", NameRunes)
	}
	for name, p := range map[string]*string{"state": u.State, "next": u.Next, "waiting": u.Waiting} {
		if p == nil {
			continue
		}
		if *p = strings.TrimSpace(*p); utf8.RuneCountInString(*p) > TextRunes {
			return fmt.Errorf("%s 超过 %d 字", name, TextRunes)
		}
	}
	if utf8.RuneCountInString(u.Decision) > DecisionRunes {
		return fmt.Errorf("decision 超过 %d 字", DecisionRunes)
	}
	if len(u.Sessions) > MaxSessions {
		return fmt.Errorf("sessions 最多 %d 个", MaxSessions)
	}
	for i, k := range u.Sessions {
		if k = strings.TrimSpace(k); k == "" || utf8.RuneCountInString(k) > sessionKeyRunes {
			return errors.New("sessions 里有空的或太长的会话 key")
		}
		u.Sessions[i] = k
	}
	return nil
}

// file is fronts.json. Items came after the fronts and is left out when
// empty; the version stays, so a build from before them still reads the
// fronts (and drops the items on its next write) rather than taking the
// whole ledger for a newer build's and going read-only.
type file struct {
	V      int     `json:"v"`
	Fronts []Front `json:"fronts"`
	Items  []Item  `json:"items,omitempty"`
}

// Store is the ledger.
type Store struct {
	path string
	now  func() time.Time

	mu     sync.Mutex
	fronts []Front
	// items are the open items and the closed ones still kept (item.go).
	items []Item
	// readOnly keeps a file this build cannot read from being overwritten.
	readOnly bool
	// j is the Planner journal the writes are told to (journal.go); nil
	// tells none.
	j *journal.Journal
}

// New loads the ledger at path; "" keeps it in memory. now nil is time.Now.
func New(path string, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	s := &Store{path: path, now: now}
	if path == "" {
		return s
	}
	f, out, err := jsonfile.Load[file](path, jsonfile.Options{MaxBytes: maxBytes, Label: "planner fronts"})
	switch {
	case err != nil:
		slog.Warn("planner fronts unreadable; changes kept in memory only", "err", err)
		s.readOnly = true
	case out == jsonfile.Parsed && f.V > Version:
		slog.Warn("planner fronts written by a newer naozhi; not overwriting them", "version", f.V)
		s.readOnly = true
	case out == jsonfile.Parsed:
		s.fronts, s.items = f.Fronts, f.Items
	}
	return s
}

// ErrNoName is an update that would make a front with no name.
var ErrNoName = errors.New("新的工作线要有 name")

// ErrTooMany is a new front past MaxOpen.
var ErrTooMany = fmt.Errorf("进行中的工作线已有 %d 条，先关掉做完的", MaxOpen)

// Apply makes the change u (validated by its Validate) and returns the
// front as it now is. A front u.ID does not name yet is made, which needs a
// name.
func (s *Store) Apply(u Update) (Front, error) {
	now := s.now()
	var log changes
	defer log.write()
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.fronts, func(f Front) bool { return f.ID == u.ID })
	made := i < 0
	if made {
		if u.Name == "" {
			return Front{}, ErrNoName
		}
		if !u.Close && s.openLocked() >= MaxOpen {
			return Front{}, ErrTooMany
		}
		s.fronts = append(s.fronts, Front{ID: u.ID, Created: now})
		i = len(s.fronts) - 1
	}
	f := &s.fronts[i]
	if !u.Close && !f.Open() && s.openLocked() >= MaxOpen {
		return Front{}, ErrTooMany
	}
	was := *f
	if u.Name != "" {
		f.Name = u.Name
	}
	for _, p := range []struct {
		dst *string
		src *string
	}{{&f.State, u.State}, {&f.Next, u.Next}, {&f.Waiting, u.Waiting}} {
		if p.src != nil {
			*p.dst = *p.src
		}
	}
	if len(u.Sessions) > 0 {
		s.putSessionsLocked(f, u.Sessions)
	}
	if u.Decision != "" {
		f.Decisions = append([]Decision{{At: now, Text: u.Decision}}, f.Decisions...)
		f.Decisions = f.Decisions[:min(len(f.Decisions), MaxDecisions)]
	}
	f.Updated = now
	f.Closed = time.Time{}
	if u.Close {
		f.Closed = now
	}
	// A line that was over is only ever brought back on the user's word,
	// whoever wrote the block (the Planner's is refused in a turn the user
	// did not start).
	if u.By == ByUser || !was.Open() && f.Open() {
		f.Auto = false
	}
	out := *f
	s.saveLocked(now)
	if c, ok := applied(was, out, made, u); ok {
		s.noteLocked(&log, out.ID, c, now)
	}
	return out, nil
}

// putSessionsLocked puts keys first in f's sessions, the ones it had after
// them, and keeps MaxSessions: past it the oldest go.
func (s *Store) putSessionsLocked(f *Front, keys []string) {
	keys = slices.Clone(keys)
	for _, k := range f.Sessions {
		if !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	n := min(len(keys), MaxSessions)
	// What a session the line no longer keeps left under it stays under
	// it: Items finds an item's line by the sessions kept.
	for i := range s.items {
		if it := &s.items[i]; it.Open() && it.Front == "" && slices.Contains(keys[n:], it.Source) {
			it.Front = f.ID
		}
	}
	f.Sessions = keys[:n]
}

// ErrClosed is a session put on a line that is over.
var ErrClosed = errors.New("这条工作线已经结束")

// Attach puts session key first on line id, for the gateway (§15.24 ①): a
// session it dispatched under the line. Only an open line takes one
// (ErrClosed, ErrNoFront): unlike Apply it never reopens a line, so nothing
// the gateway does after the user ended a line brings it back. A key the
// line already holds stays where it is, and nothing is written.
func (s *Store) Attach(id, key string) (Front, error) {
	if key = strings.TrimSpace(key); key == "" || utf8.RuneCountInString(key) > sessionKeyRunes {
		return Front{}, errors.New("空的或太长的会话 key")
	}
	now := s.now()
	var log changes
	defer log.write()
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.fronts, func(f Front) bool { return f.ID == id })
	switch {
	case i < 0:
		return Front{}, ErrNoFront
	case !s.fronts[i].Open():
		return s.fronts[i], ErrClosed
	}
	f := &s.fronts[i]
	if slices.Contains(f.Sessions, key) {
		return *f, nil
	}
	s.putSessionsLocked(f, []string{key})
	f.Updated = now
	// Copied before the save: it drops the lines closed too long ago, and f
	// then points at another.
	out := *f
	s.saveLocked(now)
	s.noteLocked(&log, id, Change{Event: ChangeSession, Sessions: []string{key}}, now)
	return out, nil
}

// Ensure returns the open line named name, the one updated last when
// several are, or makes one with an ID of the store's own (made true): the
// line of a thing the user started that the Planner filed under none
// (§15.24 ①). A name past NameRunes is cut.
func (s *Store) Ensure(name string) (f Front, made bool, err error) {
	name = textutil.TruncateRunesNoEllipsis(strings.Join(strings.Fields(name), " "), NameRunes)
	if name == "" {
		return Front{}, false, ErrNoName
	}
	now := s.now()
	var log changes
	defer log.write()
	s.mu.Lock()
	defer s.mu.Unlock()
	found := -1
	for i, o := range s.fronts {
		if o.Open() && o.Name == name && (found < 0 || o.Updated.After(s.fronts[found].Updated)) {
			found = i
		}
	}
	if found >= 0 {
		return s.fronts[found], false, nil
	}
	if s.openLocked() >= MaxOpen {
		return Front{}, false, ErrTooMany
	}
	f = Front{ID: s.newIDLocked(), Name: name, Created: now, Updated: now, Auto: true}
	s.fronts = append(s.fronts, f)
	s.saveLocked(now)
	s.noteLocked(&log, f.ID, Change{Event: ChangeMade, Name: f.Name}, now)
	return f, true, nil
}

// Idle lists the open lines the gateway made (Auto) that nothing was
// written to after before, that wait on nobody and that no open item shows
// under: the ones the
// gateway may end, once their sessions are over as well, which the ledger
// does not know (task.Board.Over). The latest updated first.
func (s *Store) Idle(before time.Time) []Front {
	s.mu.Lock()
	defer s.mu.Unlock()
	busy := s.itemLinesLocked()
	var out []Front
	for _, f := range s.fronts {
		if s.idleLocked(f, before) && !busy[f.ID] {
			out = append(out, f)
		}
	}
	slices.SortFunc(out, func(a, b Front) int {
		return cmp.Or(b.Updated.Compare(a.Updated), cmp.Compare(a.ID, b.ID))
	})
	return out
}

// idleLocked reports whether f is an open line of the gateway's own that
// nothing was written to after before: not the line, and no item of it
// filed or closed. Striking a line's last item is the user at the line, not
// the end of it; a closed item is kept longer than IdleEnd, so its closing
// is still on record when the line is looked at. A line that says who it
// waits on is not idle however quiet: the one waited on may be someone
// outside, whose answer no session of the line will show.
func (s *Store) idleLocked(f Front, before time.Time) bool {
	if !f.Open() || !f.Auto || f.Waiting != "" || f.Updated.After(before) {
		return false
	}
	return !slices.ContainsFunc(s.items, func(it Item) bool {
		return (it.Front == f.ID || it.Source != "" && slices.Contains(f.Sessions, it.Source)) &&
			(it.Created.After(before) || it.Closed.After(before))
	})
}

// End closes line id for the gateway, when it still is as Idle listed it: a
// session put on it, an item filed under it or anything written to it since
// keeps it. It reports whether the line was closed. An ended line comes back
// as any closed one does, on the user's word only.
func (s *Store) End(id string, before time.Time) (Front, bool) {
	now := s.now()
	var log changes
	defer log.write()
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.fronts, func(f Front) bool { return f.ID == id })
	if i < 0 || !s.idleLocked(s.fronts[i], before) || s.itemLinesLocked()[id] {
		return Front{}, false
	}
	f := &s.fronts[i]
	f.Updated, f.Closed = now, now
	out := *f
	s.saveLocked(now)
	s.noteLocked(&log, id, Change{Event: ChangeClosed, By: ByGateway}, now)
	return out, true
}

// frontIDLen is the random part of an ID the store makes (Ensure): "f" and
// seven of [a-z0-9], inside what Validate takes of the Planner's own.
const frontIDLen = 7

func (s *Store) newIDLocked() string {
	for {
		b := make([]byte, frontIDLen)
		for i := range b {
			b[i] = itemIDAlphabet[rand.IntN(len(itemIDAlphabet))]
		}
		if id := "f" + string(b); !s.hasLocked(id) {
			return id
		}
	}
}

// ValidID reports whether id has the shape of a front's ID.
func ValidID(id string) bool { return idRE.MatchString(id) }

// AskSource is the inbox source (notify.Item.Source) of the Planner's
// question to the user about line id, an ask block naming it (§15.24, D151):
// by it a line has one such question a day, and the page and the line's
// activity know the question for the line's.
func AskSource(id string) string { return askSource + id }

const askSource = "ask:front:"

// AskLine is the line an inbox source is the question of (AskSource),
// false for any other source.
func AskLine(source string) (id string, ok bool) {
	id, ok = strings.CutPrefix(source, askSource)
	return id, ok && id != ""
}

// Has reports whether a front, open or closed, has the ID.
func (s *Store) Has(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hasLocked(id)
}

// Get returns the front id names, open or closed.
func (s *Store) Get(id string) (Front, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.fronts, func(f Front) bool { return f.ID == id })
	if i < 0 {
		return Front{}, false
	}
	return s.fronts[i], true
}

// ByKey returns the line whose sessions hold session key: an open one
// before one that is over, and of those the one updated last, as Items
// resolves an item's line. A line keeps its newest MaxSessions only: a
// dispatched session it no longer keeps is found by its sidecar's front
// instead, which a caller asking for a session's line reads first.
func (s *Store) ByKey(key string) (Front, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	before := func(a, b Front) bool {
		if a.Open() != b.Open() {
			return a.Open()
		}
		return a.Updated.After(b.Updated)
	}
	found := -1
	for i, f := range s.fronts {
		if slices.Contains(f.Sessions, key) && (found < 0 || before(f, s.fronts[found])) {
			found = i
		}
	}
	if found < 0 {
		return Front{}, false
	}
	return s.fronts[found], true
}

func (s *Store) openLocked() int {
	n := 0
	for _, f := range s.fronts {
		if f.Open() {
			n++
		}
	}
	return n
}

// Open lists the fronts in progress, the latest updated first.
func (s *Store) Open() []Front {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Front
	for _, f := range s.fronts {
		if f.Open() {
			out = append(out, f)
		}
	}
	slices.SortFunc(out, func(a, b Front) int {
		return cmp.Or(b.Updated.Compare(a.Updated), cmp.Compare(a.ID, b.ID))
	})
	return out
}

// saveLocked drops the fronts closed longer than closedRetention and the
// items closed longer than itemRetention, and writes the file.
func (s *Store) saveLocked(now time.Time) {
	s.fronts = slices.DeleteFunc(s.fronts, func(f Front) bool {
		return !f.Open() && now.Sub(f.Closed) > closedRetention
	})
	s.items = slices.DeleteFunc(s.items, func(it Item) bool {
		return !it.Open() && now.Sub(it.Closed) > itemRetention
	})
	if s.readOnly || s.path == "" {
		return
	}
	data, err := json.MarshalIndent(file{V: Version, Fronts: s.fronts, Items: s.items}, "", "  ")
	if err == nil {
		err = osutil.WriteFileAtomic(s.path, data, 0o600)
	}
	if err != nil {
		slog.Warn("planner fronts save failed", "err", err)
	}
}
