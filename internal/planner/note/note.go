// Package note derives the gateway's side notes on a session
// (docs/rfc/planner.md §15.3 ③): its health entering "waiting for you",
// "stalled" or "failed" and recovering, its "等你" items opening and closing,
// the Planner dispatching it, it reporting to the Planner, what custody
// did on it, what the Planner wrote on it for the user (its note blocks,
// §15.22 ②), and how far its background work got while its turn is over
// (§15.22 ④). The notes are
// shown in the session view only; they never reach the CLI and are not
// events of the session's own log.
//
// No file is kept here: health and inbox notes are read back from the
// Planner journal (the health and notify entries already written there), the
// dispatch from the session's sidecar file and the reports from planner:main's
// history, and the Planner's notes and the progress notes are journal entries
// of their own (kind=note), so a restart keeps them. Nothing here calls a
// model.
package note

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/naozhi/naozhi/internal/planner/journal"
)

// Window and Limit bound one List: the notes of the last Window, at most
// Limit of them, the newest kept.
const (
	Window = 7 * 24 * time.Hour
	Limit  = 100
)

// Kind is what a note is about. Values are wire-stable.
type Kind string

const (
	KindHealth   Kind = "health"   // a health transition
	KindInbox    Kind = "inbox"    // a "等你" item opened or closed
	KindDispatch Kind = "dispatch" // the Planner dispatched the session
	KindReport   Kind = "report"   // the session's message reached the Planner
	KindCustody  Kind = "custody"  // custody switched, sent, held back or stopped
	KindPlanner  Kind = "planner"  // the Planner's words to the user on the session
	KindProgress Kind = "progress" // how far the session's background work got
)

// Note is one side note on session Key. ID is stable across reads and
// unique within the session, the anchor a push opens to.
type Note struct {
	ID   string    `json:"id"`
	Key  string    `json:"key"`
	Time time.Time `json:"time"`
	Kind Kind      `json:"kind"`
	// Health notes: the states left and entered, the error class and the
	// gateway's evidence.
	From     string `json:"from,omitempty"`
	To       string `json:"to,omitempty"`
	ErrClass string `json:"error_class,omitempty"`
	Evidence string `json:"evidence,omitempty"`
	// Inbox notes: open or close, the item and its kind, who closed it and
	// its title. Custody notes: Event (on, off, sent, deferred, stopped),
	// Evidence the reason, By who switched it and N the count of a message
	// sent.
	Event    string `json:"event,omitempty"`
	Item     string `json:"item,omitempty"`
	ItemKind string `json:"item_kind,omitempty"`
	ClosedBy string `json:"closed_by,omitempty"`
	Title    string `json:"title,omitempty"`
	By       string `json:"by,omitempty"`
	N        int    `json:"n,omitempty"`
	// Planner notes: what the Planner tells the user, what it goes by, and
	// whether the user marked the note useless. Progress notes: Text the
	// progress, Run the stretch of background work it is of, whose latest
	// note stands for the earlier ones.
	Text    string `json:"text,omitempty"`
	Why     string `json:"why,omitempty"`
	Useless bool   `json:"useless,omitempty"`
	Run     string `json:"run,omitempty"`
}

// Health states a note is written for: entering one, or leaving one for a
// healthy state. The values are the health machine's.
var (
	noteStates    = []string{"waiting", "stalled", "failed"}
	healthyStates = []string{"active", "idle"}
)

// healthData and notifyData are the fields of the journal entries a note
// reads (internal/monitor/health, internal/notify).
type healthData struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Evidence string `json:"evidence"`
	ErrClass string `json:"error_class"`
	Systemic bool   `json:"systemic"`
}

type notifyData struct {
	Event    string `json:"event"`
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	ClosedBy string `json:"closed_by"`
}

// CustodyStopped is the Event of custody stopping at a limit.
const CustodyStopped = "stopped"

// CustodyData is a custody journal entry's data (planner/custody writes it).
type CustodyData struct {
	Event  string `json:"event"`
	Reason string `json:"reason,omitempty"`
	By     string `json:"by,omitempty"`
	N      int    `json:"n,omitempty"`
}

// FromEntry is the note a journal entry makes, if any.
func FromEntry(e journal.Entry) (Note, bool) {
	if e.Unit == "" {
		return Note{}, false
	}
	n := Note{Key: e.Unit, Time: e.TS}
	switch e.Kind {
	case journal.KindHealth:
		n.Kind = KindHealth
		var d healthData
		if json.Unmarshal(e.Data, &d) != nil || d.Systemic {
			return Note{}, false
		}
		entered := slices.Contains(noteStates, d.To)
		recovered := slices.Contains(noteStates, d.From) && slices.Contains(healthyStates, d.To)
		if !entered && !recovered {
			return Note{}, false
		}
		n.ID = fmt.Sprintf("h%d", e.TS.UnixNano())
		n.From, n.To, n.ErrClass, n.Evidence = d.From, d.To, d.ErrClass, d.Evidence
	case journal.KindNotify:
		var d notifyData
		if json.Unmarshal(e.Data, &d) != nil || d.ID == "" || d.Event != "open" && d.Event != "close" {
			return Note{}, false
		}
		n.Kind, n.ID = KindInbox, d.Event+"-"+d.ID
		n.Event, n.Item, n.ItemKind, n.ClosedBy = d.Event, d.ID, d.Kind, d.ClosedBy
	case journal.KindCustody:
		var d CustodyData
		if json.Unmarshal(e.Data, &d) != nil || d.Event == "" {
			return Note{}, false
		}
		n.Kind, n.ID = KindCustody, fmt.Sprintf("c%d", e.TS.UnixNano())
		n.Event, n.Evidence, n.By, n.N = d.Event, d.Reason, d.By, d.N
	case journal.KindNote:
		// Only a writing is a note; the user's "没用" marks one (List).
		d, ok := plannerData(e)
		switch {
		case ok && d.Event == EventWrite:
			n.Kind, n.ID, n.Text, n.Why = KindPlanner, d.ID, d.Text, d.Why
		case ok && d.Event == EventProgress:
			n.Kind, n.ID, n.Text, n.Run = KindProgress, d.ID, d.Text, d.Run
		default:
			return Note{}, false
		}
	default:
		return Note{}, false
	}
	return n, true
}

// Config wires a Notes. Every field may be nil: that source adds nothing.
type Config struct {
	Journal *journal.Journal
	// Item returns an inbox item's title; ok is false once the inbox no
	// longer keeps it.
	Item func(id string) (title string, ok bool)
	// Dispatched returns when the Planner dispatched key; zero when it did
	// not.
	Dispatched func(key string) time.Time
	// Reports returns when key's messages reached the Planner.
	Reports func(key string) []time.Time
	// PausedUntil is when the pause of pushes and custody ends
	// (notify.Notifier.PausedUntil), zero when not paused: the Planner's
	// notes are not written meanwhile.
	PausedUntil func() time.Time
	// Tell sends the Planner the receipt of a note the user marked useless.
	Tell func(text string) error
	// Name is a session's name as the receipt shows it beside its key.
	Name func(key string) string
	// Now is the wall clock; nil is time.Now.
	Now func() time.Time
}

// Notes lists a session's side notes and pushes the new ones, and keeps the
// ones the Planner writes (Write, Useless). Safe for concurrent use.
type Notes struct {
	cfg  Config
	push atomic.Pointer[func(Note)]
	// mu makes the Planner's notes count and write in one step (Write,
	// Useless): two at once would both pass a limit with one place left.
	// It also guards stretches.
	mu sync.Mutex
	// stretches are the sessions Progress follows, by key; nil until its
	// first call reads the journal.
	stretches map[string]*stretch
}

// New returns a Notes over cfg; it pushes once SetPush binds an exit.
func New(cfg Config) *Notes {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	n := &Notes{cfg: cfg}
	if cfg.Journal != nil {
		cfg.Journal.Observe(n.observe)
	}
	return n
}

// SetPush binds the exit new journal notes go to (the dashboard hub). fn
// runs on the journal writer's goroutine and must not block.
func (n *Notes) SetPush(fn func(Note)) { n.push.Store(&fn) }

func (n *Notes) observe(e journal.Entry) {
	fn := n.push.Load()
	if fn == nil {
		return
	}
	if nt, ok := FromEntry(e); ok {
		(*fn)(n.fill(nt))
	}
}

// fill adds an inbox note's title.
func (n *Notes) fill(nt Note) Note {
	if nt.Kind != KindInbox || n.cfg.Item == nil {
		return nt
	}
	if title, ok := n.cfg.Item(nt.Item); ok {
		nt.Title = title
	}
	return nt
}

// List returns key's notes of the Window before now, oldest first, at most
// Limit of them.
func (n *Notes) List(key string, now time.Time) []Note {
	since := now.Add(-Window)
	var out []Note
	if n.cfg.Journal != nil {
		entries, err := n.cfg.Journal.Read(since, now.Add(time.Minute))
		if err != nil {
			slog.Warn("session notes: journal read", "key", key, "err", err)
		}
		useless := map[string]bool{}
		// latest is a stretch's latest progress note: the earlier ones are
		// left out, so a long run does not push the other notes past Limit.
		latest := map[string]string{}
		for _, e := range entries {
			if e.Unit != key {
				continue
			}
			if d, ok := plannerData(e); ok && d.Event == EventUseless {
				useless[d.ID] = true
			}
			if nt, ok := FromEntry(e); ok {
				if nt.Kind == KindProgress {
					latest[nt.Run] = nt.ID
				}
				out = append(out, n.fill(nt))
			}
		}
		out = slices.DeleteFunc(out, func(nt Note) bool { return nt.Kind == KindProgress && latest[nt.Run] != nt.ID })
		for i := range out {
			out[i].Useless = out[i].Kind == KindPlanner && useless[out[i].ID]
		}
	}
	if n.cfg.Dispatched != nil {
		if at := n.cfg.Dispatched(key); !at.IsZero() && !at.Before(since) {
			out = append(out, Note{ID: "dispatch", Key: key, Time: at, Kind: KindDispatch})
		}
	}
	if n.cfg.Reports != nil {
		for _, at := range n.cfg.Reports(key) {
			if !at.Before(since) {
				out = append(out, Note{ID: fmt.Sprintf("r%d", at.UnixNano()), Key: key, Time: at, Kind: KindReport})
			}
		}
	}
	slices.SortStableFunc(out, func(a, b Note) int { return a.Time.Compare(b.Time) })
	if len(out) > Limit {
		out = out[len(out)-Limit:]
	}
	return out
}

// Planners returns the Planner's notes (KindPlanner) on the sessions keys,
// written from since on (no earlier than the Window before now), oldest
// first: what the Planner told the user on the sessions of one line of
// work, in one read of the journal where List would take one per session
// (docs/rfc/planner.md §15.24 ②). The marks of the notes the user found
// useless are read up to now whatever since is.
func (n *Notes) Planners(keys []string, since, now time.Time) []Note {
	if n.cfg.Journal == nil || len(keys) == 0 {
		return nil
	}
	if floor := now.Add(-Window); since.Before(floor) {
		since = floor
	}
	entries, err := n.cfg.Journal.Read(since, now.Add(time.Minute))
	if err != nil {
		slog.Warn("session notes: journal read", "keys", len(keys), "err", err)
	}
	var out []Note
	useless := map[string]bool{}
	for _, e := range entries {
		if !slices.Contains(keys, e.Unit) {
			continue
		}
		if d, ok := plannerData(e); ok && d.Event == EventUseless {
			useless[e.Unit+"\x00"+d.ID] = true
		}
		if nt, ok := FromEntry(e); ok && nt.Kind == KindPlanner {
			out = append(out, nt)
		}
	}
	for i := range out {
		out[i].Useless = useless[out[i].Key+"\x00"+out[i].ID]
	}
	slices.SortStableFunc(out, func(a, b Note) int { return a.Time.Compare(b.Time) })
	return out
}
