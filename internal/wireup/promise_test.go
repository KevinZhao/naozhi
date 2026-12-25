package wireup

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/notify"
	"github.com/naozhi/naozhi/internal/planner/agent"
	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/promise"
)

// TestPromiseReminder_NoteTime pins the reminder's due time as the dashboard
// writes a point in time: M/D HH:mm.
func TestPromiseReminder_NoteTime(t *testing.T) {
	var got string
	PromiseReminder{Note: func(text string) { got = text }}.Due(promise.Promise{
		Text: "交周报", Due: time.Date(2026, 11, 4, 9, 5, 0, 0, time.Local),
	})
	if want := "到点提醒（承诺，到期 11/4 09:05）：交周报"; got != want {
		t.Fatalf("note = %q, want %q", got, want)
	}
}

// A due promise is pushed and noted as the thing itself, without the lead
// the Planner worded it with as about the user.
func TestPromiseReminderTitle(t *testing.T) {
	inbox := notify.New(notify.Config{System: func(string, string) error { return nil }})
	var notes []string
	r := PromiseReminder{Notify: inbox, Note: func(text string) { notes = append(notes, text) }}
	r.Due(promise.Promise{ID: "pr_a", Text: "提醒用户提交周报", Due: time.Now()})
	open, _ := inbox.List(0)
	if len(open) != 1 || open[0].Title != "到点提醒：提交周报" {
		t.Errorf("inbox = %+v", open)
	}
	if len(notes) != 1 || !strings.HasSuffix(notes[0], "）：提交周报") {
		t.Errorf("notes = %q", notes)
	}
}

// A due promise with a close condition wakes the Planner from
// SourceReminder with a block naming it; a pure reminder does not. A wake
// refused while the Planner is stopped is owed and taken once it resumes,
// the user reminded once.
func TestPromiseReminder_Wake(t *testing.T) {
	now := time.Date(2026, 11, 19, 16, 0, 0, 0, time.Local)
	clock := now
	s := promise.New(promise.Config{Now: func() time.Time { return clock }})
	var notes, blocks []string
	var srcs []agent.Source
	wakeErr := agent.ErrStopped
	s.SetReminder(PromiseReminder{
		Note: func(text string) { notes = append(notes, text) },
		Planner: func(src agent.Source, _, _ func(int, error), b ...string) error {
			srcs = append(srcs, src)
			blocks = append(blocks, b...)
			return wakeErr
		},
	})
	cond, err := s.Add(promise.Promise{Text: "派出 CPU 容量快照补拍", Due: now, CloseWhen: "补拍会话已派出"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(promise.Promise{Text: "交周报", Due: now}); err != nil {
		t.Fatal(err)
	}
	s.Check()
	if len(blocks) != 1 || len(notes) != 2 {
		t.Fatalf("blocks %q, notes %q: want one wake (the conditioned one), two reminders", blocks, notes)
	}
	clock = clock.Add(time.Minute)
	wakeErr = nil
	s.Check()
	s.Check()
	if len(blocks) != 2 || len(notes) != 2 {
		t.Fatalf("after resume blocks %d, notes %d: want the owed wake once, no new reminder", len(blocks), len(notes))
	}
	for _, src := range srcs {
		if src != agent.SourceReminder {
			t.Errorf("wake source %q, want %q", src, agent.SourceReminder)
		}
	}
	b := blocks[1]
	for _, want := range []string{"<naozhi-reminder>", cond.ID, "派出 CPU 容量快照补拍", "11/19 16:00", "补拍会话已派出", "按承诺去做", "向用户说明", "</naozhi-reminder>"} {
		if !strings.Contains(b, want) {
			t.Errorf("wake block lacks %q:\n%s", want, b)
		}
	}
	// On no line, the block names none; under one, it says which, for what
	// is dispatched to keep the promise to go on it.
	if strings.Contains(b, `"front"`) {
		t.Errorf("wake block of a promise on no line names one:\n%s", b)
	}
	if b := PromiseWakeBlock(cond, "cost"); !strings.Contains(b, `"close_when":"补拍会话已派出","front":"cost"}`) {
		t.Errorf("wake block of a promise under a line does not name it:\n%s", b)
	}
}

// A due promise names its line of work only while the ledger has the line
// open: a wake naming one that is over would have the Planner dispatch under
// it, be refused, and make a new line for what the user ended. The user's
// reminder says which line it is under, where they find it to tick it off.
func TestPromiseReminderLine(t *testing.T) {
	now := time.Date(2026, 11, 19, 16, 0, 0, 0, time.Local)
	fronts := front.New("", nil)
	for _, u := range []front.Update{{ID: "cost", Name: "费用跟踪"}, {ID: "old", Name: "旧事"}} {
		if _, err := fronts.Apply(u); err != nil {
			t.Fatal(err)
		}
	}
	var notes, blocks []string
	r := PromiseReminder{
		Fronts: fronts,
		Note:   func(text string) { notes = append(notes, text) },
		Planner: func(_ agent.Source, _, _ func(int, error), b ...string) error {
			blocks = append(blocks, b...)
			return nil
		},
	}
	under := func(id string) promise.Promise {
		return promise.Promise{ID: "pr_" + id, Text: "复查报价", Due: now, CloseWhen: "报价回来了", Front: id}
	}
	for _, id := range []string{"cost", "old", "gone", ""} {
		if id == "old" {
			if _, err := fronts.Apply(front.Update{ID: "old", Close: true}); err != nil {
				t.Fatal(err)
			}
		}
		r.Due(under(id))
		if err := r.Wake(under(id), nil); err != nil {
			t.Fatal(err)
		}
	}
	if len(blocks) != 4 || len(notes) != 4 {
		t.Fatalf("blocks %q, notes %q", blocks, notes)
	}
	if !strings.Contains(blocks[0], `"front":"cost"`) || notes[0] != "到点提醒（承诺，到期 11/19 16:00，在「费用跟踪」下）：复查报价" {
		t.Errorf("under an open line: block %s\nnote %q", blocks[0], notes[0])
	}
	for i, what := range []string{"a line that is over", "a line the ledger lacks", "no line"} {
		if b, n := blocks[i+1], notes[i+1]; strings.Contains(b, `"front"`) || n != "到点提醒（承诺，到期 11/19 16:00）：复查报价" {
			t.Errorf("under %s: block %s\nnote %q, want no line named", what, b, n)
		}
	}
	// With no ledger wired none is named.
	r.Fronts = nil
	if err := r.Wake(under("cost"), nil); err != nil || strings.Contains(blocks[4], `"front"`) {
		t.Errorf("no ledger: err %v, block %s", err, blocks[4])
	}
}

// A block the Planner will never take is given up, not owed forever; one it
// cannot take now is owed.
func TestPromiseReminder_WakeErrors(t *testing.T) {
	for _, c := range []struct {
		err  error
		owed bool
	}{
		{agent.ErrOff, true},
		{agent.ErrStopped, true},
		{agent.ErrNotReady, true},
		{agent.ErrTooLong, false},
		{agent.ErrNoBlock, false},
		{nil, false},
	} {
		r := PromiseReminder{Planner: func(agent.Source, func(int, error), func(int, error), ...string) error { return c.err }}
		if got := r.Wake(promise.Promise{ID: "pr_a", Text: "x", CloseWhen: "y"}, nil) != nil; got != c.owed {
			t.Errorf("%v: owed = %v, want %v", c.err, got, c.owed)
		}
	}
	if err := (PromiseReminder{}).Wake(promise.Promise{}, nil); err != nil {
		t.Errorf("no Planner: %v", err)
	}
}

// A meeting's to-do is the user's own (§15.24): registered under the line of
// work the summary put it under, its due time reminds the user — in the
// notices, said as their to-do — and starts no Planner turn, and it stays
// open until they mark it done. What the Planner took on wakes it as before.
func TestMeetingTodoRemindsOnly(t *testing.T) {
	now := time.Date(2026, 11, 19, 9, 0, 0, 0, time.Local)
	clock := now
	s := promise.New(promise.Config{Now: func() time.Time { return clock }})
	inbox := notify.New(notify.Config{System: func(string, string) error { return nil }})
	fronts := front.New("", nil)
	if _, err := fronts.Apply(front.Update{ID: "cost", Name: "费用跟踪"}); err != nil {
		t.Fatal(err)
	}
	var blocks, notes []string
	s.SetReminder(PromiseReminder{
		Notify: inbox,
		Fronts: fronts,
		Note:   func(text string) { notes = append(notes, text) },
		Planner: func(_ agent.Source, _, _ func(int, error), b ...string) error {
			blocks = append(blocks, b...)
			return nil
		},
	})
	id, err := MeetingTodo(s)("发报价单（会议「周会」）", now.Add(time.Hour), "cost")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(promise.Promise{Text: "复查 CI", Due: now.Add(time.Hour), CloseWhen: "CI 绿了"}); err != nil {
		t.Fatal(err)
	}
	todo, _ := s.Get(id)
	if !todo.Todo() || todo.Front != "cost" {
		t.Fatalf("to-do %+v, want it the user's own on line cost", todo)
	}
	clock = clock.Add(time.Hour)
	s.Check()
	s.Check()
	if len(blocks) != 1 || !strings.Contains(blocks[0], "复查 CI") || strings.Contains(blocks[0], "发报价单") {
		t.Fatalf("Planner woken with %q, want only its own promise", blocks)
	}
	if got, _ := s.Get(id); got.State != promise.StateOpen || got.RemindedAt.IsZero() {
		t.Errorf("to-do %+v, want it reminded of and still open", got)
	}
	var said bool
	open, _ := inbox.List(0)
	for _, it := range open {
		if it.Source == "promise:"+id {
			// Theirs, under which line, and no close condition: the
			// summary's "你做完这件事" tells them nothing.
			said = it.Title == "到点提醒：发报价单（会议「周会」）" && it.Why == "你的待办到期 11/19 10:00，在「费用跟踪」下"
		}
	}
	if !said || len(open) != 2 {
		t.Errorf("notices = %+v, want the to-do's reminder said as the user's own", open)
	}
	// The line in the Planner conversation says the same; the Planner's own
	// promise is still a promise there.
	slices.Sort(notes)
	if want := []string{"到点提醒（你的待办，到期 11/19 10:00，在「费用跟踪」下）：发报价单（会议「周会」）", "到点提醒（承诺，到期 11/19 10:00）：复查 CI"}; !slices.Equal(notes, want) {
		t.Errorf("notes = %q, want %q", notes, want)
	}
}

// The summary is given the lines of work in progress, not the ones over.
func TestMeetingFronts(t *testing.T) {
	fronts := front.New("", nil)
	for _, u := range []front.Update{{ID: "cost", Name: "费用跟踪"}, {ID: "old", Name: "旧事"}, {ID: "old", Close: true}} {
		if _, err := fronts.Apply(u); err != nil {
			t.Fatal(err)
		}
	}
	got := MeetingFronts(fronts)()
	if len(got) != 1 || got[0].ID != "cost" || got[0].Name != "费用跟踪" {
		t.Errorf("fronts = %+v, want the one in progress", got)
	}
}

// The snapshot is told which of the open promises are the user's own
// to-dos: a meeting's dated ones are not what the Planner promised.
func TestPlannerPromisesMine(t *testing.T) {
	s := promise.New(promise.Config{})
	if _, err := MeetingTodo(s)("发报价单（会议「周会」）", time.Time{}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(promise.Promise{Text: "复查 CI", CloseWhen: "CI 绿了"}); err != nil {
		t.Fatal(err)
	}
	mine := map[string]bool{}
	for _, p := range PlannerPromises(s)() {
		mine[p.Text] = p.Mine
	}
	if len(mine) != 2 || !mine["发报价单（会议「周会」）"] || mine["复查 CI"] {
		t.Errorf("mine = %v, want only the meeting's to-do marked", mine)
	}
}
