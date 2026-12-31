package planner

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/history"
	"github.com/naozhi/naozhi/internal/notify"
	"github.com/naozhi/naozhi/internal/planner/action"
	"github.com/naozhi/naozhi/internal/planner/custody"
	"github.com/naozhi/naozhi/internal/planner/note"
	"github.com/naozhi/naozhi/internal/sessionkey"
)

// talk.go — what the conversation of a line of work is made of (planner RFC
// §15.24 ②): the milestones of its sessions' records, merged by time. No
// I/O here; fronts_talk.go reads the records and serves the pages.

// Kinds of a TalkEntry. Values are wire-stable.
const (
	// TalkUser is what the user said in the session.
	TalkUser = "user"
	// TalkBrief is the first message of a session the Planner dispatched:
	// the Planner's words to the session, never the user's bubble.
	TalkBrief = "brief"
	// TalkRelay is the user's decision the Planner passed on to the
	// session, in the gateway's envelope (D98).
	TalkRelay = "relay"
	// TalkReply is the last reply of a turn.
	TalkReply = "reply"
	// TalkReport is the last reply of a dispatched session's turn that ends
	// in its report block. A reply too long for the record to keep whole
	// (TalkEntry.Cut) loses the block with its tail and reads as TalkReply.
	TalkReport = "report"
	// TalkAsk is a question card the session put to the user.
	TalkAsk = "ask"
	// TalkAnswer is the answer custody gave a question card by its
	// recommended option, on the user's behalf: the card then says what
	// was picked, with the way to take it back.
	TalkAnswer = "answer"
	// TalkNote is a side note the Planner wrote on the session.
	TalkNote = "note"
	// TalkHanded is what the user said to the line when none of its
	// sessions could take a message: the gateway handed it to the Planner
	// with the line named. It is of no session (Key is ""), and its words
	// are Text.
	TalkHanded = "handed"
	// TalkQuestion is the Planner's question to the user about the line (an
	// ask block naming it, D151): the card "要你处理" lists, answered there
	// or here. It is of no session (Key is ""); Item is the inbox item, as
	// it stands when read — open, or closed with the answer picked.
	TalkQuestion = "question"
)

// TalkEntry is one milestone of a line's conversation: an entry of one of
// its sessions' records, or a note on one. Key names the session, which a
// record's entry does not; Title is how the user reads it.
type TalkEntry struct {
	Key   string `json:"key"`
	Title string `json:"title,omitempty"`
	Kind  string `json:"kind"`
	// Time (unix ms) is the entry's own, the order of the conversation.
	Time int64 `json:"time"`
	// Event is the record's entry, for every kind but TalkNote.
	Event *clievent.EventEntry `json:"event,omitempty"`
	// Cut says the record kept only the head of the entry's text
	// (clievent.EventDetailMaxRunes): what is shown is not all that was
	// said, and a report block at the end of a long reply is gone with the
	// rest. The session's digest and its own view have the whole.
	Cut bool `json:"cut,omitempty"`
	// Report is the report a TalkReport's block reads as; nil when the
	// record kept too little of the reply for the block to parse.
	Report *action.Report `json:"report,omitempty"`
	// Note is the Planner's note of a TalkNote.
	Note *note.Note `json:"note,omitempty"`
	// Text is the user's words of a TalkHanded.
	Text string `json:"text,omitempty"`
	// Item is the inbox item of a TalkQuestion.
	Item *notify.Item `json:"item,omitempty"`

	// closed is Milestone.Closed.
	closed int64
}

// Milestone is one entry of a session's record that a line's conversation
// shows.
type Milestone struct {
	Kind   string
	Entry  clievent.EventEntry
	Report *action.Report
	// Closed (unix ms) is, for a turn's last reply, the time of what made
	// it so: the turn's result, or the message that came next. Until then
	// the text was no milestone, so a reader who has everything up to a
	// time after the reply's own may still not have it. 0 for a reply the
	// record's end closed, and for every other kind.
	Closed int64
}

// injectedUserRE is a "user" entry the CLI or the gateway wrote into the
// transcript rather than anyone saying it; the dashboard hides the same
// (event_render.js shouldHideEvent).
var injectedUserRE = regexp.MustCompile(`^<(task-notification|system-reminder|local-command(?:-[a-z]+)?|command-name|available-deferred-tools)[\s>]`)

// said is what a "user" entry says as the dashboard reads it.
func said(e clievent.EventEntry) string { return cmp.Or(e.Detail, e.Summary) }

// injected reports whether "user" entry e is nobody's words: injected
// system text, or the CLI's own marker of an interrupt.
func injected(e clievent.EventEntry) bool {
	raw := said(e)
	return injectedUserRE.MatchString(raw) || raw == "[Request interrupted by user]" || raw == "[Request interrupted by user for tool use]"
}

// reportFenceRE is the line a report block opens with.
var reportFenceRE = regexp.MustCompile("(?m)^\\s*```+\\s*" + action.ReportFence + "\\s*$")

// reply is text entry e as a turn's last reply, closed at closed: a report
// when the session is one the Planner dispatched and the reply carries its
// report block. The record keeps only the head of a long reply
// (clievent.EventDetailMaxRunes), so a block may be cut short: it is still
// a report, with nothing parsed of it. Any other session writes no report;
// one that quotes the block is talking about it.
func reply(e clievent.EventEntry, closed int64, dispatched bool) Milestone {
	m := Milestone{Kind: TalkReply, Entry: e, Closed: closed}
	if !dispatched {
		return m
	}
	text := said(e)
	if rep, _, ok, _ := action.ParseReport(text); ok {
		m.Kind, m.Report = TalkReport, &rep
	} else if strings.Contains(text, action.ReportFence) && reportFenceRE.MatchString(text) {
		m.Kind = TalkReport
	}
	return m
}

// cutMark is what a text cut to its cap ends in (textutil.TruncateRunes).
const cutMark = "..."

// cut reports whether the record kept only the head of e's text: it ends
// in the mark right at a cap. A reply is kept to history.DetailMaxRunes
// (clievent.EventDetailMaxRunes where an older reader wrote it), anything
// else to clievent.EventDetailMaxRunes; a text under its cap that happens
// to end in "..." is whole.
func cut(e clievent.EventEntry) bool {
	if !strings.HasSuffix(e.Detail, cutMark) {
		return false
	}
	n := utf8.RuneCountInString(e.Detail) - utf8.RuneCountInString(cutMark)
	return n == clievent.EventDetailMaxRunes || (e.Type == clievent.KindText && n == history.DetailMaxRunes)
}

// Milestones picks from entries, one session's record oldest first, what a
// line's conversation shows of it:
//
//   - what the user said (a "user" entry of no source), the first message of
//     a dispatched session (source planner, TalkBrief), a decision the
//     Planner relayed (source relay) and the answer custody gave a question
//     card by its recommended option (TalkAnswer: the user sees what was
//     picked for them); custody's other messages and text injected into
//     the transcript are no one's words and are left out;
//   - the last reply of each turn: the last "text" entry before the turn's
//     "result", or before the next "user" entry when the turn left no
//     result; a report when it carries the report block of a session the
//     Planner dispatched (dispatched);
//   - each question card.
//
// Tool calls, thinking, the replies before a turn's last and the system
// lines are not milestones. open says a turn may still run at the record's
// end: the last text after the last turn boundary is then not judged yet,
// and pending is its time (unix ms, 0 for none) — once the turn ends it
// shows as that turn's last reply, at that time. With open false the record
// ends there and the text is the last reply.
//
// What an entry is depends only on the entries after it, so a record read
// from any point on gives the same milestones for the part read.
func Milestones(entries []clievent.EventEntry, open, dispatched bool) (out []Milestone, pending int64) {
	type picked struct {
		at int
		m  Milestone
	}
	var ms []picked
	last := -1 // the latest text since the last turn boundary
	flush := func(closed int64) {
		if last >= 0 {
			ms = append(ms, picked{last, reply(entries[last], closed, dispatched)})
			last = -1
		}
	}
	for i, e := range entries {
		switch e.Type {
		case clievent.KindText:
			last = i
		case clievent.KindResult:
			flush(e.Time)
		case clievent.KindAskQuestion:
			ms = append(ms, picked{i, Milestone{Kind: TalkAsk, Entry: e}})
		case clievent.KindUser:
			flush(e.Time)
			if injected(e) {
				continue
			}
			switch e.Source {
			case "":
				ms = append(ms, picked{i, Milestone{Kind: TalkUser, Entry: e}})
			case clievent.SourcePlanner:
				ms = append(ms, picked{i, Milestone{Kind: TalkBrief, Entry: e}})
			case clievent.SourceRelay:
				ms = append(ms, picked{i, Milestone{Kind: TalkRelay, Entry: e}})
			case clievent.SourceCustody:
				if e.CustodyReason == string(custody.ReasonSuggested) {
					ms = append(ms, picked{i, Milestone{Kind: TalkAnswer, Entry: e}})
				}
			}
		}
	}
	if last >= 0 {
		if open {
			pending = entries[last].Time
		} else {
			flush(0)
		}
	}
	// A question card comes before the reply that ends its turn.
	slices.SortStableFunc(ms, func(a, b picked) int { return cmp.Compare(a.at, b.at) })
	out = make([]Milestone, len(ms))
	for i, p := range ms {
		out[i] = p.m
	}
	return out, pending
}

// talkRecord is one session of a line as read for a page of its
// conversation.
type talkRecord struct {
	key, title string
	Record
}

// talkView is the merged milestones of the records read.
type talkView struct {
	// entries are every milestone and note read, oldest first.
	entries []TalkEntry
	// floor (unix ms) is how far back the merge is whole: a record read in
	// part says nothing of what came before its first entry, so only the
	// entries later than floor are a complete conversation. 0 when every
	// record was read to its start.
	floor int64
	// pending (unix ms) is the earliest reply not judged yet (Milestones),
	// 0 for none.
	pending int64
}

// mergeTalk merges the milestones of recs with notes, with said, the
// user's words to the line handed to the Planner, and with asked, the
// Planner's questions about the line, each at the time it was asked, oldest
// first; entries of one time keep the order of recs, and of one record its
// own.
func mergeTalk(recs []talkRecord, notes []note.Note, said []note.Said, asked []notify.Item) talkView {
	var v talkView
	titles := map[string]string{}
	for _, rec := range recs {
		titles[rec.key] = rec.title
		if rec.More && len(rec.Entries) > 0 {
			v.floor = max(v.floor, rec.Entries[0].Time)
		}
		ms, pending := Milestones(rec.Entries, rec.Running, sessionkey.IsTaskKey(rec.key))
		if pending > 0 && (v.pending == 0 || pending < v.pending) {
			v.pending = pending
		}
		for _, m := range ms {
			e := m.Entry
			v.entries = append(v.entries, TalkEntry{Key: rec.key, Title: rec.title, Kind: m.Kind, Time: e.Time, Event: &e, Cut: cut(e), Report: m.Report, closed: m.Closed})
		}
	}
	for _, n := range notes {
		v.entries = append(v.entries, TalkEntry{Key: n.Key, Title: titles[n.Key], Kind: TalkNote, Time: n.Time.UnixMilli(), Note: &n})
	}
	for _, s := range said {
		v.entries = append(v.entries, TalkEntry{Kind: TalkHanded, Time: s.Time.UnixMilli(), Text: s.Text})
	}
	for _, it := range asked {
		v.entries = append(v.entries, TalkEntry{Kind: TalkQuestion, Time: it.Created.UnixMilli(), Item: &it})
	}
	slices.SortStableFunc(v.entries, func(a, b TalkEntry) int { return cmp.Compare(a.Time, b.Time) })
	return v
}

// talkPage is one page of a conversation.
type talkPage struct {
	entries []TalkEntry
	// more says an earlier page remains, before its cursor: the time to
	// ask the page before (0 with no earlier page).
	more   bool
	before int64
	// short says the page has fewer than limit entries while records read
	// in part hold it back: reading them deeper may fill it.
	short bool
}

// pageBefore is the latest limit entries of v before the cursor before (0
// for the latest), within the part of the conversation that is whole (later
// than v.floor). Entries of one time are never split between two pages: a
// cursor is a time, and the page before it starts strictly earlier.
func pageBefore(v talkView, before int64, limit int) talkPage {
	es := v.entries
	lo, _ := slices.BinarySearchFunc(es, v.floor+1, func(e TalkEntry, t int64) int { return cmp.Compare(e.Time, t) })
	hi := len(es)
	if before > 0 {
		hi, _ = slices.BinarySearchFunc(es, before, func(e TalkEntry, t int64) int { return cmp.Compare(e.Time, t) })
	}
	if hi < lo {
		hi = lo
	}
	es = es[lo:hi]
	held := v.floor > 0
	if len(es) > limit {
		cut := len(es) - limit
		for cut > 0 && es[cut-1].Time == es[cut].Time {
			cut--
		}
		if cut > 0 {
			return talkPage{entries: es[cut:], more: true, before: es[cut].Time}
		}
	}
	p := talkPage{entries: es, more: held, short: held && len(es) < limit}
	if held {
		// What is at the floor's own time may be cut mid-millisecond; the
		// page before takes it whole.
		p.before = v.floor + 1
	}
	return p
}

// pageAfter is the entries of v from after on (the mark of an earlier
// answer, re-admitted: the caller drops what it has), oldest first, at most
// limit of them (entries of one time stay together, and the page always
// goes past the mark's own time). more says later ones were left for the
// next ask, from next (the time of the last one given).
func pageAfter(v talkView, after int64, limit int) (entries []TalkEntry, more bool, next int64) {
	es := v.entries
	lo, _ := slices.BinarySearchFunc(es, after, func(e TalkEntry, t int64) int { return cmp.Compare(e.Time, t) })
	es = es[lo:]
	if len(es) <= limit {
		return es, false, 0
	}
	// The mark is re-admitted, so a page that ends at the mark's own time
	// would be asked for again and again: it goes on past it.
	cut := limit
	for cut < len(es) && (es[cut].Time == es[cut-1].Time || es[cut-1].Time <= after) {
		cut++
	}
	if cut == len(es) {
		return es, false, 0
	}
	return es[:cut], true, es[cut-1].Time
}

// lateReplies are the entries of v from before after that a reader with
// everything up to after may not have as they stand now. The replies whose
// turn ended at after or later, and the ones the record's end closed (a
// session that stopped with no result): they are found only in records read
// from before after, which is what a caller's hold is for (fronts_talk.go),
// at most one per record, a turn's last reply before after whose turn ended
// since. And the Planner's questions that closed at after or later: the
// reader has the card open, and takes it again closed, with its answer.
func lateReplies(v talkView, after int64) []TalkEntry {
	var out []TalkEntry
	for _, e := range v.entries {
		if e.Time >= after {
			break
		}
		switch {
		case (e.Kind == TalkReply || e.Kind == TalkReport) && (e.closed == 0 || e.closed >= after),
			e.Kind == TalkQuestion && e.Item.State == notify.StateClosed && e.Item.ClosedAt.UnixMilli() >= after:
			out = append(out, e)
		}
	}
	return out
}
