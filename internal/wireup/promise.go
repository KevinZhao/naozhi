package wireup

import (
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/naozhi/naozhi/internal/notify"
	"github.com/naozhi/naozhi/internal/planner/agent"
	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/promise"
	"github.com/naozhi/naozhi/internal/textutil"
)

// promiseTitleRunes caps a promise's text in an inbox title.
const promiseTitleRunes = 60

// PromiseReminder is promise.Reminder: a due promise opens a "通知" item
// pushed past the daily cap (§3.6) and shows a reminder in the Planner
// conversation; the Planner or the user closing the promise closes its item.
// It is a promise.Waker too: a due promise of the Planner's own with a close
// condition wakes the Planner (Wake), which a Note never does; the store
// asks for no wake on the user's own to-do.
type PromiseReminder struct {
	Notify *notify.Notifier
	// Note writes text into the Planner conversation as a gateway event
	// (agent.Agent.Note); nil skips it.
	Note func(text string)
	// Planner starts a Planner turn and tells its end (agent.Pair.WakeEnded);
	// nil wakes nothing.
	Planner func(src agent.Source, sent, ended func(int, error), blocks ...string) error
	// Fronts is the ledger a promise's line of work is looked up in as it
	// comes due: the line may have ended since the promise was registered.
	// nil knows no line, so a reminder names none.
	Fronts *front.Store
}

// line is the line of work p is listed under while the ledger has it open,
// as the page lists it: under a line that is over, or gone, p is on none.
func (r PromiseReminder) line(p promise.Promise) (front.Front, bool) {
	if r.Fronts == nil || p.Front == "" {
		return front.Front{}, false
	}
	if f, ok := r.Fronts.Get(p.Front); ok && f.Open() {
		return f, true
	}
	return front.Front{}, false
}

func promiseSource(p promise.Promise) string { return "promise:" + p.ID }

// Due implements promise.Reminder. The user's own to-do is said as theirs,
// not as something promised to them, and without a close condition: it is
// done when they did it. One listed under a line of work says which: that
// line's panel is where the user finds it to tick it off, not 其他.
func (r PromiseReminder) Due(p promise.Promise) {
	kind := "承诺"
	if p.Todo() {
		kind = "你的待办"
	}
	at := "到期 " + p.Due.Local().Format("1/2 15:04")
	if f, ok := r.line(p); ok {
		at += "，在「" + f.Name + "」下"
	}
	if r.Notify != nil {
		why := kind + at
		if p.CloseWhen != "" && !p.Todo() {
			why += "；完成条件：" + p.CloseWhen
		}
		r.Notify.Add(notify.Item{Kind: notify.KindNotice, Level: notify.LevelTimely, Uncapped: true,
			Source: promiseSource(p), Title: "到点提醒：" + textutil.TruncateRunes(p.Title(), promiseTitleRunes), Why: why})
	}
	if r.Note != nil {
		r.Note("到点提醒（" + kind + "，" + at + "）：" + p.Title())
	}
}

// promiseWake is the JSON a due wake names its promise with. Front is the
// line of work the promise is listed under, for what the Planner dispatches
// to keep it to go on that line.
type promiseWake struct {
	ID        string `json:"id"`
	Text      string `json:"text"`
	Due       string `json:"due"`
	CloseWhen string `json:"close_when"`
	Front     string `json:"front,omitempty"`
}

// PromiseWakeBlock is the block a due promise wakes the Planner with: which
// promise, and that its turn is to act on it. line is the line of work it
// is listed under, "" for none or one that is over: a dispatch naming a
// line that is over is not run, and its receipt has the Planner make
// another line for what the user ended.
func PromiseWakeBlock(p promise.Promise, line string) string {
	data, _ := json.Marshal(promiseWake{ID: p.ID, Text: p.Text, Due: p.Due.Local().Format("1/2 15:04"), CloseWhen: p.CloseWhen, Front: line})
	return "<naozhi-reminder>\n" + string(data) + "\n" +
		"这条承诺到期了，网关已经提醒过用户。按承诺去做（要派活就用 dispatch，带着 front 的填它）；做不了或还不到时候，就向用户说明原因和打算；完成条件满足时用 status 标 done。\n" +
		"</naozhi-reminder>"
}

// Wake implements promise.Waker. The Planner off, stopped or starting is an
// error, so the store owes the wake and tries again; a block it will never
// take is logged and given up, as is a missing Planner.
func (r PromiseReminder) Wake(p promise.Promise, ended func(error)) error {
	if r.Planner == nil {
		return nil
	}
	f, _ := r.line(p)
	err := r.Planner(agent.SourceReminder, nil, func(_ int, err error) { ended(err) }, PromiseWakeBlock(p, f.ID))
	if errors.Is(err, agent.ErrTooLong) || errors.Is(err, agent.ErrNoBlock) {
		slog.Warn("promise: due wake never takeable; given up", "id", p.ID, "err", err)
		return nil
	}
	return err
}

var _ promise.Waker = PromiseReminder{}

// Closed implements promise.Reminder.
func (r PromiseReminder) Closed(p promise.Promise) {
	if r.Notify != nil {
		r.Notify.DismissSource(promiseSource(p))
	}
}

// PlannerPromises feeds the Planner's snapshot the open promises.
func PlannerPromises(s *promise.Store) func() []agent.Promise {
	return func() []agent.Promise {
		open, _ := s.List(0)
		out := make([]agent.Promise, 0, len(open))
		for _, p := range open {
			out = append(out, agent.Promise{ID: p.ID, Text: p.Text, Due: p.Due, Mine: p.Todo()})
		}
		return out
	}
}
