package agent

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/naozhi/naozhi/internal/monitor/health"
	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/sessionkey"
	"github.com/naozhi/naozhi/internal/textutil"
)

// Snapshot budget: the whole block stays near 2k tokens, so the Planner's
// context grows by a bounded amount per message whatever the fleet size.
// Every open promise's ID is listed past it all the same: the Planner closes
// a promise by its ID, and has no other place to read it from. So are the
// sessions just dispatched: the snapshot is the one place the front is told
// their keys, and they are forgotten once a turn ran with it.
const (
	// snapshotMaxRunes leaves the sessions the 2,000 runes they had before
	// the fronts and routines were listed (§15.17).
	snapshotMaxRunes  = 3200
	snapshotLineRunes = 160
	snapshotMaxItems  = 10 // in the waiting section
	snapshotMaxUnits  = 20
	// snapshotMaxFronts and snapshotMaxRoutines cap their sections.
	snapshotMaxFronts   = 10
	snapshotMaxRoutines = 8
	cutNoticeRunes      = 32
	// dispatchedTitleRunes caps a dispatched session's title in its line,
	// which is kept whole.
	dispatchedTitleRunes = 60
	// promiseRunes is what the promise lines take before their texts are
	// cut, to no less than promiseTextRunes each.
	promiseRunes     = snapshotMaxRunes / 2
	promiseTextRunes = 12
	// recentWindow is how long an ended unit still counts as "recently ended".
	recentWindow = 24 * time.Hour
)

// Waiting is one open "等你" item (docs/rfc/planner.md §15.1, PR ④).
type Waiting struct {
	Kind    string // 提问 | 错误 | 通知
	Title   string
	Unit    string
	Created time.Time
}

// Promise is one open promise the Planner made (PR ⑫); ID is what its
// status block names.
type Promise struct {
	ID   string
	Text string
	Due  time.Time // zero when it has no due time
}

// Routine is one standing task (a cron job) as the snapshot lists it
// (§15.17, D131); ID is what a routine block names to switch it.
type Routine struct {
	ID       string
	Title    string
	Schedule string
	Paused   bool
	// Failed is a last run that ended in an error; Result is the first line
	// of the last result, "" before the first run.
	Failed bool
	Result string
}

// snapshotInput is what one snapshot is rendered from. A nil Waiting or
// Promises means the source is not wired, and its section is left out
// rather than reported empty.
type snapshotInput struct {
	Now      time.Time
	Waiting  []Waiting
	Promises []Promise
	// Fronts are the lines of work in progress, the latest updated first,
	// and Routines the standing tasks (§15.17); nil leaves a section out.
	Fronts   []front.Front
	Routines []Routine
	// Items are the ledger's open items (§15.23, D143), each with the open
	// line it shows under, "" for none: the fronts section says how many a
	// line has, and how many are under none.
	Items []front.Item
	Units []health.Unit
	// Dispatched are the sessions the front dispatched that no snapshot
	// listed yet.
	Dispatched []Dispatched
	// Label is a unit's title, Name its cross-session name, Workspace a
	// workspace ID's name; any may return "".
	Label     func(id string) string
	Name      func(id string) string
	Workspace func(id string) string
	// Conclusion is the first sentence of a session's latest report
	// (§15.12 ②), "" for none; nil is none.
	Conclusion func(id string) string
}

var stateNames = map[health.State]string{
	health.Active:  "活跃",
	health.Idle:    "空闲",
	health.Waiting: "待你回复",
	health.Stalled: "停滞",
	health.Failed:  "失败",
	health.Lost:    "失联",
	health.Unknown: "未知",
}

// running units are listed as "在跑": a state that is, or a turn over with
// background tasks still open (后台中, D109); the rest only while recent.
func running(u health.Unit) bool {
	return u.State == health.Active || u.State == health.Waiting || u.State == health.Stalled ||
		u.State == health.Idle && u.BackgroundN > 0
}

// renderSnapshot renders the deterministic <naozhi-snapshot> block the
// gateway puts before each user message: the same input gives the same
// bytes. Over the budget, trailing lines give way to a count, save the
// promise lines and the sessions just dispatched, which are always kept.
func renderSnapshot(in snapshotInput) string {
	full, _ := renderSnapshotKey(in)
	return full
}

// renderSnapshotKey is renderSnapshot and what of it a later one is
// compared with: the lines it shows without the times, the sessions' in
// any order. A running session's 最后输出 moves with its events, and its
// place in the list with it, which says nothing the Planner acts on; a
// state, a session coming or going, or which sessions fit is a change.
func renderSnapshotKey(in snapshotInput) (full, key string) {
	var lines []string
	// times[i] is lines[i]'s time, left out of the key, and tails[i] what
	// follows it (a session's conclusion), kept in the key.
	var times, tails []string
	// kept are the sections never cut, each lines[from:to]: the promises,
	// the sessions just dispatched.
	var kept [][2]int
	if in.Waiting != nil {
		items := slices.Clone(in.Waiting)
		slices.SortStableFunc(items, func(a, b Waiting) int { return a.Created.Compare(b.Created) })
		lines = append(lines, fmt.Sprintf("等你（%d）：", len(items)))
		for i, w := range items {
			if i == snapshotMaxItems {
				lines = append(lines, fmt.Sprintf("- …另有 %d 条", len(items)-i))
				break
			}
			line := "- [" + w.Kind + "] " + w.Title
			if w.Unit != "" {
				line += "（" + w.Unit + "）"
			}
			lines = append(lines, line)
		}
	}
	if in.Promises != nil {
		items := slices.Clone(in.Promises)
		slices.SortStableFunc(items, func(a, b Promise) int {
			// Undated promises after dated ones.
			if a.Due.IsZero() != b.Due.IsZero() {
				if a.Due.IsZero() {
					return 1
				}
				return -1
			}
			return a.Due.Compare(b.Due)
		})
		from := len(lines)
		lines = append(lines, fmt.Sprintf("未完成的承诺（%d）：", len(items)))
		lines = append(lines, promiseLines(items, in.Now.Location())...)
		kept = append(kept, [2]int{from, len(lines)})
	}
	if in.Fronts != nil {
		left := map[string]int{}
		for _, it := range in.Items {
			left[it.Front]++
		}
		lines = append(lines, fmt.Sprintf("工作线（%d）：", len(in.Fronts)))
		for i, f := range in.Fronts {
			if i == snapshotMaxFronts {
				lines = append(lines, fmt.Sprintf("- …另有 %d 条，见 fronts.json", len(in.Fronts)-i))
				break
			}
			lines = append(lines, frontLine(f, left[f.ID]))
		}
		if n := left[""]; n > 0 {
			lines = append(lines, fmt.Sprintf("- 未归线：未了 %d（见 fronts.json 的 items）", n))
		}
	}
	if in.Routines != nil {
		lines = append(lines, fmt.Sprintf("例行任务（%d）：", len(in.Routines)))
		for i, r := range in.Routines {
			if i == snapshotMaxRoutines {
				lines = append(lines, fmt.Sprintf("- …另有 %d 个", len(in.Routines)-i))
				break
			}
			lines = append(lines, routineLine(r))
		}
	}

	if len(in.Dispatched) > 0 {
		from := len(lines)
		lines = append(lines, fmt.Sprintf("刚派出的会话（%d，派活不另起回合，这里是它们的 key 与所在的工作线）：", len(in.Dispatched)))
		for _, d := range in.Dispatched {
			lines = append(lines, dispatchedLine(d))
		}
		kept = append(kept, [2]int{from, len(lines)})
	}

	var units []health.Unit
	nRunning := 0
	for _, u := range in.Units {
		if u.Kind == health.KindSysession || sessionkey.IsPlannerNSKey(u.ID) {
			continue
		}
		switch {
		case running(u):
			nRunning++
		case in.Now.Sub(cmp.Or(u.LastActive, u.Since)) > recentWindow:
			continue
		}
		units = append(units, u)
	}
	slices.SortFunc(units, func(a, b health.Unit) int {
		if ra, rb := running(a), running(b); ra != rb {
			if ra {
				return -1
			}
			return 1
		}
		if c := b.LastActive.Compare(a.LastActive); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	lines = append(lines, fmt.Sprintf("会话（在跑 %d，最近 24 小时结束 %d）：", nRunning, len(units)-nRunning))
	unitsFrom := len(lines)
	times = make([]string, len(lines), len(lines)+len(units))
	tails = make([]string, len(lines), len(lines)+len(units))
	for i, u := range units {
		if i == snapshotMaxUnits {
			lines = append(lines, fmt.Sprintf("- …另有 %d 个，见 index.json", len(units)-i))
			times, tails = append(times, ""), append(tails, "")
			break
		}
		line, at, tail := unitLine(in, u)
		lines = append(lines, line)
		times, tails = append(times, at), append(tails, tail)
	}

	// The frame is textutil's: the session's log entry leaves the body out
	// by it (textutil.ElideSnapshots).
	head := textutil.SnapshotOpen + in.Now.Format("2006-01-02 15:04 MST") + "\">"
	const tail = textutil.SnapshotClose
	budget := snapshotMaxRunes - utf8.RuneCountInString(head) - utf8.RuneCountInString(tail) - 2
	// The kept lines are written whatever they take, the rest share what
	// they leave.
	keep := func(i int) bool {
		return slices.ContainsFunc(kept, func(r [2]int) bool { return i >= r[0] && i < r[1] })
	}
	for i, line := range lines {
		if keep(i) {
			budget -= utf8.RuneCountInString(line) + 1
		}
	}
	// The session lines come last, so the last line is one that may be cut.
	last := len(lines) - 1
	var b strings.Builder
	var keyLines, keyUnits []string
	b.WriteString(head + "\n")
	cut := 0
	for i, line := range lines {
		if keep(i) {
			b.WriteString(line + "\n")
			keyLines = append(keyLines, line)
			continue
		}
		if cut > 0 {
			cut++
			continue
		}
		bare := textutil.TruncateRunes(line+tails[i], snapshotLineRunes)
		line = textutil.TruncateRunes(line+times[i]+tails[i], snapshotLineRunes)
		n := utf8.RuneCountInString(line) + 1
		// A line with more after it leaves room for the cut notice.
		reserve := cutNoticeRunes
		if i == last {
			reserve = 0
		}
		if n > budget-reserve {
			cut = 1
			continue
		}
		budget -= n
		b.WriteString(line + "\n")
		if i >= unitsFrom {
			keyUnits = append(keyUnits, bare)
		} else {
			keyLines = append(keyLines, bare)
		}
	}
	if cut > 0 {
		notice := fmt.Sprintf("…（截断，另有 %d 行，见 index.json）", cut)
		b.WriteString(notice + "\n")
		keyUnits = append(keyUnits, notice)
	}
	b.WriteString(tail)
	slices.Sort(keyUnits)
	return b.String(), strings.Join(append(keyLines, keyUnits...), "\n")
}

// frontLine is a line of work as the snapshot lists it: its ID (what a
// front block names), its name, how many open items it has (left, said
// only when there are some), where it stands, the next step and who it
// waits on. The count follows the name: the line is cut at its end, and a
// count there would be the first thing lost. The sessions, decisions and
// the items themselves stay in fronts.json.
func frontLine(f front.Front, left int) string {
	line := "- [" + f.ID + "] " + f.Name
	if left > 0 {
		line += fmt.Sprintf("（未了 %d）", left)
	}
	if f.State != "" {
		line += "：" + f.State
	}
	if f.Next != "" {
		line += " → " + f.Next
	}
	// The Planner often writes the verb itself ("等客户确认").
	if w := strings.TrimSpace(strings.TrimPrefix(f.Waiting, "等")); w != "" {
		line += "（等 " + w + "）"
	}
	return line
}

// dispatchedLine is a session just dispatched as the snapshot lists it: its
// title and key, and the line of work it went on.
func dispatchedLine(d Dispatched) string {
	line := "- " + textutil.TruncateRunes(d.Title, dispatchedTitleRunes) + "（" + d.Key + "）"
	switch {
	case d.Front != "" && d.FrontName != "":
		line += " · 工作线 [" + d.Front + "] " + d.FrontName
	case d.Front != "":
		line += " · 工作线 [" + d.Front + "]"
	default:
		line += " · 没有挂工作线"
	}
	return line
}

// routineLine is a standing task as the snapshot lists it.
func routineLine(r Routine) string {
	line := "- [" + r.ID + "] " + r.Title + " · " + r.Schedule
	switch {
	case r.Paused:
		line += " · 已暂停"
	case r.Failed:
		line += " · 上次失败"
	case r.Result != "":
		line += " · 上次：" + r.Result
	}
	return line
}

// unchangedSnapshot stands for a snapshot whose body is the one the
// conversation got at since, so an unchanged fleet costs one line a message.
// It still carries now, as the full one's head does: the Planner has no
// other clock, and a promise's due time or a scout finding's age is reckoned
// from it.
func unchangedSnapshot(since, now time.Time) string {
	return `<naozhi-snapshot unchanged since="` + since.Format("15:04") + `" at="` + now.Format("2006-01-02 15:04 MST") + `"/>`
}

// promiseLines lists every promise by its ID, the due time after its text:
// the texts are cut so the lines fit promiseRunes, each to no less than
// promiseTextRunes, and each line to snapshotLineRunes.
func promiseLines(items []Promise, loc *time.Location) []string {
	heads, tails := make([]string, len(items)), make([]string, len(items))
	fixed, full := 0, 0
	for i, p := range items {
		heads[i] = "- [" + p.ID + "] "
		if !p.Due.IsZero() {
			tails[i] = "（到期 " + p.Due.In(loc).Format("01-02 15:04") + "）"
		}
		n := utf8.RuneCountInString(heads[i]) + utf8.RuneCountInString(tails[i]) + 1
		fixed += n
		full += min(n+utf8.RuneCountInString(p.Text), snapshotLineRunes+1)
	}
	text := snapshotLineRunes
	if full > promiseRunes {
		text = max(promiseTextRunes, (promiseRunes-fixed)/len(items))
	}
	out := make([]string, len(items))
	for i, p := range items {
		room := min(text, snapshotLineRunes-utf8.RuneCountInString(heads[i])-utf8.RuneCountInString(tails[i]))
		out[i] = heads[i] + textutil.TruncateRunes(p.Text, max(room, promiseTextRunes)) + tails[i]
	}
	return out
}

// conclusionRunes caps a session's conclusion in its snapshot line, which
// the line's own cap may cut further.
const conclusionRunes = 60

// unitLine is u's line in the snapshot, the time that follows it ("" for
// none) and what follows that: its latest report's conclusion ("" for
// none), last, so the line's cap cuts it first.
func unitLine(in snapshotInput, u health.Unit) (line, at, tail string) {
	// The Planner calls a session by its title or name; the key is for
	// looking it up.
	var label, cross string
	if in.Label != nil {
		label = in.Label(u.ID)
	}
	if in.Name != nil {
		cross = in.Name(u.ID)
	}
	name := u.ID
	switch {
	case label != "" && cross != "":
		name = label + "（名字 " + cross + "，" + u.ID + "）"
	case label != "" || cross != "":
		name = label + cross + "（" + u.ID + "）"
	}
	state := cmp.Or(stateNames[u.State], string(u.State))
	// How many tasks are open is in the line, a change the Planner hears
	// of; their latest progress is a time, left out of the comparison.
	switch {
	case u.BackgroundN > 0 && u.State == health.Idle:
		state = fmt.Sprintf("后台中 · %d", u.BackgroundN)
	case u.BackgroundN > 0:
		state += fmt.Sprintf(" · 后台 %d", u.BackgroundN)
	}
	line = "- " + name + " [" + state
	if u.ErrClass != "" {
		line += "·" + string(u.ErrClass)
	}
	line += "]"
	if u.Workspace != "" {
		ws := u.Workspace
		if in.Workspace != nil {
			ws = cmp.Or(in.Workspace(u.Workspace), ws)
		}
		line += " 工作区 " + ws
	}
	if !u.LastActive.IsZero() {
		at = " · 最后输出 " + u.LastActive.In(in.Now.Location()).Format("01-02 15:04")
	}
	if u.BackgroundN > 0 && !u.BackgroundProgress.IsZero() {
		at += " · 后台最近进度 " + u.BackgroundProgress.In(in.Now.Location()).Format("01-02 15:04")
	}
	if in.Conclusion != nil {
		if c := in.Conclusion(u.ID); c != "" {
			// The session's words: quoted as data (textutil.QuoteData).
			tail = " · 结论" + textutil.QuoteData(textutil.TruncateRunes(c, conclusionRunes))
		}
	}
	return line, at, tail
}
