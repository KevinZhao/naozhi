package planner

import (
	"slices"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/planner/note"
)

// ev is a record's entry at ms.
func ev(ms int64, typ, text string) clievent.EventEntry {
	return clievent.EventEntry{UUID: typ + "-" + text, Time: ms, Type: typ, Summary: text, Detail: text}
}

// from is a "user" entry not typed by the user.
func from(e clievent.EventEntry, source string) clievent.EventEntry {
	e.Source = source
	return e
}

// kinds is ms as "kind:text".
func kinds(ms []Milestone) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.Kind + ":" + m.Entry.Summary
	}
	return out
}

// What a line's conversation shows of one session: what the user said, the
// dispatch's first message as the Planner's, a relayed decision, each
// turn's last reply (a report when it ends in the block), the question
// cards. Tool calls, earlier replies, custody's messages and injected text
// are left out.
func TestMilestones(t *testing.T) {
	report := "对完了，差额 3 元。\n\n```naozhi-report\n{\"state\":\"done\",\"summary\":\"对完了\"}\n```"
	entries := []clievent.EventEntry{
		from(ev(10, clievent.KindUser, "核对十月账单"), clievent.SourcePlanner),
		ev(11, clievent.KindThinking, "想"),
		ev(12, clievent.KindText, "先看一下目录"),
		ev(13, clievent.KindToolUse, "Bash"),
		ev(14, clievent.KindText, "账单在这里，开始核对"),
		ev(15, clievent.KindAskQuestion, "按哪个币种？"),
		ev(16, clievent.KindText, "按人民币核对完了"),
		ev(17, clievent.KindResult, "done"),
		// A background task's notice starts a turn nobody asked for.
		ev(20, clievent.KindUser, "<task-notification>\n<task-id>b1</task-id>"),
		ev(21, clievent.KindText, "后台任务跑完了，结果一致"),
		ev(22, clievent.KindResult, "done"),
		ev(30, clievent.KindUser, "那几台还在吗"),
		ev(31, clievent.KindText, "还在"),
		// The turn left no result: the next message closes it.
		from(ev(40, clievent.KindUser, "继续"), clievent.SourceCustody),
		ev(41, clievent.KindText, "接着做"),
		ev(42, clievent.KindResult, "done"),
		from(ev(50, clievent.KindUser, "<naozhi-relay>用户说：拆</naozhi-relay>"), clievent.SourceRelay),
		ev(51, clievent.KindSystem, "api_retry"),
		ev(52, clievent.KindText, report),
		ev(53, clievent.KindResult, "done"),
		ev(60, clievent.KindUser, "[Request interrupted by user]"),
		ev(61, clievent.KindUser, "再看一眼"),
		ev(62, clievent.KindText, "在看"),
		ev(63, clievent.KindToolUse, "Read"),
	}
	want := []string{
		"brief:核对十月账单",
		"ask:按哪个币种？",
		"reply:按人民币核对完了",
		"reply:后台任务跑完了，结果一致",
		"user:那几台还在吗",
		"reply:还在",
		"reply:接着做",
		"relay:<naozhi-relay>用户说：拆</naozhi-relay>",
		"report:" + report,
		"user:再看一眼",
	}

	// A turn still runs at the end: its last text so far is not judged.
	ms, pending := Milestones(entries, true)
	if got := kinds(ms); !slices.Equal(got, want) {
		t.Fatalf("milestones = %q\nwant %q", got, want)
	}
	if pending != 62 {
		t.Errorf("pending = %d, want the text not judged yet (62)", pending)
	}
	if rep := ms[8].Report; rep == nil || rep.State != "done" || rep.Summary != "对完了" {
		t.Errorf("report = %+v", rep)
	}
	// The record ends there: the text is the last reply.
	ms, pending = Milestones(entries, false)
	if got := kinds(ms); !slices.Equal(got, append(slices.Clone(want), "reply:在看")) || pending != 0 {
		t.Errorf("closed record: milestones = %q, pending %d", got, pending)
	}

	// Read from any point on, the part read gives the same milestones.
	for from := range entries {
		got, _ := Milestones(entries[from:], true)
		var tail []string
		for _, m := range ms[:len(ms)-1] {
			if m.Entry.Time >= entries[from].Time {
				tail = append(tail, m.Kind+":"+m.Entry.Summary)
			}
		}
		if !slices.Equal(kinds(got), tail) && (len(got) != 0 || len(tail) != 0) {
			t.Errorf("read from entry %d: %q, want %q", from, kinds(got), tail)
		}
	}

	// A report block the record cut short is a report still, nothing
	// parsed of it; a reply that only names the format is none.
	cut, _ := Milestones([]clievent.EventEntry{ev(1, clievent.KindText, "做完了\n```naozhi-report\n{\"state\":\"do..."), ev(2, clievent.KindResult, "")}, false)
	if len(cut) != 1 || cut[0].Kind != TalkReport || cut[0].Report != nil {
		t.Errorf("cut report = %+v", cut)
	}
	named, _ := Milestones([]clievent.EventEntry{ev(1, clievent.KindText, "汇报块用 naozhi-report 这个名字"), ev(2, clievent.KindResult, "")}, false)
	if len(named) != 1 || named[0].Kind != TalkReply {
		t.Errorf("a reply naming the format = %+v", named)
	}
	// A turn's result settles its last reply whatever follows: nothing is
	// left pending behind it, also while the session runs on (a turn it
	// started by itself has no "user" entry to close the one before).
	ended, pending := Milestones([]clievent.EventEntry{
		ev(1, clievent.KindUser, "查"), ev(2, clievent.KindText, "查完了"), ev(3, clievent.KindResult, ""), ev(4, clievent.KindToolUse, "Bash"),
	}, true)
	if got := kinds(ended); !slices.Equal(got, []string{"user:查", "reply:查完了"}) || pending != 0 {
		t.Errorf("ended turn in a running session = %q pending %d", got, pending)
	}
	if ms, pending := Milestones(nil, true); len(ms) != 0 || pending != 0 {
		t.Errorf("no record: %+v, %d", ms, pending)
	}
}

// times is es as "key@time".
func times(es []TalkEntry) []string {
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = e.Key + "@" + time.UnixMilli(e.Time).UTC().Format("05.000")
	}
	return out
}

// turn is a finished turn: what the user said at ms, the reply a
// millisecond later.
func turn(ms int64, text string) []clievent.EventEntry {
	return []clievent.EventEntry{ev(ms, clievent.KindUser, text), ev(ms+1, clievent.KindText, "好："+text), ev(ms+2, clievent.KindResult, "")}
}

// The sessions' milestones and the notes merge by time, each with its
// session's key and title; a record read in part holds the merge back to
// where it starts, and a reply not judged yet is told.
func TestMergeTalk(t *testing.T) {
	a := talkRecord{key: "task:a", title: "对账", Record: Record{Entries: slices.Concat(turn(1000, "一"), turn(3000, "三"))}}
	b := talkRecord{key: "task:b", title: "复核", Record: Record{
		Entries: slices.Concat(turn(2000, "二"), []clievent.EventEntry{ev(4000, clievent.KindUser, "四"), ev(4001, clievent.KindText, "还在做")}),
		More:    true, Running: true}}
	notes := []note.Note{{ID: "n1", Key: "task:a", Time: time.UnixMilli(2500), Kind: note.KindPlanner, Text: "差额 3 元"}}
	v := mergeTalk([]talkRecord{a, b}, notes)
	want := []string{"task:a@01.000", "task:a@01.001", "task:b@02.000", "task:b@02.001", "task:a@02.500", "task:a@03.000", "task:a@03.001", "task:b@04.000"}
	if got := times(v.entries); !slices.Equal(got, want) {
		t.Fatalf("merged = %q\nwant %q", got, want)
	}
	if v.floor != 2000 || v.pending != 4001 {
		t.Errorf("floor %d pending %d, want 2000 (where the record read in part starts) and 4001", v.floor, v.pending)
	}
	if n := v.entries[4]; n.Kind != TalkNote || n.Note == nil || n.Note.ID != "n1" || n.Title != "对账" || n.Event != nil {
		t.Errorf("note entry = %+v", n)
	}
	if e := v.entries[2]; e.Kind != TalkUser || e.Title != "复核" || e.Event == nil || e.Event.Summary != "二" {
		t.Errorf("entry = %+v", e)
	}
}

// at is n entries of one session, one per time given.
func at(key string, ms ...int64) []TalkEntry {
	out := make([]TalkEntry, len(ms))
	for i, t := range ms {
		out[i] = TalkEntry{Key: key, Kind: TalkUser, Time: t}
	}
	return out
}

// Pages go back by one cursor: the latest limit entries before it, entries
// of one time never split, and nothing from before where a record read in
// part starts — that page is short and says an earlier one remains.
func TestPageBefore(t *testing.T) {
	v := talkView{entries: at("k", 1000, 2000, 3000, 3000, 4000, 5000, 6000)}

	p := pageBefore(v, 0, 3)
	if got := times(p.entries); !slices.Equal(got, []string{"k@04.000", "k@05.000", "k@06.000"}) || !p.more || p.before != 4000 || p.short {
		t.Fatalf("latest page = %q more %v before %d short %v", got, p.more, p.before, p.short)
	}
	// The page before would split the two of 3000: it takes both.
	p = pageBefore(v, p.before, 1)
	if got := times(p.entries); !slices.Equal(got, []string{"k@03.000", "k@03.000"}) || !p.more || p.before != 3000 {
		t.Fatalf("second page = %q more %v before %d", got, p.more, p.before)
	}
	p = pageBefore(v, p.before, 3)
	if got := times(p.entries); !slices.Equal(got, []string{"k@01.000", "k@02.000"}) || p.more || p.before != 0 || p.short {
		t.Fatalf("last page = %q more %v before %d short %v", got, p.more, p.before, p.short)
	}
	// Every page, joined, is the conversation once over.
	var all []TalkEntry
	for before := int64(0); ; {
		p := pageBefore(v, before, 2)
		all = append(slices.Clone(p.entries), all...)
		if !p.more {
			break
		}
		before = p.before
	}
	if !slices.Equal(times(all), times(v.entries)) {
		t.Errorf("pages joined = %q", times(all))
	}

	// A record read in part starts at 3000: nothing at or before it is
	// given, the page says more remains and asks from there.
	v.floor = 3000
	p = pageBefore(v, 0, 5)
	if got := times(p.entries); !slices.Equal(got, []string{"k@04.000", "k@05.000", "k@06.000"}) || !p.more || p.before != 3001 || !p.short {
		t.Fatalf("held page = %q more %v before %d short %v", got, p.more, p.before, p.short)
	}
	if p = pageBefore(v, 0, 2); p.short || !p.more || p.before != 5000 {
		t.Errorf("a full page above the floor: more %v before %d short %v", p.more, p.before, p.short)
	}
	// Asked from before the floor: nothing whole to give yet.
	if p = pageBefore(v, 2500, 5); len(p.entries) != 0 || !p.short || !p.more {
		t.Errorf("below the floor = %+v", p)
	}
}

// News come from a mark on, the mark's own time included, oldest first; too
// many leave the rest for the next ask, entries of one time kept together.
func TestPageAfter(t *testing.T) {
	v := talkView{entries: at("k", 1000, 2000, 3000, 3000, 4000)}
	if es, more, _ := pageAfter(v, 2000, 10); !slices.Equal(times(es), []string{"k@02.000", "k@03.000", "k@03.000", "k@04.000"}) || more {
		t.Errorf("news = %q more %v", times(es), more)
	}
	es, more, next := pageAfter(v, 1001, 2)
	if !slices.Equal(times(es), []string{"k@02.000", "k@03.000", "k@03.000"}) || !more || next != 3000 {
		t.Errorf("first of too many = %q more %v next %d", times(es), more, next)
	}
	if es, more, _ := pageAfter(v, next, 2); !slices.Equal(times(es), []string{"k@03.000", "k@03.000", "k@04.000"}) || more {
		t.Errorf("the rest = %q more %v", times(es), more)
	}
	// A page the mark's own time fills still moves the mark on.
	if es, more, next := pageAfter(v, 3000, 1); !slices.Equal(times(es), []string{"k@03.000", "k@03.000", "k@04.000"}) || more || next != 0 {
		t.Errorf("past the mark's own time = %q more %v next %d", times(es), more, next)
	}
	w := talkView{entries: at("k", 3000, 3000, 4000, 5000)}
	if es, more, next := pageAfter(w, 3000, 1); !slices.Equal(times(es), []string{"k@03.000", "k@03.000", "k@04.000"}) || !more || next != 4000 {
		t.Errorf("past the mark's own time, more to come = %q more %v next %d", times(es), more, next)
	}
	if es, more, _ := pageAfter(v, 5000, 2); len(es) != 0 || more {
		t.Errorf("nothing new = %q", times(es))
	}
}

// The mark stays behind the answer's start by the slack, never behind the
// mark asked with, and always before a reply not judged yet.
func TestTalkMark(t *testing.T) {
	now := time.UnixMilli(100_000)
	for _, tc := range []struct {
		pending, asked, want int64
	}{
		{0, 0, 98_000},
		{0, 99_500, 99_500},
		{97_000, 0, 96_999},
		{97_000, 99_500, 96_999},
		{99_900, 99_500, 99_500},
	} {
		if got := talkMark(now, tc.pending, tc.asked); got != tc.want {
			t.Errorf("talkMark(pending %d, asked %d) = %d, want %d", tc.pending, tc.asked, got, tc.want)
		}
	}
}
