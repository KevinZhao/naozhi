package task

import (
	"cmp"
	"slices"
	"time"

	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/sidecar"
)

// FrontSession is one session of a line of work (docs/rfc/planner.md
// §15.24 ①): what the page lists under the line, and what the gateway picks
// from when the user speaks to the line.
type FrontSession struct {
	Key string `json:"key"`
	// Title is the title the session was dispatched with, "" when its
	// sidecar has none (most sessions the user opened).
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
	keys := slices.Clone(f.Sessions)
	metas := map[string]sidecar.Meta{}
	if b.cfg.Sessions != nil {
		for _, m := range b.cfg.Sessions.List() {
			metas[m.Key] = m
			if m.Front == f.ID && !slices.Contains(keys, m.Key) {
				keys = append(keys, m.Key)
			}
		}
	}
	out := make([]FrontSession, 0, len(keys))
	for _, k := range keys {
		m := metas[k]
		s := FrontSession{Key: k, Title: m.Title}
		if b.cfg.LastActive != nil {
			s.LastActive, s.Live = b.cfg.LastActive(k)
		}
		if !s.Live {
			s.Reopen = m.Reap != nil && m.Reap.SessionID != ""
			s.LastActive = lastKnown(m)
		}
		out = append(out, s)
	}
	slices.SortStableFunc(out, func(a, b FrontSession) int {
		return cmp.Or(b.LastActive.Compare(a.LastActive), cmp.Compare(a.Key, b.Key))
	})
	return out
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
