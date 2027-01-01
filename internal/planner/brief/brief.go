// Package brief is the morning brief, 早报 (docs/rfc/planner.md §10.1,
// §15.1), written as the day's agenda (§15.24, D152): on each weekday, at
// the first reconcile after 08:30 local, the gateway lists what waits on the
// user's say — the open questions and decisions one by one, each with the
// line of work it is about and how long it has waited — then today's
// calendar, then the new results: the lines of work with a result not
// looked at yet, each a link to the line, and the sessions on no line that
// have one (on a gateway with the Planner off, where nothing tells what was
// looked at: the sessions that finished since the last brief). After those
// come the smaller parts: from the scout (§15.6) the people waiting on a
// reply, the Asana tasks due and the Slack unread digest; what failed, with
// what custody did about it; the cron jobs whose result changed; the
// notices (D5: the brief is where a notice is read, and it closes the ones
// it carried); the project patrol's pull requests and small findings; the
// 任务 not done (§15.4) — of the pull requests an earlier brief listed and
// the promises long past due, all in the week's first brief and a count in
// the others; what the Planner held for it (notify blocks of
// level brief); a Midway credential that runs out before 09:00; and, in the
// week's first brief, the patrol's findings that wait on the user (§15.24,
// D151) and the 搁置区 (§15.14 ⑤). It is short Chinese Markdown, journaled
// (kind=brief) and pushed once. It is rendered by fixed rules from the
// journal, the inbox, the 任务 list, the health snapshot, the cron run
// history and the scout's state; nothing here calls a model. Where each
// line of work stands is not said: that is read in the line itself.
//
// A day with nothing to report sends nothing, and what an earlier brief
// listed and that still waits (a result not looked at, a pull request of
// the patrol's) is nothing to report by itself. Its judgment is journaled
// all the same, so a restart later that day does not judge it again, and
// the next brief starts from it.
package brief

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/naozhi/naozhi/internal/monitor/health"
	"github.com/naozhi/naozhi/internal/notify"
	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/journal"
	"github.com/naozhi/naozhi/internal/planner/parked"
	"github.com/naozhi/naozhi/internal/planner/scout"
	"github.com/naozhi/naozhi/internal/planner/task"
	"github.com/naozhi/naozhi/internal/planner/workspace"
	"github.com/naozhi/naozhi/internal/sessionkey"
)

// Timing (§15.1).
const (
	// hour:minute local on a weekday is when the brief falls due.
	hour, minute = 8, 30
	// firstLookback is the first brief's window, with no earlier one.
	firstLookback = 24 * time.Hour
	// maxLookback caps the window after a long gap (weeks off, briefs
	// missing from the journal).
	maxLookback = 7 * 24 * time.Hour
	// keepRecent is how many sent briefs Recent can return; seedLookback the
	// journal span New reads them back from.
	keepRecent   = 14
	seedLookback = 21 * 24 * time.Hour
	// scoutWait is how long a due brief waits for a scout run (the run's
	// own timeout is 10 minutes).
	scoutWait = 15 * time.Minute
	// tidyWait is how long a due brief waits for the morning tidy's turn,
	// and tidyGrace how long after asking it is taken as running whatever
	// the turn ledger says.
	tidyWait  = 5 * time.Minute
	tidyGrace = 20 * time.Second
	// midwayBy is the local hour a Midway credential expiring before it is
	// in the brief: the morning's work would hit it.
	midwayBy = 9
)

// journalUnit is the unit of the brief's journal entries.
const journalUnit = "brief"

// Counts are a brief's items per section.
type Counts struct {
	Meetings  int `json:"meetings"`
	Replies   int `json:"replies"`
	Deadlines int `json:"deadlines"`
	Done      int `json:"done"`
	Failed    int `json:"failed"`
	Waiting   int `json:"waiting"`
	Errors    int `json:"errors"`
	Tasks     int `json:"tasks"`
	Planner   int `json:"planner"`
	// Routines are the cron jobs whose result changed, Notices the notices
	// carried, Custody what custody sent or stopped on, and Midway 1 when
	// the Midway credential runs out before 09:00.
	Routines int `json:"routines,omitempty"`
	Notices  int `json:"notices,omitempty"`
	Custody  int `json:"custody,omitempty"`
	Midway   int `json:"midway,omitempty"`
	// Slack is the unread Slack conversations the scout summed up.
	Slack int `json:"slack,omitempty"`
	// Parked is the 搁置区's items, listed in the week's first brief.
	Parked int `json:"parked,omitempty"`
	// Fronts are the lines of work in progress, and Yours the sessions the
	// user opened that got somewhere in the window (§15.18): Done counts
	// what was handed out. None of the three is a section (§15.24): the
	// morning tidy reads the sessions, and Results is what the brief says of
	// them.
	Fronts int `json:"fronts,omitempty"`
	Yours  int `json:"yours,omitempty"`
	// Patrol is what the project patrol's section lists (§15.23 ⑤): the
	// pull requests ready, but for the ones a weekday only counts
	// (input.fold), the new findings and the kinds it stopped reporting.
	// PatrolNews are those of them new since the last brief.
	Patrol     int `json:"patrol,omitempty"`
	PatrolNews int `json:"patrol_news,omitempty"`
	// Results are the lines of 新结果: a line of work with a result not
	// looked at, a session on no line that has one, another node's session
	// that finished. ResultsNews are those of them whose result came since
	// the last brief.
	Results     int `json:"results,omitempty"`
	ResultsNews int `json:"results_news,omitempty"`
	// PatrolListed is the patrol's findings that wait on the user's say
	// (§15.24, D151), summed up in the week's first brief.
	PatrolListed int `json:"patrol_listed,omitempty"`
}

// total is what makes a brief worth sending: what it lists. A session that
// got somewhere with the user at it is no news (Done, Yours), nor is what an
// earlier brief listed and that still waits: a result not looked at, a pull
// request of the patrol's.
func (c Counts) total() int {
	return c.Meetings + c.Replies + c.Deadlines + c.ResultsNews + c.Failed + c.Waiting + c.Errors + c.Tasks + c.Planner +
		c.Routines + c.Notices + c.Custody + c.Midway + c.Slack + c.Parked + c.PatrolNews + c.PatrolListed
}

// ProjectPatrol is what the project patrol has for a brief (§15.23 ⑤).
type ProjectPatrol struct {
	// PRs are the pull requests it had made that wait on the user.
	PRs []ProjectPR
	// New are the findings of the brief's window still to be settled.
	New []ProjectFinding
	// Stopped are the kinds it stopped reporting, said in one brief.
	Stopped []ProjectStopped
	// Listed are the findings that wait on the user's say in the page's
	// 其他 · 巡查 (the medium and large ones, §15.24), the newest first. Only
	// the week's first brief sums them up.
	Listed []ProjectFinding
}

// ProjectPR is a pull request ready: the finding's title, the link, its
// checks ("通过", "失败", "进行中", "" when not looked at yet), the
// workspace's name, and whether it became ready in the brief's window.
// Finding is the finding's ref: the session that made the pull request
// names it, and is not listed a second time under 新结果.
type ProjectPR struct {
	Title, URL, CI, Workspace string
	Fresh                     bool
	Finding                   string
}

// ciFailed is a ProjectPR's CI with a check failed.
const ciFailed = "失败"

// ProjectFinding is a new finding: its title, kind and workspace's name.
type ProjectFinding struct {
	Title, Kind, Workspace string
}

// ProjectStopped is a kind no longer reported: Adopted of the last Of
// findings of it the user settled were taken.
type ProjectStopped struct {
	Kind        string
	Adopted, Of int
}

// Routine is a cron job's latest successful run in the window and whether
// its result changed from the run before (cron.Scheduler.LatestResultChange).
type Routine struct {
	Unit      string // cron:<job ID>
	At        time.Time
	Changed   bool
	FirstLine string
}

// Mention is something the Planner holds for the next brief (a notify block
// of level brief): Key names the thing, so a brief lists it once.
type Mention struct {
	Key   string `json:"key"`
	Title string `json:"title"`
	Why   string `json:"why,omitempty"`
	Link  string `json:"link,omitempty"`
}

// eventHold is the notify journal event of a held Mention.
const eventHold = "brief_hold"

type holdData struct {
	Event string `json:"event"`
	Mention
}

// Hold journals m for the next brief, whose window it falls in.
func (b *Briefer) Hold(m Mention) error {
	if b.elsewhere() {
		return ErrElsewhere
	}
	if b.cfg.Journal == nil {
		return errors.New("brief: no journal")
	}
	data, err := json.Marshal(holdData{Event: eventHold, Mention: m})
	if err != nil {
		return err
	}
	return b.cfg.Journal.Append(journal.Entry{TS: b.cfg.Now(), Kind: journal.KindNotify, Unit: sessionkey.PlannerMainKey, Data: data})
}

// Brief is one day's judgment, the data of a kind=brief journal entry.
type Brief struct {
	Day   string    `json:"day"` // local YYYY-MM-DD
	At    time.Time `json:"at"`
	Since time.Time `json:"since"`
	// Sent is false for a day with nothing to report: such a judgment only
	// keeps the day from being judged again and is never listed.
	Sent     bool   `json:"sent"`
	Counts   Counts `json:"counts"`
	Markdown string `json:"markdown,omitempty"`
}

// Config wires a Briefer. Every source may be nil, which leaves out what it
// feeds.
type Config struct {
	// Now is the wall clock; nil is time.Now.
	Now     func() time.Time
	Journal *journal.Journal
	Health  func() health.Snapshot
	// Inbox returns the inbox's items (only the open ones are read).
	Inbox func() []notify.Item
	// Tasks returns the 任务 list (task.Board.List); the promises past due
	// and the sessions waiting or failed are listed.
	Tasks func() []task.Task
	// Push sends the brief's notification (notify.Notifier.Announce).
	Push func(notify.Push) bool
	// Name returns a unit's display name ("" falls back to the unit ID).
	Name       func(unit string) string
	Workspaces *workspace.Registry
	// Calendar returns the scout's calendar cache (scout.Scout.Calendar);
	// today's meetings not over yet are listed.
	Calendar func() []scout.Event
	// Patrol returns the scout runs that went through and ended at or
	// after a time (scout.Scout.Since); the reply_needed findings and the
	// Asana tasks due of those since the last brief are listed.
	Patrol func(since time.Time) []scout.Run
	// Routines returns the cron jobs' latest successful runs in the window;
	// the changed ones are listed, the others counted.
	Routines func(since, until time.Time) []Routine
	// ScoutPending reports a scout run going or due and not started
	// (scout.Scout.Pending): the brief waits for it, up to scoutWait, so a
	// machine that wakes late does not brief before the morning's run.
	ScoutPending func() bool
	// Midway returns when the local Midway credential expires, zero when
	// unknown; one expiring before 09:00 today is in the brief.
	Midway func() time.Time
	// Carried closes the notices a sent brief listed
	// (notify.Notifier.Carried).
	Carried func(ids []string)
	// Parked lists the Planner's 搁置区 (agent.Agent.Parked); the week's
	// first brief lists it.
	Parked func() []parked.Entry
	// Fronts returns the lines of work in progress (front.Store.Open): what
	// the morning tidy brings up to date (§15.18, D133), and the names the
	// brief says a question or a result is about.
	Fronts func() []front.Front
	// Members returns the sessions of each of lines by the line's ID, and
	// the sessions the 任务 list shows on none of them (task.Board.Fronts):
	// the ones with a result the user has not looked at are the brief's 新
	// 结果. nil is a gateway where nothing tells what the user has looked at
	// (the Planner is off): the sessions that finished in the window are
	// listed instead.
	Members func(lines []front.Front) (members map[string][]task.FrontSession, loose []task.FrontSession)
	// Projects returns the project patrol's part of the brief whose window
	// starts at since (patrol.Patrol.Brief, by wireup.BriefProjects); nil
	// has no such section. ProjectsBriefed is told the stopped kinds a sent
	// brief named, so each is said once (patrol.Patrol.Briefed).
	Projects        func(since time.Time) ProjectPatrol
	ProjectsBriefed func(kinds []string)
	// Tidy wakes the Planner with text, the sessions that moved since the
	// last brief, to bring the ledger up to date before the brief is
	// written; false when the Planner cannot take it. Tidying reports that
	// turn still running. nil (the Planner is off) briefs at once.
	Tidy    func(text string) bool
	Tidying func() bool
	// Elsewhere reports that the brief is another node's to send: with
	// several nodes, only the one running the scout sends one, so a day is
	// not briefed twice (docs/rfc/remote-planner.md §2.1). nil is never.
	Elsewhere func() bool
}

// ErrElsewhere refuses a mention held for a brief this node does not send.
var ErrElsewhere = errors.New("早报只在跑巡检的那台机器上发，这台不发早报")

// Briefer judges the day's brief. Check runs on Run's goroutine; Recent is
// safe from any goroutine.
type Briefer struct {
	cfg  Config
	poke chan struct{}

	mu     sync.Mutex
	last   Brief   // the latest judgment, sent or not
	recent []Brief // sent briefs, oldest first, at most keepRecent
	// waiting is when a due brief began waiting for a scout run.
	waiting time.Time
	// tidyDay is the day whose morning tidy was asked for, tidyAt when, and
	// tidying whether the Planner took it.
	tidyDay string
	tidyAt  time.Time
	tidying bool
}

// New returns a Briefer that picks up after the briefs the journal holds.
func New(cfg Config) *Briefer {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	b := &Briefer{cfg: cfg, poke: make(chan struct{}, 1)}
	if cfg.Journal == nil {
		return b
	}
	now := cfg.Now()
	entries, err := cfg.Journal.Read(now.Add(-seedLookback), now.Add(time.Minute), journal.KindBrief)
	if err != nil {
		slog.Warn("brief: read journal for earlier briefs", "err", err)
	}
	for _, e := range entries {
		var br Brief
		if e.Kind != journal.KindBrief || json.Unmarshal(e.Data, &br) != nil || br.Day == "" {
			continue
		}
		b.keep(br)
	}
	return b
}

// keep records br as the latest judgment.
func (b *Briefer) keep(br Brief) {
	b.last = br
	if !br.Sent {
		return
	}
	b.recent = append(b.recent, br)
	if n := len(b.recent) - keepRecent; n > 0 {
		b.recent = append(b.recent[:0:0], b.recent[n:]...)
	}
}

// Recent returns up to limit sent briefs, newest first.
func (b *Briefer) Recent(limit int) []Brief {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := []Brief{}
	for i := len(b.recent) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, b.recent[i])
	}
	return out
}

// Poke asks Run for a check: the health machine reconciled. Never blocks.
func (b *Briefer) Poke() {
	select {
	case b.poke <- struct{}{}:
	default:
	}
}

func (b *Briefer) elsewhere() bool { return b.cfg.Elsewhere != nil && b.cfg.Elsewhere() }

// Run checks after each Poke until ctx ends.
func (b *Briefer) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-b.poke:
			b.safely()
		}
	}
}

func (b *Briefer) safely() {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("brief: check panicked", "panic", r)
		}
	}()
	b.Check()
}

// due reports whether a brief falls due at now when the latest judgment was
// for lastDay: a weekday, 08:30 local or later, not judged yet. Waking from a
// sleep past 08:30 makes it due at the first check, once.
func due(now time.Time, lastDay string) bool {
	if wd := now.Weekday(); wd == time.Saturday || wd == time.Sunday {
		return false
	}
	y, m, d := now.Date()
	if now.Before(time.Date(y, m, d, hour, minute, 0, 0, now.Location())) {
		return false
	}
	return now.Format(time.DateOnly) != lastDay
}

// sameWeek reports whether day (YYYY-MM-DD, local) is in now's ISO week:
// the 搁置区 and the patrol's findings that wait go in the week's first
// brief, Monday's unless the machine slept through it.
func sameWeek(day string, now time.Time) bool {
	d, err := time.ParseInLocation(time.DateOnly, day, now.Location())
	if err != nil {
		return false
	}
	y1, w1 := d.ISOWeek()
	y2, w2 := now.ISOWeek()
	return y1 == y2 && w1 == w2
}

// windowStart is where the brief judged at now starts: the latest judgment,
// within maxLookback.
func windowStart(now, last time.Time) time.Time {
	if last.IsZero() {
		return now.Add(-firstLookback)
	}
	if floor := now.Add(-maxLookback); last.Before(floor) {
		return floor
	}
	return last
}

// Check judges today's brief once it is due: journals the judgment and, when
// there is something to report, pushes it.
func (b *Briefer) Check() {
	if b.elsewhere() {
		return
	}
	now := b.cfg.Now()
	b.mu.Lock()
	last := b.last
	// full: the week has had no brief yet. A judgment that sent nothing is
	// none, or what it left out would go unsaid until the next week.
	full := len(b.recent) == 0 || !sameWeek(b.recent[len(b.recent)-1].Day, now)
	b.mu.Unlock()
	if !due(now, last.Day) {
		return
	}
	if b.cfg.ScoutPending != nil && b.cfg.ScoutPending() {
		b.mu.Lock()
		if b.waiting.IsZero() {
			b.waiting = now
			slog.Info("brief: due; waiting for the scout run")
		}
		wait := now.Sub(b.waiting) < scoutWait
		b.mu.Unlock()
		if wait {
			return
		}
		slog.Warn("brief: scout run still going; briefing without it", "waited", scoutWait)
	}
	b.mu.Lock()
	b.waiting = time.Time{}
	b.mu.Unlock()
	if b.tidyFirst(now, last) {
		return
	}
	in := b.gather(windowStart(now, last.At), now)
	// The week's first brief sums up what is put aside: the 搁置区, and the
	// patrol's findings that wait on the user.
	if weekly := !sameWeek(last.Day, now); !weekly {
		in.Projects.Listed = nil
	} else if b.cfg.Parked != nil {
		in.Parked = b.cfg.Parked()
	}
	if !full {
		in.fold()
	}
	br := Brief{Day: now.Format(time.DateOnly), At: now, Since: in.Since, Counts: in.counts()}
	if br.Counts.total() > 0 {
		br.Sent = true
		br.Markdown = render(in)
	}
	b.record(br)
	b.mu.Lock()
	b.keep(br)
	b.mu.Unlock()
	if !br.Sent {
		slog.Info("brief: nothing to report", "day", br.Day)
		return
	}
	slog.Info("brief: sent", "day", br.Day, "waiting", br.Counts.Waiting, "errors", br.Counts.Errors,
		"meetings", br.Counts.Meetings, "results", br.Counts.Results, "replies", br.Counts.Replies,
		"deadlines", br.Counts.Deadlines, "failed", br.Counts.Failed, "tasks", br.Counts.Tasks,
		"planner", br.Counts.Planner, "routines", br.Counts.Routines, "notices", br.Counts.Notices,
		"custody", br.Counts.Custody, "midway", br.Counts.Midway, "slack", br.Counts.Slack, "parked", br.Counts.Parked,
		"patrol", br.Counts.Patrol, "patrol_listed", br.Counts.PatrolListed)
	if b.cfg.Carried != nil && len(in.Notices) > 0 {
		ids := make([]string, 0, len(in.Notices))
		for _, it := range in.Notices {
			ids = append(ids, it.ID)
		}
		b.cfg.Carried(ids)
	}
	if b.cfg.ProjectsBriefed != nil && len(in.Projects.Stopped) > 0 {
		kinds := make([]string, 0, len(in.Projects.Stopped))
		for _, s := range in.Projects.Stopped {
			kinds = append(kinds, s.Kind)
		}
		b.cfg.ProjectsBriefed(kinds)
	}
	if b.cfg.Push != nil {
		b.cfg.Push(notify.Push{ID: "brief:" + br.Day, Kind: notify.KindNotice, Level: notify.LevelTimely,
			Title: "早报", Body: pushBody(br.Counts)})
	}
}

// tidyFirst has the Planner bring the ledger up to date before today's
// brief is written (§15.18, D133): once a day it sends the sessions that
// moved since the last brief, then holds the brief while that turn runs, up
// to tidyWait. The lines of work the user drives in their own sessions are
// only as current as the Planner's last look at them, and the brief names a
// question's and a result's line by that ledger. true while the brief is to
// wait.
func (b *Briefer) tidyFirst(now time.Time, last Brief) bool {
	if b.cfg.Tidy == nil || b.cfg.Fronts == nil {
		return false
	}
	day := now.Format(time.DateOnly)
	b.mu.Lock()
	asked, at, tidying := b.tidyDay == day, b.tidyAt, b.tidying
	b.mu.Unlock()
	if !asked {
		in := b.gather(windowStart(now, last.At), now)
		text := tidyText(in)
		started := text != "" && b.cfg.Tidy(text)
		b.mu.Lock()
		b.tidyDay, b.tidyAt, b.tidying = day, now, started
		b.mu.Unlock()
		if started {
			slog.Info("brief: due; the Planner tidies the ledger first", "sessions", len(in.Done)+len(in.Yours)+len(in.Failed))
		}
		return started
	}
	if !tidying {
		return false
	}
	waited := now.Sub(at)
	switch {
	case waited >= tidyWait:
		slog.Warn("brief: the morning tidy still going; briefing without it", "waited", tidyWait)
	case waited < tidyGrace, b.cfg.Tidying != nil && b.cfg.Tidying():
		// Inside tidyGrace the turn may not be counted as in flight yet.
		return true
	}
	b.mu.Lock()
	b.tidying = false
	b.mu.Unlock()
	return false
}

func (b *Briefer) record(br Brief) {
	if b.cfg.Journal == nil {
		return
	}
	data, err := json.Marshal(br)
	if err == nil {
		err = b.cfg.Journal.Append(journal.Entry{TS: br.At, Kind: journal.KindBrief, Unit: journalUnit, Data: data})
	}
	if err != nil {
		slog.Warn("brief: journal append failed", "day", br.Day, "err", err)
	}
}
