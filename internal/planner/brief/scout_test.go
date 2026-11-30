package brief

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/notify"
	"github.com/naozhi/naozhi/internal/planner/scout"
)

func (f *fixture) withScout(b *Briefer, cal []scout.Event, runs ...scout.Run) *Briefer {
	b.cfg.Calendar = func() []scout.Event { return cal }
	b.cfg.Patrol = func(since time.Time) []scout.Run {
		var out []scout.Run
		for _, r := range runs {
			if !r.Ended.Before(since) {
				out = append(out, r)
			}
		}
		return out
	}
	return b
}

func finding(source, kind, id, title, from, at, due string) scout.RunFinding {
	return scout.RunFinding{Finding: scout.Finding{Source: source, Kind: kind, ID: id, Title: title, From: from, At: at, Due: due}}
}

// The brief's scout sections: today's meetings not over, conflicts marked;
// who waits on a reply and the Asana tasks due today or overdue, from all
// the runs since the last brief (the overnight ones are in the morning's
// first run, not the newest); what the Planner held since the last brief.
func TestRenderScout(t *testing.T) {
	f := newFixture(t)
	f.now = at(2, 8, 30)
	f.briefer(nil, nil).Check() // Monday: nothing yet
	b := f.briefer(nil, nil)
	if err := b.Hold(Mention{Key: "k1", Title: "iso 周报 [草稿]", Why: "周五前要交", Link: "https://example.com/a"}); err != nil {
		t.Fatal(err)
	}
	f.now = at(3, 8, 31)
	meeting := func(id string, start, end time.Time) scout.Event {
		return scout.Event{ID: id, Title: "iso " + id, Start: start, End: end}
	}
	cal := []scout.Event{
		meeting("早会", at(3, 7, 0), at(3, 8, 0)), // over
		meeting("全天培训", at(3, 0, 0), at(4, 0, 0)),
		meeting("评审", at(3, 10, 0), at(3, 11, 0)),
		meeting("一对一", at(3, 10, 30), at(3, 11, 0)),
		meeting("午餐", at(3, 12, 0), at(3, 13, 0)),
		meeting("明天的会", at(4, 9, 0), at(4, 10, 0)),
	}
	runs := []scout.Run{
		{ID: "r0", State: scout.StateOK, Started: at(2, 16, 0), Ended: at(2, 16, 5), Findings: []scout.RunFinding{
			finding("slack", "reply_needed", "D1/1", "iso 问", "Bob", at(2, 12, 0).Format(time.RFC3339), ""),
		}},
		{ID: "r1", State: scout.StateOK, Started: at(3, 8, 0), Ended: at(3, 8, 5), Findings: []scout.RunFinding{
			finding("slack", "reply_needed", "D1/1", "iso 问进度", "Bob", at(2, 20, 0).Format(time.RFC3339), ""),
			finding("slack", "reply_needed", "D1/1", "iso 问进度", "Bob", at(2, 20, 0).Format(time.RFC3339), ""),
			finding("email", "reply_needed", "m1", "iso 预算确认", "", at(3, 6, 0).Format(time.RFC3339), ""),
			finding("asana", "deadline", "t1", "iso 今天交", "", "", "2026-11-03"),
			finding("asana", "deadline", "t2", "iso 上周的", "", "", at(1, 17, 0).Format(time.RFC3339)),
			finding("asana", "deadline", "t3", "iso 明天的", "", "", "2026-11-04"),
			finding("email", "deadline", "m2", "iso 邮件里的截止", "", "", "2026-11-03"),
			finding("email", "fyi", "m3", "iso 知道就好", "", "", ""),
		}},
		// The newest run: nothing new since 08:00.
		{ID: "r2", State: scout.StateOK, Started: at(3, 8, 15), Ended: at(3, 8, 20)},
	}
	b = f.withScout(f.briefer(nil, nil), cal, runs...)
	b.Check()
	want := "自 11/2 08:30 以来：今天日程 4 · 等你回复 2 · Asana 到期 2 · Planner 记下 1\n" +
		"\n### 今天的日程（4）\n" +
		"- 全天 · iso 全天培训\n" +
		"- 10:00–11:00 · iso 评审 · 冲突\n" +
		"- 10:30–11:00 · iso 一对一 · 冲突\n" +
		"- 12:00–13:00 · iso 午餐\n" +
		"\n### 在等你回复的（2）\n" +
		"- Bob · iso 问进度 · 已等 12 小时\n" +
		"- 某人 · iso 预算确认 · 已等 2 小时\n" +
		"\n### 今天到期或已过期的 Asana 任务（2）\n" +
		"- iso 上周的 · 已过期 2 天\n" +
		"- iso 今天交 · 今天到期\n" +
		"\n### Planner 记下的（1）\n" +
		"- [iso 周报 ［草稿］](https://example.com/a) · 周五前要交 · 11/2 08:30\n"
	got := b.Recent(1)
	if len(got) != 1 || got[0].Markdown != want {
		t.Fatalf("markdown:\n%v\nwant:\n%s", got, want)
	}
	if c := got[0].Counts; c != (Counts{Meetings: 4, Replies: 2, Deadlines: 2, Planner: 1}) {
		t.Errorf("counts = %+v", c)
	}
}

// Nothing from the scout to report sends nothing: the meetings over or
// tomorrow's, a run from before the last brief, a mention held before it.
func TestScoutNothingToReport(t *testing.T) {
	f := newFixture(t)
	f.now = at(2, 8, 30)
	b := f.briefer(nil, nil)
	f.now = at(2, 8, 29)
	if err := b.Hold(Mention{Key: "k1", Title: "iso 昨天记的"}); err != nil {
		t.Fatal(err)
	}
	f.now = at(2, 8, 30)
	b.Check() // Monday's brief takes the note
	if len(f.pushes) != 1 || b.Recent(1)[0].Counts != (Counts{Planner: 1}) {
		t.Fatalf("Monday: pushes %d, %+v", len(f.pushes), b.Recent(1))
	}
	f.pushes = nil

	f.now = at(3, 8, 30)
	cal := []scout.Event{
		{ID: "a", Title: "iso 早会", Start: at(3, 7, 0), End: at(3, 8, 0)},
		{ID: "b", Title: "iso 明天", Start: at(4, 9, 0), End: at(4, 10, 0)},
	}
	stale := scout.Run{ID: "r0", State: scout.StateOK, Started: at(2, 8, 0), Ended: at(2, 8, 5), Findings: []scout.RunFinding{
		finding("email", "reply_needed", "m1", "iso 旧的", "", "", ""),
	}}
	b = f.withScout(f.briefer(nil, nil), cal, stale)
	b.Check()
	if len(f.pushes) != 0 || len(b.Recent(10)) != 1 {
		t.Fatalf("Tuesday: pushes %v, recent %d; want none", f.pushes, len(b.Recent(10)))
	}
}

// The brief says each thing once (§15.7): an Asana task overdue past
// staleDays is only counted, one line for all of them, and only in the
// brief after the run that first reported it overdue (D90: 只进早报一次);
// what the Planner held about a task the Asana section reports is left out.
func TestRenderAsanaOnce(t *testing.T) {
	asana := func(id, due string) scout.RunFinding {
		f := finding("asana", "deadline", id, "iso "+id, "", "", due)
		f.Link = "https://app.asana.com/0/1/" + id
		f.New = true
		return f
	}
	reported := func(f scout.RunFinding) scout.RunFinding { f.New = false; return f }
	tests := []struct {
		name     string
		findings []scout.RunFinding
		held     []Mention
		want     string
		counts   Counts
	}{
		{
			name: "past seven days folds into one line",
			findings: []scout.RunFinding{
				asana("t0", "2026-11-03"), asana("t7", "2026-10-27"), asana("t8", "2026-10-26"),
				asana("t401", "2025-09-28"), asana("tomorrow", "2026-11-04"),
			},
			want: "自 11/2 08:30 以来：Asana 到期 2\n" +
				"\n### 今天到期或已过期的 Asana 任务（2）\n" +
				"- iso t7 · 已过期 7 天\n" +
				"- iso t0 · 今天到期\n" +
				"- 另有 2 条过期超过 7 天\n",
			counts: Counts{Deadlines: 2},
		},
		{
			name:     "only stale ones",
			findings: []scout.RunFinding{asana("t8", "2026-10-26")},
			held:     []Mention{{Key: "k1", Title: "iso 周报"}},
			want: "自 11/2 08:30 以来：Planner 记下 1\n" +
				"\n### 今天到期或已过期的 Asana 任务\n" +
				"- 1 条过期超过 7 天\n" +
				"\n### Planner 记下的（1）\n" +
				"- iso 周报 · 11/2 08:30\n",
			counts: Counts{Planner: 1},
		},
		{
			name:     "a held Asana task is listed once",
			findings: []scout.RunFinding{asana("t0", "2026-11-03"), asana("t8", "2026-10-26")},
			held: []Mention{
				{Key: "k1", Title: "iso t0 要催", Link: "https://app.asana.com/0/1/t0"},
				{Key: "k2", Title: "iso t8 很久了", Link: "https://app.asana.com/0/1/t8"},
				{Key: "k3", Title: "iso 别的", Link: "https://example.com/x"},
			},
			want: "自 11/2 08:30 以来：Asana 到期 1 · Planner 记下 1\n" +
				"\n### 今天到期或已过期的 Asana 任务（1）\n" +
				"- iso t0 · 今天到期\n" +
				"- 另有 1 条过期超过 7 天\n" +
				"\n### Planner 记下的（1）\n" +
				"- [iso 别的](https://example.com/x) · 11/2 08:30\n",
			counts: Counts{Deadlines: 1, Planner: 1},
		},
		{
			// Reported overdue by a run before the last brief: every run
			// since lists it again, none as new.
			name:     "a stale one already briefed",
			findings: []scout.RunFinding{asana("t0", "2026-11-03"), reported(asana("t401", "2025-09-28")), reported(asana("t7", "2026-10-27"))},
			want: "自 11/2 08:30 以来：Asana 到期 2\n" +
				"\n### 今天到期或已过期的 Asana 任务（2）\n" +
				"- iso t7 · 已过期 7 天\n" +
				"- iso t0 · 今天到期\n",
			counts: Counts{Deadlines: 2},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.now = at(2, 8, 30)
			f.briefer(nil, nil).Check() // Monday: nothing yet
			b := f.briefer(nil, nil)
			for _, m := range tt.held {
				if err := b.Hold(m); err != nil {
					t.Fatal(err)
				}
			}
			f.now = at(3, 8, 31)
			run := scout.Run{ID: "r1", State: scout.StateOK, Started: at(3, 8, 0), Ended: at(3, 8, 5), Findings: tt.findings}
			b = f.withScout(f.briefer(nil, nil), nil, run)
			b.Check()
			got := b.Recent(1)
			if len(got) != 1 || got[0].Markdown != tt.want {
				t.Fatalf("markdown:\n%v\nwant:\n%s", got, tt.want)
			}
			if got[0].Counts != tt.counts {
				t.Errorf("counts = %+v, want %+v", got[0].Counts, tt.counts)
			}
		})
	}
}

// The Slack unreads are today's newest digest, not an earlier run's nor
// yesterday's; a run with none keeps the one before. Past maxSlack the rest
// are counted, with the conversations get_unreads left out.
func TestRenderSlack(t *testing.T) {
	f := newFixture(t)
	f.now = at(3, 8, 31)
	conv := func(name, kind string, mentions int, summary string) scout.SlackConversation {
		return scout.SlackConversation{ID: "C" + name, Name: name, Kind: kind, Mentions: mentions, Summary: summary}
	}
	digest := func(total int, convs ...scout.SlackConversation) *scout.SlackUnread {
		return &scout.SlackUnread{Total: total, Conversations: convs}
	}
	many := make([]scout.SlackConversation, 0, 25)
	for i := range 25 {
		many = append(many, conv(fmt.Sprintf("ch%02d", i), scout.SlackChannel, 0, ""))
	}
	runs := []scout.Run{
		{ID: "r0", State: scout.StateOK, Started: at(2, 9, 0), Ended: at(2, 9, 2), Slack: digest(1, conv("iso-old", scout.SlackChannel, 0, "昨天的"))},
		{ID: "r1", State: scout.StateOK, Started: at(3, 8, 0), Ended: at(3, 8, 2), Slack: digest(1, conv("iso-early", scout.SlackChannel, 0, "08:00 的"))},
		{ID: "r2", State: scout.StateOK, Started: at(3, 8, 15), Ended: at(3, 8, 17), Slack: digest(4,
			conv("Pippin", scout.SlackDM, 1, "问 [bench] 结果"),
			conv("Ann, Bob", scout.SlackGroup, 0, ""),
			conv("claude-code-interest", scout.SlackChannel, 2, "讨论新版本的 *hooks*"),
		)},
		{ID: "r3", State: scout.StateOK, Started: at(3, 8, 20), Ended: at(3, 8, 22)}, // no digest
	}
	b := f.withScout(f.briefer(nil, nil), nil, runs...)
	b.Check()
	want := "自 11/2 08:31 以来：Slack 未读 4\n" +
		"\n### Slack 未读（4）\n" +
		"- 私信 Pippin · @你 1 · 问 ［bench］ 结果\n" +
		"- 群私信 Ann, Bob\n" +
		"- #claude-code-interest · @你 2 · 讨论新版本的 ＊hooks＊\n" +
		"- …另有 1 个会话\n"
	got := b.Recent(1)
	if len(got) != 1 || got[0].Markdown != want {
		t.Fatalf("markdown:\n%v\nwant:\n%s", got, want)
	}
	if c := got[0].Counts; c != (Counts{Slack: 4}) {
		t.Errorf("counts = %+v", c)
	}

	f.now = at(4, 8, 31)
	runs = append(runs, scout.Run{ID: "r4", State: scout.StateOK, Started: at(4, 8, 15), Ended: at(4, 8, 17), Slack: digest(30, many...)})
	b = f.withScout(f.briefer(nil, nil), nil, runs...)
	b.Check()
	md := b.Recent(1)[0].Markdown
	if !strings.Contains(md, "### Slack 未读（30）\n- #ch00\n") || !strings.Contains(md, "- #ch19\n- …另有 10 个会话\n") ||
		strings.Contains(md, "ch20") || strings.Contains(md, "iso-") {
		t.Errorf("markdown:\n%s", md)
	}
}

// A due brief waits for a scout run going or due, up to scoutWait, then
// briefs without it; with none pending it briefs at once.
func TestBriefWaitsForScout(t *testing.T) {
	f := newFixture(t)
	f.now = at(3, 9, 8)
	pending := true
	f.inbox = []notify.Item{{ID: "n1", Kind: notify.KindNotice, State: notify.StateOpen, Title: "iso 通知", Created: at(3, 7, 0)}}
	b := f.briefer(nil, nil)
	b.cfg.ScoutPending = func() bool { return pending }
	b.Check()
	f.now = at(3, 9, 20)
	b.Check()
	if len(f.pushes) != 0 {
		t.Fatalf("briefed while the scout ran: %v", f.pushes)
	}
	pending = false
	b.Check()
	if len(f.pushes) != 1 {
		t.Fatalf("pushes = %d after the scout run, want 1", len(f.pushes))
	}

	f.now, pending = at(4, 9, 0), true
	b.Check()
	f.now = at(4, 9, 14)
	b.Check()
	if len(f.pushes) != 1 {
		t.Fatalf("Wednesday briefed before scoutWait: %d", len(f.pushes))
	}
	f.now = at(4, 9, 16)
	b.Check()
	if len(f.pushes) != 2 {
		t.Errorf("Wednesday: pushes = %d past scoutWait, want 2", len(f.pushes))
	}
}
