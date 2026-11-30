package agent

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/textutil"
)

// Snapshot budget (§15.24): the block rides before every message of the
// user's, so it holds what a reply's action blocks name (a line's ID, a
// promise's, a standing task's, the keys of the sessions just dispatched) and
// where each thing stands in a line; the rest is in the files the Planner
// reads (fronts.json, promises.json, index.json).
//
// Every text of the ledger in it is quoted as data (quoted): the back writes
// a line's state from what sessions said, a promise may come of a meeting's
// notes, and the front that reads them has a session's own tools (D149). A
// quote can neither close the block nor pass for the gateway's words.
const (
	// snapshotMaxRunes is the whole block's cap. What does not fit gives way
	// from the least needed up (renderSnapshotKey), each cut said in a line.
	snapshotMaxRunes  = 1200
	snapshotLineRunes = 100
	// snapshotPromises is how many promises are listed, the soonest due, and
	// promiseLineRunes the cap of each one's line: enough to tell it by, so
	// the three leave the lines of work their room.
	snapshotPromises = 3
	promiseLineRunes = 60
	// stateMinRunes is the least of a line of work's state worth its place:
	// squeezed under it, the line goes without.
	stateMinRunes = 8
	// dispatchedLineRunes caps a dispatched session's line. With dispatchedMax
	// of them the section stays inside the block's cap, so it is never cut:
	// the snapshot is the one place the front is told their keys.
	dispatchedLineRunes = 90
	// waitingRunes caps who a line waits on within its line.
	waitingRunes = 24
	// snapshotTopics is how many topics lately dispatched are listed, and
	// topicTitleRunes what is kept of the title that tells each one by.
	snapshotTopics  = 5
	topicTitleRunes = 12
)

// Promise is one open promise (PR ⑫); ID is what a status block names.
type Promise struct {
	ID   string
	Text string
	Due  time.Time // zero when it has no due time
	// Mine marks the user's own to-do, which the snapshot says of it: it is
	// not the Planner's to keep, and its due time wakes nobody.
	Mine bool
}

// Routine is one standing task (a cron job) as the snapshot lists it
// (§15.17, D131); ID is what a routine block names to switch it.
type Routine struct {
	ID       string
	Title    string
	Schedule string
	Paused   bool
	// Failed is a last run that ended in an error.
	Failed bool
}

// Topic is a topic the Planner's dispatches named in the last thirty days
// (planner/habit, §15.24 D152): N of them, the latest titled Title.
type Topic struct {
	Name  string
	Title string
	N     int
}

// snapshotInput is what one snapshot is rendered from; a section with
// nothing in it is left out.
type snapshotInput struct {
	Now      time.Time
	Promises []Promise
	// Fronts are the lines of work in progress, the latest updated first,
	// and Routines the standing tasks (§15.17).
	Fronts   []front.Front
	Routines []Routine
	// Items are the ledger's open items (§15.23, D143), each with the open
	// line it shows under, "" for none: a line says how many it has.
	Items []front.Item
	// Dispatched are the sessions the front dispatched that no snapshot
	// listed yet.
	Dispatched []Dispatched
	// Topics are the topics lately dispatched, the latest used first: a
	// dispatch of the same kind is to carry the same one.
	Topics []Topic
}

// quoted is s on one line, cut to max runes, as data (textutil.QuoteData): a
// text with a line break in it would start a line of its own in the block.
func quoted(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > max {
		// One rune for the cut, so a line keeps to the cap it was given.
		s = string([]rune(s)[:max-1]) + "…"
	}
	return textutil.QuoteData(s)
}

// quoteRunes is what the quote marks take of a line.
const quoteRunes = 2

// section is one part of the snapshot: its heading, its lines, and what
// stands for the lines that did not fit (rest of them left out).
type section struct {
	head  string
	lines []string
	// tight is the lines again for a room they did not fit, each giving up
	// what it can spare; nil when a line has nothing to spare.
	tight func(room int) []string
	// cut is the line said for rest lines left out; gone the one line that
	// stands for the section when not even its heading and a cut line fit.
	cut  func(rest int) string
	gone string
}

// oneLine is s as the one line standing for it, "" staying none.
func (s section) oneLine() section { return section{head: s.gone, gone: s.gone} }

// How a section came out of fit: whole, with every line but less of each
// (tightened), or with lines left out (short).
const (
	fitWhole = iota
	fitTight
	fitShort
)

// renderSnapshot renders the deterministic <naozhi-snapshot> block the
// gateway puts before each user message: the same input gives the same
// bytes, never more than snapshotMaxRunes.
func renderSnapshot(in snapshotInput) string {
	full, _ := renderSnapshotKey(in)
	return full
}

// renderSnapshotKey is renderSnapshot and what of it a later one is
// compared with: its lines without the time it was rendered at.
func renderSnapshotKey(in snapshotInput) (full, key string) {
	// The frame is textutil's: the session's log entry leaves the body out
	// by it (textutil.ElideSnapshots).
	head := textutil.SnapshotOpen + in.Now.Format("2006-01-02 15:04 MST") + "\">"
	const tail = textutil.SnapshotClose
	budget := snapshotMaxRunes - utf8.RuneCountInString(head) - utf8.RuneCountInString(tail) - 1

	// The sessions just dispatched fit whole (dispatchedLineRunes). Of the
	// rest, what gives way first is the standing tasks, then the lines of
	// work's states, then the promises' texts, and only then a line of work:
	// its ID is what the front names it by in a dispatch, and one it cannot
	// see it would open a second time.
	dispatched, promises, fronts, routines := dispatchedSection(in), promiseSection(in), frontSection(in), routineSection(in)
	lines, how := layout(budget, dispatched, promises, fronts, routines)
	// A line of work left out with the promises' texts still listed: those
	// go first, and with them what is needed less.
	if how[2] == fitShort && len(promises.lines) > 0 {
		lines, _ = layout(budget, dispatched, promises.oneLine(), fronts, routines.oneLine())
	}
	// The topics take what the rest left, the least lately used going first:
	// a dispatch that names a new one where an old one would do only counts
	// apart.
	if line := topicLine(in.Topics, budget-total(lines)); line != "" {
		lines = append(lines, line)
	}
	body := strings.Join(lines, "\n")
	if body != "" {
		body += "\n"
	}
	return head + "\n" + body + tail, body
}

// topicLine lists the topics lately dispatched on one line, as many of the
// first snapshotTopics as fit room: each one's name, how many times, and the
// latest's title, quoted as the ledger's texts are. "" when none fits.
func topicLine(topics []Topic, room int) string {
	const head = "派活用过的 topic（近 30 天的次数；同类的事再用同一个）："
	var parts []string
	for _, t := range topics[:min(len(topics), snapshotTopics)] {
		parts = append(parts, fmt.Sprintf("%s ×%d%s", t.Name, t.N, quoted(t.Title, topicTitleRunes)))
	}
	for n := len(parts); n > 0; n-- {
		if line := head + strings.Join(parts[:n], "、"); runes(line) <= room {
			return line
		}
	}
	return ""
}

// layout is the sections' lines as they fit budget, in order, and how each
// came out. A section takes what it needs of what the ones before left, less
// the one line each later one can shrink to; once one did not fit whole, the
// later ones, each needed less, are their one line.
func layout(budget int, secs ...section) (lines []string, how []int) {
	how = make([]int, len(secs))
	squeezed := false
	for i, s := range secs {
		if s.head == "" {
			continue
		}
		room := budget
		for _, later := range secs[i+1:] {
			if later.head != "" {
				room -= runes(later.gone)
			}
		}
		out, got := []string{s.gone}, fitShort
		if !squeezed {
			out, got = fit(s, room)
		}
		how[i] = got
		squeezed = squeezed || got != fitWhole
		budget -= total(out)
		lines = append(lines, out...)
	}
	return lines, how
}

// runes is what line takes of the budget, its newline included.
func runes(line string) int { return utf8.RuneCountInString(line) + 1 }

// total is what lines take of the budget.
func total(lines []string) int {
	n := 0
	for _, l := range lines {
		n += runes(l)
	}
	return n
}

// fit is s's lines as they fit room: all of them; all of them tightened; its
// heading, the first of them and the cut line; or, with room for none, the
// one line standing for it.
func fit(s section, room int) ([]string, int) {
	room -= runes(s.head)
	lines := s.lines
	if total(lines) <= room {
		return append([]string{s.head}, lines...), fitWhole
	}
	if s.tight != nil {
		if lines = s.tight(room); total(lines) <= room {
			return append([]string{s.head}, lines...), fitTight
		}
	}
	for n := len(lines) - 1; n > 0; n-- {
		if rest := s.cut(len(lines) - n); total(lines[:n])+runes(rest) <= room {
			return append(append([]string{s.head}, lines[:n]...), rest), fitShort
		}
	}
	return []string{s.gone}, fitShort
}

// dispatchedSection lists the sessions just dispatched: a dispatch that went
// through starts no turn of the front's, so here is where it reads their
// keys.
func dispatchedSection(in snapshotInput) section {
	if len(in.Dispatched) == 0 {
		return section{}
	}
	n := len(in.Dispatched)
	s := section{
		head: fmt.Sprintf("上一轮派出的（%d，各自的 key 与所在的事）：", n),
		// Not reached while a line keeps to its cap; what it leaves out stays
		// for the next snapshot (listedDispatched).
		cut:  func(rest int) string { return fmt.Sprintf("- …另有 %d 个下一份快照再列", rest) },
		gone: fmt.Sprintf("上一轮派出的：%d 个，下一份快照再列", n),
	}
	for _, d := range in.Dispatched {
		s.lines = append(s.lines, dispatchedLine(d))
	}
	return s
}

// dispatchedLine is a session just dispatched: its title, its key and the
// line of work it went on. The title gives way to the cap, the key never.
func dispatchedLine(d Dispatched) string {
	tail := dispatchedMark(d.Key) + "· 没挂到事上"
	if d.Front != "" {
		tail = dispatchedMark(d.Key) + "· [" + d.Front + "]"
	}
	room := max(dispatchedLineRunes-2-quoteRunes-utf8.RuneCountInString(tail), 8)
	return "- " + quoted(d.Title, room) + tail
}

// dispatchedMark is how a dispatched session's key stands in its line.
func dispatchedMark(key string) string { return "（" + key + "）" }

// listedDispatched are those of ds the snapshot full lists: by their own
// lines, whole, as a key may also stand in a text of the ledger quoted on
// another.
func listedDispatched(full string, ds []Dispatched) []Dispatched {
	var out []Dispatched
	for _, d := range ds {
		if strings.Contains(full, "\n"+dispatchedLine(d)+"\n") {
			out = append(out, d)
		}
	}
	return out
}

// promiseMine is what the snapshot says of the user's own to-do among the
// promises: the meetings' to-dos carry dates and would otherwise read as
// what the Planner has promised and is to keep.
const promiseMine = "用户的待办"

// promiseSection says how many promises are open and lists the soonest due:
// the rest, undated ones last, are in promises.json.
func promiseSection(in snapshotInput) section {
	n := len(in.Promises)
	if n == 0 {
		return section{}
	}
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
	s := section{
		head: fmt.Sprintf("承诺（未完成 %d）：", n),
		cut:  func(int) string { return "- …其余见 promises.json" },
		gone: fmt.Sprintf("承诺：未完成 %d 条，见 promises.json", n),
	}
	if n > snapshotPromises {
		// No count of the lines below: fewer are listed when they are cut.
		s.head = fmt.Sprintf("承诺（未完成 %d，下面是最近到期的，其余见 promises.json）：", n)
		items = items[:snapshotPromises]
	}
	for _, p := range items {
		var notes []string
		if p.Mine {
			notes = append(notes, promiseMine)
		}
		if !p.Due.IsZero() {
			notes = append(notes, "到期 "+p.Due.In(in.Now.Location()).Format("01-02 15:04"))
		}
		tail := ""
		if len(notes) > 0 {
			tail = "（" + strings.Join(notes, "，") + "）"
		}
		lead := "- [" + p.ID + "]"
		room := max(promiseLineRunes-quoteRunes-utf8.RuneCountInString(lead)-utf8.RuneCountInString(tail), 8)
		s.lines = append(s.lines, lead+quoted(p.Text, room)+tail)
	}
	return s
}

// frontSection lists the lines of work in progress, one line each. The open
// items the project patrol filed are not counted: the page lists those apart
// (其他 · 巡查). The page's row adds the promises listed under the line to
// its count; here those are in the promise section, so the two counts
// differ by them.
func frontSection(in snapshotInput) section {
	left := map[string]int{}
	for _, it := range in.Items {
		if it.From != front.FromPatrol {
			left[it.Front]++
		}
	}
	if len(in.Fronts) == 0 && left[""] == 0 {
		return section{}
	}
	n := len(in.Fronts)
	s := section{
		head: fmt.Sprintf("进行中的事（%d）：", n),
		cut:  func(rest int) string { return fmt.Sprintf("- …另有 %d 件没列出，见 fronts.json", rest) },
		gone: fmt.Sprintf("进行中的事：%d 件，见 fronts.json", n),
	}
	// The lines with at most state runes of each one's state.
	lines := func(state int) []string {
		var out []string
		for _, f := range in.Fronts {
			out = append(out, frontLine(f, left[f.ID], state))
		}
		if loose := left[""]; loose > 0 {
			// Counted as a line of the section, so cut with them: the cut
			// line names fronts.json, where these are too.
			out = append(out, fmt.Sprintf("- 没挂到事上的未了事项：%d 条（见 fronts.json 的 items）", loose))
		}
		return out
	}
	s.lines = lines(snapshotLineRunes)
	// Every state gives way alike, down to none, before a line is left out.
	s.tight = func(room int) []string {
		// The longest state that fits: a shorter one never takes more.
		const longest = snapshotLineRunes - 1
		i := sort.Search(longest-stateMinRunes+1, func(i int) bool { return total(lines(longest-i)) <= room })
		if state := longest - i; state >= stateMinRunes {
			return lines(state)
		}
		return lines(0)
	}
	if left[""] > 0 {
		s.cut = func(rest int) string { return fmt.Sprintf("- …另有 %d 行没列出，见 fronts.json", rest) }
	}
	return s
}

// frontLine is a line of work as the snapshot lists it: its ID (what a front
// block and a dispatch name), its name, where it stands, who it waits on and
// how many open items it has (left, said only when there are some). The
// state gives way: to the line's cap, and to state runes when the section is
// squeezed, left out under stateMinRunes; the rest of the line does not. The
// next step, the sessions, the decisions and the items themselves stay in
// fronts.json.
func frontLine(f front.Front, left, state int) string {
	lead := "- [" + f.ID + "]" + quoted(f.Name, front.NameRunes)
	tail := ""
	// The Planner often writes the verb itself ("等客户确认").
	if w := strings.TrimSpace(strings.TrimPrefix(f.Waiting, "等")); w != "" {
		tail = "（等" + quoted(w, waitingRunes) + "）"
	}
	if left > 0 {
		tail += fmt.Sprintf(" · 未了 %d", left)
	}
	if f.State == "" || state < stateMinRunes {
		return lead + tail
	}
	room := max(snapshotLineRunes-1-quoteRunes-utf8.RuneCountInString(lead)-utf8.RuneCountInString(tail), stateMinRunes)
	return lead + "：" + quoted(f.State, min(room, state)) + tail
}

// routineSection lists the standing tasks by the IDs a routine block names.
func routineSection(in snapshotInput) section {
	n := len(in.Routines)
	if n == 0 {
		return section{}
	}
	s := section{
		head: fmt.Sprintf("例行任务（%d）：", n),
		cut:  func(rest int) string { return fmt.Sprintf("- …另有 %d 个没列出，见“自动化”", rest) },
		gone: fmt.Sprintf("例行任务：%d 个，没列出", n),
	}
	for _, r := range in.Routines {
		s.lines = append(s.lines, routineLine(r))
	}
	return s
}

// routineLine is a standing task as the snapshot lists it.
func routineLine(r Routine) string {
	tail := " · " + r.Schedule
	switch {
	case r.Paused:
		tail += " · 已暂停"
	case r.Failed:
		tail += " · 上次失败"
	}
	lead := "- [" + r.ID + "]"
	room := max(snapshotLineRunes-quoteRunes-utf8.RuneCountInString(lead)-utf8.RuneCountInString(tail), 8)
	return lead + quoted(r.Title, room) + tail
}

// unchangedSnapshot stands for a snapshot whose body is the one the
// conversation got at since, so an unchanged ledger costs one line a message.
// It still carries now, as the full one's head does: the Planner has no
// other clock, and a promise's due time or a scout finding's age is reckoned
// from it.
func unchangedSnapshot(since, now time.Time) string {
	return `<naozhi-snapshot unchanged since="` + since.Format("15:04") + `" at="` + now.Format("2006-01-02 15:04 MST") + `"/>`
}
