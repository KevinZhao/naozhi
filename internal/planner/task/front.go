package task

import (
	"cmp"
	"slices"
	"time"

	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/promise"
	"github.com/naozhi/naozhi/internal/planner/sidecar"
	"github.com/naozhi/naozhi/internal/sessionkey"
)

// Status is what a session of a line of work is doing, the one word the
// page says of it (docs/rfc/planner.md §15.24 ②). It is read off the
// session's row of the 任务 list, never judged apart from it. Values are
// wire-stable.
type Status string

const (
	StatusWaiting Status = "waiting" // 等你: it waits on the user's reply
	StatusNew     Status = "new"     // 新结果: a result the user has not looked at
	StatusRunning Status = "running" // 在跑: a turn or background work goes on
	StatusIdle    Status = "idle"    // 空闲
)

// status is row t's Status. 等你 leads and a new result comes before 在跑,
// the order the page says a line's one word in.
func status(t Task) Status {
	switch {
	case t.State == Waiting:
		return StatusWaiting
	case t.New:
		return StatusNew
	case t.Live != nil && (t.Live.Running || t.Live.Background != nil):
		return StatusRunning
	}
	return StatusIdle
}

// FrontSession is one session of a line of work (docs/rfc/planner.md
// §15.24 ①): what the page lists under the line, and what the gateway picks
// from when the user speaks to the line.
type FrontSession struct {
	Key string `json:"key"`
	// Title is how the user reads it: the title it was dispatched with, a
	// session the user opened by its name; "" when nothing is known of it.
	Title string `json:"title,omitempty"`
	// Live says the session is in the router: a message reaches it, its
	// process resumed first if it has none.
	Live bool `json:"live,omitempty"`
	// Reopen says it is put away with what resuming it needs on record
	// (planner/reap): reopened, it takes a message again. A session neither
	// live nor to be reopened is gone; its record may still be read.
	Reopen bool `json:"reopen,omitempty"`
	// LastActive is when it was last active: the router's word while it is
	// live, else the latest its sidecar knows of (its last turn end, report
	// or result). Zero when nothing is known of it.
	LastActive time.Time `json:"last_active,omitzero"`
	// Status is what it is doing; a session the 任务 list has no row of
	// (one of another node, one long gone) is idle. "" where it was not
	// asked for (FrontReach).
	Status Status `json:"status"`
	// Task is its state in the 任务 list (doing, waiting, failed, done), ""
	// with no row there.
	Task State `json:"task,omitempty"`
	// Finding is the patrol finding it was dispatched to fix, "" for none:
	// such a session is on no line and lists under the patrol's.
	Finding string `json:"finding,omitempty"`
	// ResultAt is when it last had a result for the user (Task.ResultAt):
	// what a Status of new is as of. Zero with no row, and where Status was
	// not asked for. Not for the page, which shows the status alone.
	ResultAt time.Time `json:"-"`
}

// sessionsView is one read of what the sessions of the lines are made of:
// the sidecars by key and, when what the sessions are doing is asked for,
// the 任务 list's session rows by key, the archived ones too.
type sessionsView struct {
	metas map[string]sidecar.Meta
	// rows is nil in a view that only asks which sessions a message
	// reaches: reading them asks every session of the router what it is
	// doing, too much for a read made every few seconds.
	rows map[string]Task
	now  time.Time
}

func (b *Board) view(doing bool) sessionsView {
	v := sessionsView{metas: map[string]sidecar.Meta{}, now: b.cfg.Now()}
	if b.cfg.Sessions != nil {
		for _, m := range b.cfg.Sessions.List() {
			v.metas[m.Key] = m
		}
	}
	if doing {
		v.rows = map[string]Task{}
		for _, t := range b.sessionRows(v.now) {
			v.rows[t.ID] = t
		}
	}
	return v
}

// session is key as a session of a line. Its title is the one it was
// dispatched with, else what the 任务 list calls a session the user opened:
// its name, or once put away the start of its last prompt.
func (b *Board) session(v sessionsView, key string) FrontSession {
	m := v.metas[key]
	s := FrontSession{Key: key, Title: m.Title, Finding: m.Finding}
	if b.cfg.LastActive != nil {
		s.LastActive, s.Live = b.cfg.LastActive(key)
	}
	if !s.Live {
		s.Reopen = m.Reap != nil && m.Reap.SessionID != ""
		s.LastActive = lastKnown(m)
	}
	if v.rows != nil {
		s.Status = StatusIdle
		if t, listed := v.rows[key]; listed {
			s.Status, s.Task, s.ResultAt = status(t), t.State, t.ResultAt
		}
	}
	if s.Title == "" && !s.Live && m.Reap != nil {
		s.Title = firstLine(m.Reap.LastPrompt)
	}
	// A name falls back on the key, which is no title.
	if s.Title == "" {
		if n := b.name(key); n != key {
			s.Title = n
		}
	}
	return s
}

// members lists the sessions of line f, the most recently active first.
func (b *Board) members(v sessionsView, f front.Front) []FrontSession {
	keys := slices.Clone(f.Sessions)
	for k, m := range v.metas {
		if m.Front == f.ID && !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	out := make([]FrontSession, 0, len(keys))
	for _, k := range keys {
		out = append(out, b.session(v, k))
	}
	slices.SortStableFunc(out, func(a, b FrontSession) int {
		return cmp.Or(b.LastActive.Compare(a.LastActive), cmp.Compare(a.Key, b.Key))
	})
	return out
}

// FrontSessions lists the sessions of line f, the most recently active
// first: the ones the line keeps (front.Front.Sessions, which the Planner's
// front blocks and the gateway's dispatches write, the newest 30) together
// with the ones dispatched under it (sidecar.Meta.Front, which outlives the
// line's own list), each once. A key the line names that is no session of
// this node (a remote node's, one long gone) is listed as gone.
//
// It lives here, not in planner/front, because the ledger is a leaf that
// knows neither the sidecars nor the router; the Board already reads both.
func (b *Board) FrontSessions(f front.Front) []FrontSession {
	return b.members(b.view(true), f)
}

// FrontReach is FrontSessions with nothing read of what the sessions are
// doing (Status and Task empty): which of them a message reaches, when each
// was last active and its title. What picks the session the user's words go
// to, and what looks for news of the line every few seconds, ask no more.
func (b *Board) FrontReach(f front.Front) []FrontSession {
	return b.members(b.view(false), f)
}

// Fronts lists the sessions of each of lines by the line's ID
// (FrontSessions), and loose, the sessions the 任务 list shows — dispatched
// or opened by the user, not archived — that are on none of them, in the
// list's order. Pass the lines in progress: a session of a line that is
// over is loose, so one still at work stays in sight.
func (b *Board) Fronts(lines []front.Front) (members map[string][]FrontSession, loose []FrontSession) {
	v := b.view(true)
	members = make(map[string][]FrontSession, len(lines))
	on := map[string]bool{}
	for _, f := range lines {
		ms := b.members(v, f)
		members[f.ID] = ms
		for _, s := range ms {
			on[s.Key] = true
		}
	}
	rows := make([]Task, 0, len(v.rows))
	for _, t := range v.rows {
		if !on[t.ID] && !left(t, v.now) {
			rows = append(rows, t)
		}
	}
	slices.SortStableFunc(rows, compare)
	loose = make([]FrontSession, 0, len(rows))
	for _, t := range rows {
		loose = append(loose, b.session(v, t.ID))
	}
	return members, loose
}

// Todos lists the promises listed under each of lines by the line's ID
// (docs/rfc/planner.md §15.24: the user's to-dos, and what the Planner took
// on, that belong to a line of work), as the 任务 list rows them and in its
// order — what is yet to be done before what is done — the archived ones
// left out. Pass the lines in progress: a promise under a line that is over,
// or that the ledger no longer has, is under none of them, and the 任务
// list's own readers show it with the promises on no line.
func (b *Board) Todos(lines []front.Front) map[string][]Task {
	now := b.cfg.Now()
	on := make(map[string]bool, len(lines))
	for _, f := range lines {
		on[f.ID] = true
	}
	var rows []Task
	for _, t := range b.promiseRows(now) {
		if on[t.Front] && !left(t, now) {
			rows = append(rows, t)
		}
	}
	slices.SortStableFunc(rows, compare)
	out := map[string][]Task{}
	for _, t := range rows {
		out[t.Front] = append(out[t.Front], t)
	}
	return out
}

// todoLines are the lines a promise listed under them moved on after
// before: it was registered or closed since, or is open with its due time
// since or yet to come. Ticking a line's last to-do off is the user at the
// line, as striking its last item is (front.Store.Idle). An open one that
// only sits there is not: the to-dos a meeting left are seldom ticked, and
// one of them would keep a line of the gateway's making in progress for
// good; its line ended, it is listed with the promises on no line.
func (b *Board) todoLines(before time.Time) map[string]bool {
	out := map[string]bool{}
	if b.cfg.Promises == nil {
		return out
	}
	open, closed := b.cfg.Promises.List(1 << 30)
	for _, p := range append(open, closed...) {
		if p.Front == "" {
			continue
		}
		if p.Created.After(before) || p.ClosedAt.After(before) || p.State == promise.StateOpen && p.Due.After(before) {
			out[p.Front] = true
		}
	}
	return out
}

// Over lists those of lines whose sessions are all over for the user and
// quiet since since: every session of the line that the 任务 list knows of
// has left the list — a dispatched one done and its result looked at, one
// the user opened done or long idle (left) — none was active after since,
// and none still has a turn or background work going: a session marked
// done leaves the list whatever it left running, and a line with work
// still going is not over. A session the list has no row of (gone, another
// node's, one the gateway neither dispatched nor observes) holds a line
// only by its last activity. What the gateway ends a line it made by
// (front.Store.End): the ledger knows nothing of the sessions. With no
// sidecars none is known to be over, and no line is.
func (b *Board) Over(lines []front.Front, since time.Time) []front.Front {
	if b.cfg.Sessions == nil || len(lines) == 0 {
		return nil
	}
	v := b.view(true)
	var out []front.Front
	for _, f := range lines {
		if !slices.ContainsFunc(b.members(v, f), func(s FrontSession) bool {
			t, listed := v.rows[s.Key]
			return s.LastActive.After(since) || s.Status == StatusRunning || listed && !left(t, v.now)
		}) {
			out = append(out, f)
		}
	}
	return out
}

// Lines is the ledger as EndIdle reads and ends the lines the gateway made
// (front.Store).
type Lines interface {
	Idle(before time.Time) []front.Front
	End(id string, before time.Time) (front.Front, bool)
}

// EndIdle ends the lines of work the gateway made that nothing is left of
// (§15.24: a dispatch that named no line got one of the gateway's making,
// and nobody else closes it): no open item under it, nobody it says it
// waits on, every session of it over for the user (Over), and nothing
// written to it, done in its sessions nor moved among the promises listed
// under it (todoLines) for front.IdleEnd. A rule with no model in it; a
// line the Planner or the user made is never ended here. It returns the
// lines ended.
func (b *Board) EndIdle(l Lines) []front.Front {
	before := b.cfg.Now().Add(-front.IdleEnd)
	held := b.todoLines(before)
	var out []front.Front
	for _, f := range b.Over(l.Idle(before), before) {
		if held[f.ID] {
			continue
		}
		// Asked again as it is ended: a session may have been dispatched
		// under it since the list was read.
		if f, ok := l.End(f.ID, before); ok {
			out = append(out, f)
		}
	}
	return out
}

// Reach is each of keys as FrontReach lists a line's session, in the order
// given: whether a message reaches it, or would once it is reopened.
func (b *Board) Reach(keys []string) []FrontSession {
	v := b.view(false)
	out := make([]FrontSession, 0, len(keys))
	for _, k := range keys {
		out = append(out, b.session(v, k))
	}
	return out
}

// IsSession reports whether key is a session of this node the user may
// speak to through the Planner page: one the Planner dispatched, or one the
// user opened that the gateway observes (also when it was put away from
// 你开的).
func (b *Board) IsSession(key string) bool {
	if b.cfg.Sessions == nil {
		return false
	}
	if sessionkey.IsTaskKey(key) {
		m, ok := b.cfg.Sessions.Get(key)
		return ok && m.Purpose == sidecar.PurposeTask
	}
	return b.yoursKey(key)
}

// SpokenWhy is the reason a done task the user speaks to again is 进行中
// with.
const SpokenWhy = "你接着对它说了话"

// Spoken is the user speaking to session key again (§15.24 ②): one marked
// done is in progress again, as theirs. A session that is not marked done
// is left as it is.
func (b *Board) Spoken(key string) error {
	if b.cfg.Sessions == nil {
		return nil
	}
	if m, ok := b.cfg.Sessions.Get(key); !ok || m.Mark == nil || State(m.Mark.State) != Done {
		return nil
	}
	return b.Set(key, Doing, ByUser, SpokenWhy)
}

// lastKnown is the latest activity m records of a session no longer in the
// router. When it was put away is not activity (it idled for hours before),
// and counts only when nothing else is known: a session put away an hour
// ago must not pass for more recent than a live one active since.
func lastKnown(m sidecar.Meta) time.Time {
	at := m.ResultAt
	if m.Turn != nil && m.Turn.Ended.After(at) {
		at = m.Turn.Ended
	}
	if m.Report != nil && m.Report.At.After(at) {
		at = m.Report.At
	}
	if at.IsZero() && m.Reap != nil {
		at = m.Reap.At
	}
	if at.IsZero() {
		at = m.Created
	}
	return at
}
