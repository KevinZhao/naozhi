// Package notify is the "等你" inbox and the push pipeline in front of it
// (docs/rfc/planner.md §3.8, §10.1, §15.1). Gateway rules open items from
// the health state machine, the critical-loop heartbeats and the disk of the
// state root; an item is pushed to the dashboard and the macOS notification
// centre by its level, a daily cap, quiet hours and the user's pause, and
// whatever is not pushed stays in the inbox. Nothing here calls a model.
//
// State lives in the Planner state root: inbox.json (the items), notify.json
// (the pause and today's push count) and the run marker that tells the next
// start whether this one exited cleanly.
package notify

import (
	"cmp"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand/v2"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/naozhi/naozhi/internal/datadir"
	"github.com/naozhi/naozhi/internal/monitor/beat"
	"github.com/naozhi/naozhi/internal/monitor/wake"
	"github.com/naozhi/naozhi/internal/osutil"
	"github.com/naozhi/naozhi/internal/osutil/jsonfile"
	"github.com/naozhi/naozhi/internal/planner/journal"
	"github.com/naozhi/naozhi/internal/webpush"
)

// Version is the inbox.json / notify.json format this build reads and writes.
const Version = 1

// Kind is what an item asks of the user. Values are wire-stable.
type Kind string

const (
	KindQuestion Kind = "question" // 提问
	KindError    Kind = "error"    // 错误
	KindNotice   Kind = "notice"   // 通知
	// KindDecision (决定) carries a Decision the user answers with one of its
	// actions; its handler applies the answer.
	KindDecision Kind = "decision"
)

// WaitsOnUser reports whether items of kind k count as "等你" (§10.1:
// decisions and questions; P2 adds reviews).
func (k Kind) WaitsOnUser() bool { return k == KindDecision || k == KindQuestion }

// Actionable reports whether items of kind k wait on the user to act: the
// "等你" ones and errors (§15.7 S1).
func (k Kind) Actionable() bool { return k.WaitsOnUser() || k == KindError }

// Level is how an item may be pushed.
type Level string

const (
	// LevelUrgent is pushed at once, past the daily cap and quiet hours.
	LevelUrgent Level = "urgent"
	// LevelTimely is pushed at once within the daily cap, outside quiet hours.
	LevelTimely Level = "timely"
)

// State is an item's lifecycle.
type State string

const (
	StateOpen   State = "open"
	StateClosed State = "closed"
)

// Closer is who closed an item.
type Closer string

const (
	ClosedByUser Closer = "user" // 你
	ClosedByAuto Closer = "auto" // 自动: the condition that opened it cleared
)

// Action is an answer to a decision item.
type Action string

// Item is one inbox entry.
type Item struct {
	ID    string `json:"id"`
	Kind  Kind   `json:"kind"`
	Level Level  `json:"level"`
	// Unit is the session key or unit ID the item is about ("" for the
	// gateway itself); WS its workspace ID.
	Unit  string `json:"unit,omitempty"`
	WS    string `json:"ws,omitempty"`
	Title string `json:"title"`
	// Why says why it reached the user: state and names, never tool output.
	Why string `json:"why"`
	// Link is a web page the item is about (the mail, the Slack message), ""
	// for none.
	Link    string    `json:"link,omitempty"`
	Created time.Time `json:"created"`
	State   State     `json:"state"`
	// ClosedBy and ClosedAt are set once the item is closed.
	ClosedBy Closer    `json:"closed_by,omitempty"`
	ClosedAt time.Time `json:"closed_at,omitzero"`
	// ClosedWhy says why a question closed without an answer, as "等你"
	// shows it (Expire): what it asked was settled elsewhere.
	ClosedWhy string `json:"closed_why,omitempty"`
	// Quiet marks a question that closed without an answer with nothing
	// to tell the user of it (Settle): "等你" does not go on showing it as
	// expired; whatever else lists the item still says why it closed.
	Quiet bool `json:"quiet,omitempty"`
	// Task is the session a question is about besides its Unit (an ask
	// naming a task, whose answer goes there too): once that session's
	// matter is settled the question expires.
	Task string `json:"task,omitempty"`
	// Source names the condition that opened the item; at most one item per
	// source is open.
	Source string `json:"source"`
	// AutoClose items close themselves when their condition clears; the
	// others only the user closes.
	AutoClose bool `json:"auto_close,omitempty"`
	// Uncapped timely items skip the daily cap: a promise's reminder is not
	// squeezed by the interruption budget (§3.6). Quiet hours and the pause
	// still hold one, and PushPending carries it to the first check that
	// lets it out.
	Uncapped    bool      `json:"uncapped,omitempty"`
	PushPending bool      `json:"push_pending,omitempty"`
	Decision    *Decision `json:"decision,omitempty"`
}

// Decision is what a decision item asks: Payload is its handler's own
// description of the proposal, Actions the answers offered, More those the
// card keeps behind "⋯": taken as any other, only not put forward.
type Decision struct {
	Handler string          `json:"handler"`
	Payload json.RawMessage `json:"payload,omitempty"`
	Actions []Action        `json:"actions"`
	More    []Action        `json:"more,omitempty"`
	// Answer is the action the user chose, once closed by one.
	Answer Action `json:"answer,omitempty"`
}

// DecisionFunc applies the user's answer to a decision item. An error leaves
// the item open.
type DecisionFunc func(it Item, a Action) error

// Errors the inbox API returns.
var (
	ErrNotFound   = errors.New("notify: no such item")
	ErrClosed     = errors.New("notify: item already closed")
	ErrNoDecision = errors.New("notify: not a decision item, or the action is not offered")
	ErrNoHandler  = errors.New("notify: no handler for this decision")
	// ErrPending: another answer to the decision is being applied.
	ErrPending = errors.New("notify: decision is being applied")
	// ErrExpired: the item closed without an answer, what it asked settled
	// elsewhere (Expired carries why).
	ErrExpired = errors.New("notify: item expired")
)

// Expired is an item that no longer waits on an answer: a DecisionFunc
// returns it to have Decide close the item as expired, the answer not
// applied, and Decide returns it for an item so closed. Quiet closes it as
// Settle does. It matches ErrExpired and ErrClosed.
type Expired struct {
	Why   string
	Quiet bool
}

func (e Expired) Error() string { return "notify: item expired: " + e.Why }

// Is lets callers that only know an answer came too late match ErrClosed.
func (e Expired) Is(target error) bool { return target == ErrExpired || target == ErrClosed }

// Refused is an answer a DecisionFunc did not apply for a reason the user
// can act on (Why, in words for them): the item stays open for another
// answer, and the inbox API passes Why on instead of a bare failure.
type Refused struct{ Why string }

func (e Refused) Error() string { return "notify: answer not applied: " + e.Why }

// Retention for closed items: they are kept this long, at most keepClosed
// of them, so the inbox file stays small.
const (
	closedRetention = 7 * 24 * time.Hour
	keepClosed      = 200
)

// maxBytes caps inbox.json and notify.json reads.
const maxBytes = 4 << 20

// Push is one notification as it leaves for an exit.
type Push struct {
	ID    string
	Kind  Kind
	Level Level
	Title string
	Body  string
	// Unit is the session to open when the notification is clicked.
	Unit string
}

// Counts are the open items: Open all of them, Badge those that wait on the
// user to act (Kind.Actionable), the one count the rail badge, the 会话
// sidebar's bar and the phone's bottom bar show (§15.7 S1).
type Counts struct {
	Open  int `json:"open"`
	Badge int `json:"badge"`
}

// Browser is the dashboard exit: the WebSocket hub.
type Browser interface {
	// Notify asks open dashboards to show p if they are in the background.
	Notify(p Push)
	// InboxCount reports the open counts after a change.
	InboxCount(c Counts)
}

// Config wires a Notifier. A zero Config keeps everything in memory and
// pushes nowhere but the browser exit.
type Config struct {
	Clock wake.Clock
	// Layout is the session store's layout: inbox.json, notify.json and the
	// run marker live in its Planner root. The zero Layout keeps the inbox in
	// memory and skips the marker and the disk check.
	Layout  datadir.Layout
	Journal *journal.Journal
	Beats   *beat.Registry
	// Name returns a unit's display name ("" falls back to the unit ID).
	Name func(unit string) string
	// Link is the dashboard URL system notifications carry.
	Link string
	// System is the operating-system exit; nil uses the macOS notification
	// centre on darwin and nothing elsewhere.
	System func(title, body string) error
	// Isolated keeps pushes on the instance's own dashboard: no system
	// notification and no Web Push. A test instance started from a copy of
	// the real state (its run marker and subscriptions included) would
	// otherwise tell the user their naozhi crashed.
	Isolated bool
	// DiskFree returns the free fraction of the Planner root's volume; nil
	// uses statfs.
	DiskFree func() (float64, error)
	// Start is what this start found; a version other than the one the
	// last start recorded is announced once Run starts (upgradeItem).
	Start Start
	// Midway is when this machine's Midway session expires (midway.Expiry),
	// zero for none; nil skips the check.
	Midway func() time.Time
	// CatchUp reports whether a cron unit's failed run will be run again
	// once the cause is over (cron.Scheduler.CatchUpOwed); nil for none.
	CatchUp func(unit string) bool
}

// Notifier owns the inbox and the push pipeline. Safe for concurrent use;
// Run's goroutine evaluates the sources.
type Notifier struct {
	cfg    Config
	health Health
	// covers is custody's claim on a failure (SetCustody).
	covers func(healthUnit) bool
	events chan healthEvent
	// crashed is set when the previous run left its marker behind.
	crashed bool
	// upgraded is the upgrade this start made, added once Run starts.
	upgraded *Item

	browser atomic.Pointer[Browser]
	webPush atomic.Pointer[func(webpush.Message)]
	// badge mirrors countsLocked().Badge for deliver, which may run because
	// something is stuck holding mu (WatchPeer).
	badge atomic.Int64
	// pausedUntil mirrors pushState.PausedUntil (Unix nanoseconds, 0 when
	// not paused) for the peer watchdog, which must not wait on mu.
	pausedUntil atomic.Int64
	peerAlarmed atomic.Bool

	mu        sync.Mutex
	items     []Item
	st        pushState
	readOnly  bool // inbox.json is on disk but unusable: do not overwrite it
	deciders  map[string]DecisionFunc
	deciding  map[string]bool      // decision items whose answer is being applied
	condSince map[string]time.Time // Run goroutine: when a level-triggered condition began
	// staleLoops (Run goroutine) are the loops the last check found stale.
	staleLoops []string
	// viewers are each session's viewers (dashboard connections), by when
	// they last reported it.
	viewers map[string]map[string]time.Time
}

// pushState is notify.json.
type pushState struct {
	V           int       `json:"v"`
	PausedUntil time.Time `json:"paused_until,omitzero"`
	// Day (local YYYY-MM-DD) and Pushed count today's timely pushes.
	Day    string `json:"day,omitempty"`
	Pushed int    `json:"pushed,omitempty"`
	// Build is the version of the last start.
	Build string `json:"build,omitempty"`
}

type inboxFile struct {
	V     int    `json:"v"`
	Items []Item `json:"items"`
}

// New loads the inbox and push state and replaces the run marker,
// remembering whether the previous run left one (an abnormal exit, pushed
// once Run starts).
func New(cfg Config) *Notifier {
	if cfg.Clock == nil {
		cfg.Clock = wake.SystemClock()
	}
	if cfg.Isolated {
		cfg.System = nil
	} else if cfg.System == nil {
		cfg.System = systemExit()
	}
	lay := cfg.Layout
	if root := lay.PlannerRoot(); cfg.DiskFree == nil && root != "" {
		cfg.DiskFree = func() (float64, error) { return diskFree(root) }
	}
	n := &Notifier{
		cfg:       cfg,
		events:    make(chan healthEvent, 256),
		deciders:  map[string]DecisionFunc{},
		deciding:  map[string]bool{},
		condSince: map[string]time.Time{},
		viewers:   map[string]map[string]time.Time{},
	}
	if lay.Root() == "" {
		return n
	}
	f, out, err := jsonfile.Load[inboxFile](lay.PlannerInboxPath(), jsonfile.Options{MaxBytes: maxBytes, Label: "planner inbox"})
	switch {
	case err != nil:
		slog.Warn("planner inbox unreadable; changes kept in memory only", "err", err)
		n.readOnly = true
	case out == jsonfile.Parsed && f.V > Version:
		slog.Warn("planner inbox written by a newer naozhi; not overwriting it", "version", f.V)
		n.readOnly = true
	case out == jsonfile.Parsed:
		n.items = f.Items
		n.seedDismissed()
		n.badge.Store(int64(n.countsLocked().Badge))
	}
	if st, out, err := jsonfile.Load[pushState](lay.PlannerPushStatePath(), jsonfile.Options{MaxBytes: maxBytes, Label: "push state"}); err == nil && out == jsonfile.Parsed && st.V <= Version {
		n.st = st
		n.pausedUntil.Store(unixNano(st.PausedUntil))
	}
	// A dev build is no release: it neither records nor announces one.
	if v := cfg.Start.Version; v != "" && v != "dev" && v != n.st.Build {
		n.upgraded = upgradeItem(n.st.Build, cfg.Start)
		n.st.Build = v
		n.saveStateLocked()
	}
	marker := lay.PlannerRunMarkerPath()
	if _, err := os.Lstat(marker); err == nil {
		n.crashed = true
	}
	if err := osutil.WriteFileAtomic(marker, []byte(cfg.Clock.Now().Format(time.RFC3339)+"\n"), 0o600); err != nil {
		slog.Warn("planner run marker not written", "err", err)
	}
	return n
}

func unixNano(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

// Close removes the run marker: the run is stopping normally. Call it as
// graceful shutdown starts, so a teardown the service manager cuts short
// still reads as a clean exit; only a run that never got there is a crash.
func (n *Notifier) Close() {
	if p := n.cfg.Layout.PlannerRunMarkerPath(); p != "" {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			slog.Warn("planner run marker not removed", "err", err)
		}
	}
}

// SetBrowser binds the dashboard exit.
func (n *Notifier) SetBrowser(b Browser) { n.browser.Store(&b) }

// SetWebPush binds the exit to subscribed browsers (webpush.Service.Push),
// which must not block. An isolated instance leaves it unbound.
func (n *Notifier) SetWebPush(push func(webpush.Message)) {
	if !n.cfg.Isolated {
		n.webPush.Store(&push)
	}
}

// HandleDecisions registers fn for decision items whose Decision.Handler is
// handler.
func (n *Notifier) HandleDecisions(handler string, fn DecisionFunc) {
	n.mu.Lock()
	n.deciders[handler] = fn
	n.mu.Unlock()
}

// List returns the open items, newest first, and up to limit closed ones,
// most recently closed first.
func (n *Notifier) List(limit int) (open, closed []Item) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, it := range n.items {
		if it.State == StateOpen {
			open = append(open, it)
		} else {
			closed = append(closed, it)
		}
	}
	slices.SortFunc(open, func(a, b Item) int { return b.Created.Compare(a.Created) })
	slices.SortFunc(closed, func(a, b Item) int { return b.ClosedAt.Compare(a.ClosedAt) })
	if len(closed) > limit {
		closed = closed[:limit]
	}
	return open, closed
}

// Item returns the item id, open or still kept closed.
func (n *Notifier) Item(id string) (Item, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if i := n.indexLocked(id); i >= 0 {
		return n.items[i], true
	}
	return Item{}, false
}

// Sourced returns the items source opened that are open or still kept
// closed, the oldest first.
func (n *Notifier) Sourced(source string) []Item {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []Item
	for _, it := range n.items {
		if it.Source == source {
			out = append(out, it)
		}
	}
	slices.SortStableFunc(out, func(a, b Item) int { return a.Created.Compare(b.Created) })
	return out
}

// Counts returns the open counts the inbox_count frame carries.
func (n *Notifier) Counts() Counts {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.countsLocked()
}

// Add opens it unless an item with its Source is already open, filling in
// ID, Created and State, and pushes it by its level. It returns the open
// item for the source and whether this call opened it.
func (n *Notifier) Add(it Item) (Item, bool) {
	n.mu.Lock()
	it, opened, fx := n.addLocked(it)
	n.mu.Unlock()
	n.apply(fx)
	return it, opened
}

// AddDaily is Add for something the user hears about once a day: when an
// item with its Source was opened today (local), open or closed since, it
// returns that one and opens none.
func (n *Notifier) AddDaily(it Item) (Item, bool) {
	n.mu.Lock()
	now := n.cfg.Clock.Now()
	day := now.Format(time.DateOnly)
	for i := len(n.items) - 1; i >= 0; i-- {
		if o := n.items[i]; o.Source == it.Source && o.Created.In(now.Location()).Format(time.DateOnly) == day {
			n.mu.Unlock()
			return o, false
		}
	}
	it, opened, fx := n.addLocked(it)
	n.mu.Unlock()
	n.apply(fx)
	return it, opened
}

// DismissSource closes source's open item for the user, if there is one:
// what it reminded of was settled elsewhere.
func (n *Notifier) DismissSource(source string) { n.CloseSource(source, ClosedByUser) }

// CloseSource closes source's open item, if there is one, as closed by by:
// ClosedByAuto when the condition that opened it cleared without the user.
func (n *Notifier) CloseSource(source string, by Closer) {
	n.mu.Lock()
	i := slices.IndexFunc(n.items, func(it Item) bool { return it.State == StateOpen && it.Source == source })
	if i < 0 || n.deciding[n.items[i].ID] {
		n.mu.Unlock()
		return
	}
	fx := n.changedLocked(n.closeLocked(i, by, ""))
	n.mu.Unlock()
	n.apply(fx)
}

// Retitle sets the title of source's open item, if there is one, without
// pushing it again: the same question asked anew.
func (n *Notifier) Retitle(source, title string) {
	n.mu.Lock()
	i := slices.IndexFunc(n.items, func(it Item) bool { return it.State == StateOpen && it.Source == source })
	if i < 0 || n.items[i].Title == title {
		n.mu.Unlock()
		return
	}
	n.items[i].Title = title
	fx := n.changedLocked()
	n.mu.Unlock()
	n.apply(fx)
}

// Dismiss closes an open item for the user.
func (n *Notifier) Dismiss(id string) error {
	n.mu.Lock()
	i := n.indexLocked(id)
	switch {
	case i < 0:
		n.mu.Unlock()
		return ErrNotFound
	case n.items[i].State != StateOpen:
		n.mu.Unlock()
		return ErrClosed
	case n.deciding[id]:
		n.mu.Unlock()
		return ErrPending
	}
	fx := n.changedLocked(n.closeLocked(i, ClosedByUser, ""))
	n.mu.Unlock()
	n.apply(fx)
	return nil
}

// Decide answers a decision item with a and closes it once its handler
// applied the answer. The handler runs outside the inbox lock; the first
// answer wins: while it is being applied, another answer or a Dismiss gets
// ErrPending, and once it is, ErrClosed. A handler error leaves the item
// open for another answer.
func (n *Notifier) Decide(id string, a Action) error {
	n.mu.Lock()
	i := n.indexLocked(id)
	if i < 0 {
		n.mu.Unlock()
		return ErrNotFound
	}
	it := n.items[i]
	switch {
	case it.State != StateOpen && it.ClosedWhy != "":
		n.mu.Unlock()
		return Expired{Why: it.ClosedWhy, Quiet: it.Quiet}
	case it.State != StateOpen:
		n.mu.Unlock()
		return ErrClosed
	case n.deciding[id]:
		n.mu.Unlock()
		return ErrPending
	case it.Decision == nil || !slices.Contains(it.Decision.Actions, a) && !slices.Contains(it.Decision.More, a):
		n.mu.Unlock()
		return ErrNoDecision
	}
	fn := n.deciders[it.Decision.Handler]
	if fn == nil {
		n.mu.Unlock()
		return ErrNoHandler
	}
	n.deciding[id] = true
	n.mu.Unlock()
	if err := n.applyDecision(fn, it, a); err != nil {
		var exp Expired
		if errors.As(err, &exp) {
			// Closed here: while the decider runs the item is marked as
			// being decided, which Expire leaves alone.
			if xerr := n.expire(id, exp.Why, exp.Quiet); xerr != nil && !errors.Is(xerr, ErrClosed) {
				return xerr
			}
			return exp
		}
		return err
	}
	n.mu.Lock()
	delete(n.deciding, id)
	if i = n.indexLocked(id); i < 0 || n.items[i].State != StateOpen {
		n.mu.Unlock()
		return ErrClosed
	}
	fx := n.changedLocked(n.closeLocked(i, ClosedByUser, a))
	n.mu.Unlock()
	n.apply(fx)
	return nil
}

// applyDecision runs fn. When it fails or panics the item is no longer
// marked as being decided; on success Decide clears the mark as it closes
// the item, so no other answer starts in between.
func (n *Notifier) applyDecision(fn DecisionFunc, it Item, a Action) (err error) {
	ok := false
	defer func() {
		if !ok {
			n.mu.Lock()
			delete(n.deciding, it.ID)
			n.mu.Unlock()
		}
	}()
	err = fn(it, a)
	ok = err == nil
	return err
}

// Expire closes an open item that no longer waits on an answer, recording
// why ("你已在会话里处理"): it is closed by the gateway, and an answer that
// comes after gets Expired. An item whose answer is being applied is left
// to that answer (ErrPending).
func (n *Notifier) Expire(id, why string) error { return n.expire(id, why, false) }

// Settle is Expire for a question there is nothing to tell the user of once
// it closed — they said what they wanted where it was asked, or ended the
// matter it was about, or another question took its place: the item is
// closed Quiet.
func (n *Notifier) Settle(id, why string) error { return n.expire(id, why, true) }

func (n *Notifier) expire(id, why string, quiet bool) error {
	n.mu.Lock()
	i := n.indexLocked(id)
	switch {
	case i < 0:
		n.mu.Unlock()
		return ErrNotFound
	case n.items[i].State != StateOpen:
		n.mu.Unlock()
		return ErrClosed
	case n.deciding[id]:
		n.mu.Unlock()
		return ErrPending
	}
	n.items[i].ClosedWhy, n.items[i].Quiet = why, quiet
	line := n.closeLocked(i, ClosedByAuto, "")
	line.data.Reason = why
	fx := n.changedLocked(line)
	n.mu.Unlock()
	n.apply(fx)
	return nil
}

// PausedUntil returns when the push pause ends; zero when not paused.
func (n *Notifier) PausedUntil() time.Time {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.cfg.Clock.Now().Before(n.st.PausedUntil) {
		return time.Time{}
	}
	return n.st.PausedUntil
}

// Pause holds every push until until (a zero or past until resumes); held
// items stay in the inbox.
func (n *Notifier) Pause(until time.Time) {
	n.mu.Lock()
	if !until.After(n.cfg.Clock.Now()) {
		until = time.Time{}
	}
	n.st.PausedUntil = until
	n.pausedUntil.Store(unixNano(until))
	n.saveStateLocked()
	n.mu.Unlock()
	n.record("", notifyData{Event: "pause", Until: until})
}

// MaxPause bounds a pause.
const MaxPause = 7 * 24 * time.Hour

// ErrPauseFor answers a pause length ParsePause cannot read.
var ErrPauseFor = errors.New(`"for" must be "today" or a duration up to 168h`)

// ParsePause is when a pause asked for as length ("today" until local
// midnight, else a Go duration up to MaxPause) ends, from now.
func ParsePause(length string, now time.Time) (time.Time, error) {
	if length == "today" {
		return EndOfToday(now), nil
	}
	d, err := time.ParseDuration(length)
	if err != nil || d <= 0 || d > MaxPause {
		return time.Time{}, ErrPauseFor
	}
	return now.Add(d), nil
}

// EndOfToday is the "today" pause's end: the next local midnight after now.
func EndOfToday(now time.Time) time.Time {
	y, m, d := now.Date()
	return time.Date(y, m, d+1, 0, 0, 0, 0, now.Location())
}

// effects are the outputs of an inbox change, applied outside mu.
type effects struct {
	journal []journalLine
	pushes  []Push
	counts  *Counts // after the change; nil when unchanged
}

func (fx *effects) merge(o effects) {
	fx.journal = append(fx.journal, o.journal...)
	fx.pushes = append(fx.pushes, o.pushes...)
	if o.counts != nil {
		fx.counts = o.counts
	}
}

type journalLine struct {
	unit, ws string
	data     notifyData
}

// notifyData is a notify journal entry's data.
type notifyData struct {
	Event    string    `json:"event"` // open | close | push | held | pause | alarm
	ID       string    `json:"id,omitempty"`
	Kind     Kind      `json:"kind,omitempty"`
	Level    Level     `json:"level,omitempty"`
	Source   string    `json:"source,omitempty"`
	ClosedBy Closer    `json:"closed_by,omitempty"`
	Answer   Action    `json:"answer,omitempty"`
	Reason   string    `json:"reason,omitempty"` // why a push was held, or an item expired
	Until    time.Time `json:"until,omitzero"`
}

func (n *Notifier) addLocked(it Item) (Item, bool, effects) {
	for _, o := range n.items {
		if o.State == StateOpen && o.Source == it.Source {
			return o, false, effects{}
		}
	}
	now := n.cfg.Clock.Now()
	it.ID = newID()
	it.Created, it.State, it.ClosedBy, it.ClosedAt, it.ClosedWhy, it.Quiet = now, StateOpen, "", time.Time{}, "", false
	it.Level = cmp.Or(it.Level, LevelTimely)
	ok, reason := n.admitLocked(it.Level, it.Uncapped, now)
	it.PushPending = !ok && it.Uncapped
	n.items = append(n.items, it)
	fx := n.changedLocked(journalLine{it.Unit, it.WS, notifyData{Event: "open", ID: it.ID, Kind: it.Kind, Level: it.Level, Source: it.Source}})
	if ok {
		fx.pushes = append(fx.pushes, n.pushFor(it))
		fx.journal = append(fx.journal, journalLine{it.Unit, it.WS, notifyData{Event: "push", ID: it.ID, Level: it.Level}})
	} else {
		fx.journal = append(fx.journal, journalLine{it.Unit, it.WS, notifyData{Event: "held", ID: it.ID, Level: it.Level, Reason: reason}})
	}
	return it, true, fx
}

// releaseLocked pushes the held uncapped items that the quiet hours and the
// pause no longer hold.
func (n *Notifier) releaseLocked(now time.Time) effects {
	var fx effects
	for i := range n.items {
		it := &n.items[i]
		if it.State != StateOpen || !it.PushPending {
			continue
		}
		if ok, _ := n.admitLocked(it.Level, true, now); !ok {
			continue
		}
		it.PushPending = false
		fx.pushes = append(fx.pushes, n.pushFor(*it))
		fx.journal = append(fx.journal, journalLine{it.Unit, it.WS, notifyData{Event: "push", ID: it.ID, Level: it.Level}})
	}
	if len(fx.pushes) > 0 {
		n.saveLocked(now)
	}
	return fx
}

// closeLocked closes n.items[i] without saving: saving prunes closed items
// and so moves the ones after i. The caller saves through changedLocked once
// it is done with indexes.
func (n *Notifier) closeLocked(i int, by Closer, answer Action) journalLine {
	it := &n.items[i]
	it.State, it.ClosedBy, it.ClosedAt = StateClosed, by, n.cfg.Clock.Now()
	if answer != "" {
		// A new Decision, the old one left as it was: the items List, Item
		// and Sourced handed out share it, and their callers read them (an
		// HTTP answer being encoded) without the lock.
		d := *it.Decision
		d.Answer = answer
		it.Decision = &d
	}
	return journalLine{it.Unit, it.WS, notifyData{Event: "close", ID: it.ID, Kind: it.Kind, Source: it.Source, ClosedBy: by, Answer: answer}}
}

// changedLocked saves the inbox after a change and returns its effects: the
// journal lines and the new counts.
func (n *Notifier) changedLocked(lines ...journalLine) effects {
	n.saveLocked(n.cfg.Clock.Now())
	c := n.countsLocked()
	return effects{journal: lines, counts: &c}
}

func (n *Notifier) indexLocked(id string) int {
	return slices.IndexFunc(n.items, func(it Item) bool { return it.ID == id })
}

func (n *Notifier) openLocked() int { return n.countsLocked().Open }

func (n *Notifier) countsLocked() Counts {
	var c Counts
	for _, it := range n.items {
		if it.State != StateOpen {
			continue
		}
		c.Open++
		if it.Kind.Actionable() {
			c.Badge++
		}
	}
	return c
}

// saveLocked drops closed items past retention, then the earliest created
// ones beyond keepClosed, and writes inbox.json.
func (n *Notifier) saveLocked(now time.Time) {
	n.items = slices.DeleteFunc(n.items, func(it Item) bool {
		return it.State == StateClosed && now.Sub(it.ClosedAt) > closedRetention
	})
	excess := len(n.items) - n.openLocked() - keepClosed
	n.items = slices.DeleteFunc(n.items, func(it Item) bool {
		if it.State == StateClosed && excess > 0 {
			excess--
			return true
		}
		return false
	})
	n.badge.Store(int64(n.countsLocked().Badge))
	path := n.cfg.Layout.PlannerInboxPath()
	if n.readOnly || path == "" {
		return
	}
	if err := jsonfile.Save(path, inboxFile{V: Version, Items: n.items}); err != nil {
		slog.Warn("planner inbox save failed", "err", err)
	}
}

func (n *Notifier) saveStateLocked() {
	path := n.cfg.Layout.PlannerPushStatePath()
	if path == "" {
		return
	}
	n.st.V = Version
	data, err := json.Marshal(n.st)
	if err == nil {
		err = osutil.WriteFileAtomic(path, data, 0o600)
	}
	if err != nil {
		slog.Warn("push state save failed", "err", err)
	}
}

// apply runs fx's journal writes, count report and pushes.
func (n *Notifier) apply(fx effects) {
	for _, l := range fx.journal {
		n.recordIn(l.ws, l.unit, l.data)
	}
	b := n.browser.Load()
	if fx.counts != nil && b != nil {
		(*b).InboxCount(*fx.counts)
	}
	for _, p := range fx.pushes {
		n.deliver(p)
	}
}

func (n *Notifier) record(unit string, d notifyData) { n.recordIn("", unit, d) }

// recordIn writes a notify journal entry about unit in workspace ws.
func (n *Notifier) recordIn(ws, unit string, d notifyData) {
	if n.cfg.Journal == nil {
		return
	}
	data, err := json.Marshal(d)
	if err == nil {
		err = n.cfg.Journal.Append(journal.Entry{TS: n.cfg.Clock.Now(), Kind: journal.KindNotify, WS: ws, Unit: unit, Data: data})
	}
	if err != nil {
		slog.Warn("notify: journal append failed", "event", d.Event, "err", err)
	}
}

const idAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"

func newID() string {
	b := []byte("in_")
	for range 10 {
		b = append(b, idAlphabet[rand.IntN(len(idAlphabet))])
	}
	return string(b)
}
