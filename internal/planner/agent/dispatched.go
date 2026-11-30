package agent

import (
	"slices"
	"time"
)

// Dispatched is a session the front Planner dispatched, as its next snapshot
// lists it: a dispatch that went through starts no turn of the front's (§15.24,
// D148), so this is how it learns the session's key and line.
type Dispatched struct {
	Key   string `json:"key"`
	Title string `json:"title"`
	// Front and FrontName are the line of work the session went on, "" for
	// none.
	Front     string    `json:"front,omitempty"`
	FrontName string    `json:"front_name,omitempty"`
	At        time.Time `json:"at"`
}

const (
	// dispatchedMax bounds the sessions waiting for a snapshot, the oldest
	// dropped past it; dispatchedAge drops one no message came to take.
	dispatchedMax = 10
	dispatchedAge = 48 * time.Hour
)

// RecordDispatched keeps d for the next snapshot a turn of this session runs
// with, which lists it once.
func (a *Agent) RecordDispatched(d Dispatched) {
	if d.Key == "" {
		return
	}
	if d.At.IsZero() {
		d.At = a.cfg.Now()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state.Dispatched = append(slices.DeleteFunc(a.state.Dispatched, func(o Dispatched) bool { return o.Key == d.Key }), d)
	if n := len(a.state.Dispatched) - dispatchedMax; n > 0 {
		a.state.Dispatched = a.state.Dispatched[n:]
	}
	a.saveLocked()
}

// pendingDispatched are the sessions waiting for a snapshot, the stale ones
// left out.
func (a *Agent) pendingDispatched() []Dispatched {
	now := a.cfg.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []Dispatched
	for _, d := range a.state.Dispatched {
		if now.Sub(d.At) < dispatchedAge {
			out = append(out, d)
		}
	}
	return out
}

// takeDispatched forgets the sessions a snapshot that ran listed.
func (a *Agent) takeDispatched(listed []Dispatched) {
	if len(listed) == 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	n := len(a.state.Dispatched)
	a.state.Dispatched = slices.DeleteFunc(a.state.Dispatched, func(d Dispatched) bool {
		return slices.ContainsFunc(listed, func(l Dispatched) bool { return l.Key == d.Key && l.At.Equal(d.At) }) ||
			a.cfg.Now().Sub(d.At) >= dispatchedAge
	})
	if len(a.state.Dispatched) != n {
		a.saveLocked()
	}
}
