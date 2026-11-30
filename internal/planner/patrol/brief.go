package patrol

import (
	"cmp"
	"log/slog"
	"slices"
	"time"
)

// ciFresh is how old a pull request's checks may be for the brief to say
// them: three rounds.
const ciFresh = 3 * Interval

// Report is what the morning brief says of the patrol (§15.23 ⑤).
type Report struct {
	// PRs are the pull requests ready and waiting on the user.
	PRs []ReadyPR
	// New are the findings first found in the brief's window that are
	// still to be settled, but for the listed ones.
	New []NewFinding
	// Listed are the findings that wait on the user's say under 其他 · 巡查
	// (StateListed), the newest first: what the week's first brief sums up,
	// leading with what the week brought.
	Listed []NewFinding
	// Stopped are the kinds the gateway stopped reporting that no brief
	// has said yet.
	Stopped []StoppedKind
}

// ReadyPR is a finding's pull request that waits on the user.
type ReadyPR struct {
	// Title is the finding's, URL the pull request's, CI its checks as
	// last looked at ("" before the first look, and when that was more
	// than ciFresh ago), Workspace the workspace's name, Ref the finding's
	// ref.
	Title, URL, CI, Workspace, Ref string
	// Fresh says it became ready in the brief's window.
	Fresh bool
}

// NewFinding is a finding as the brief names it.
type NewFinding struct {
	Title, Kind, Workspace string
}

// StoppedKind is a kind no longer reported: Adopted of the last Of findings
// of it the user settled were taken.
type StoppedKind struct {
	Kind        string
	Adopted, Of int
}

// Brief is the patrol's part of a morning brief whose window starts at
// since, read off the records as they stand: the brief makes no gh call.
func (p *Patrol) Brief(since time.Time) Report {
	var rep Report
	if p == nil || p.cfg.Dir == "" {
		return rep
	}
	type found struct {
		NewFinding
		first time.Time
	}
	var fresh, listed []found
	now := p.cfg.Now()
	for _, st := range p.deepStates() {
		name := p.name(st.Workspace)
		for _, r := range st.Findings {
			switch {
			case r.State == StatePR:
				// Checks looked at long ago (the rounds paused, gh failing)
				// are not said as if they were now.
				ci := r.CI
				if now.Sub(r.Looked) > ciFresh {
					ci = ""
				}
				rep.PRs = append(rep.PRs, ReadyPR{Title: r.Title, URL: r.PR, CI: ci, Workspace: name, Ref: Ref(st.Workspace, r.ID), Fresh: !r.Ready.Before(since)})
			case r.State == StateListed:
				listed = append(listed, found{NewFinding{Title: r.Title, Kind: r.Kind, Workspace: name}, r.First})
			case !r.First.Before(since) && (unsettled(r.State) || r.State == StateDispatched) && !r.Pending:
				fresh = append(fresh, found{NewFinding{Title: r.Title, Kind: r.Kind, Workspace: name}, r.First})
			}
		}
	}
	oldest := func(a, b found) int { return a.first.Compare(b.first) }
	slices.SortStableFunc(fresh, oldest)
	for _, f := range fresh {
		rep.New = append(rep.New, f.NewFinding)
	}
	slices.SortStableFunc(listed, func(a, b found) int { return b.first.Compare(a.first) })
	for _, f := range listed {
		rep.Listed = append(rep.Listed, f.NewFinding)
	}
	p.deepMu.Lock()
	d, err := p.loadDeclined()
	p.deepMu.Unlock()
	if err != nil {
		return rep
	}
	for _, k := range d.Kinds {
		if k.By == declinedByAuto && !k.Briefed {
			rep.Stopped = append(rep.Stopped, StoppedKind{Kind: k.Kind, Adopted: k.Adopted, Of: cmp.Or(k.Of, adoptionWindow)})
		}
	}
	return rep
}

// Briefed marks the stopped kinds a sent brief named, so each is said once.
func (p *Patrol) Briefed(kinds []string) {
	if p == nil || p.cfg.Dir == "" || len(kinds) == 0 {
		return
	}
	now := p.cfg.Now()
	p.deepMu.Lock()
	defer p.deepMu.Unlock()
	d, err := p.loadDeclined()
	if err != nil {
		return
	}
	changed := false
	for i := range d.Kinds {
		if k := &d.Kinds[i]; k.By == declinedByAuto && !k.Briefed && slices.Contains(kinds, k.Kind) {
			k.Briefed, changed = true, true
		}
	}
	if !changed {
		return
	}
	if err := p.saveDeclined(d, now); err != nil {
		slog.Warn("planner patrol: stopped kinds the brief named not marked; the next brief names them again", "err", err)
	}
}

// Listed is a finding that waits on the user's say and is no open item of
// the ledger (StateListed), as the page lists it under 其他 · 巡查.
type Listed struct {
	// Ref names it (Details has the rest), Workspace is the workspace's ID.
	Ref       string    `json:"ref"`
	Title     string    `json:"title"`
	Workspace string    `json:"workspace"`
	First     time.Time `json:"first"`
}

// Listed are the findings that wait on the user's say and are no open
// items, the oldest first; nil with none, and with no patrol.
func (p *Patrol) Listed() []Listed {
	if p == nil || p.cfg.Dir == "" {
		return nil
	}
	var out []Listed
	for _, st := range p.deepStates() {
		for _, r := range st.Findings {
			if r.State == StateListed {
				out = append(out, Listed{Ref: Ref(st.Workspace, r.ID), Title: r.Title, Workspace: st.Workspace, First: r.First})
			}
		}
	}
	slices.SortStableFunc(out, func(a, b Listed) int { return a.First.Compare(b.First) })
	return out
}

// Detail is a finding as the page shows it: under its open item, or in the
// list of those that wait on the user's say.
type Detail struct {
	Kind       string     `json:"kind"`
	Size       string     `json:"size"`
	Confidence string     `json:"confidence"`
	Evidence   []Evidence `json:"evidence"`
	Impact     string     `json:"impact"`
	Fix        string     `json:"fix"`
	State      string     `json:"state"`
	PR         string     `json:"pr,omitempty"`
	CI         string     `json:"ci,omitempty"`
}

// Evidence is one piece of a finding's evidence: the text as reported, and
// where it opens ("" when it does not: a file line of a repository that is
// not on GitHub).
type Evidence struct {
	Text string `json:"text"`
	Link string `json:"link,omitempty"`
}

// Details are the findings refs name, by ref; one not on record is left
// out.
func (p *Patrol) Details(refs []string) map[string]Detail {
	out := map[string]Detail{}
	if p == nil || p.cfg.Dir == "" {
		return out
	}
	// A workspace's record is read once, however many of its findings are
	// asked for: the listed ones have no end, and the page asks for all of
	// them with every read of the ledger. nil is a record that does not
	// read.
	read := map[string]*deepState{}
	p.deepMu.Lock()
	defer p.deepMu.Unlock()
	for _, ref := range refs {
		ws, id, ok := SplitRef(ref)
		if !ok {
			continue
		}
		st, seen := read[ws]
		if !seen {
			if s, err := p.loadDeep(ws); err == nil {
				st = &s
			}
			read[ws] = st
		}
		if st == nil {
			continue
		}
		r := st.find(id)
		if r == nil {
			continue
		}
		d := Detail{Kind: r.Kind, Size: r.Size, Confidence: r.Confidence, Impact: r.Impact, Fix: r.Fix, State: r.State, PR: r.PR, CI: r.CI,
			Evidence: make([]Evidence, 0, len(r.Evidence))}
		// The links are the file lines' in order (blobLinks).
		links := r.Links
		for _, e := range r.Evidence {
			ev := Evidence{Text: e}
			if _, _, _, file := fileLine(e); file && len(links) > 0 {
				ev.Link, links = links[0], links[1:]
			}
			d.Evidence = append(d.Evidence, ev)
		}
		out[ref] = d
	}
	return out
}
