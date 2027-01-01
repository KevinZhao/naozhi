package brief

import (
	"strings"
	"testing"

	"github.com/naozhi/naozhi/internal/planner/task"
)

// TestFoldedOnWeekdays (§15.23 ⑤): the week's first brief lists every pull
// request and overdue promise that waits; the others list the new pull
// requests, the ones whose checks fail and the promises past due up to
// staleDays, and say the rest in a line each. The counts of the first line
// and the push are what is listed.
func TestFoldedOnWeekdays(t *testing.T) {
	pr := func(title, ci string, fresh bool) ProjectPR {
		return ProjectPR{Title: title, URL: "https://github.com/owner/repo/pull/" + title, CI: ci, Fresh: fresh}
	}
	prLine := func(title, ci string) string {
		return "- 已备好的 PR：[" + title + "](https://github.com/owner/repo/pull/" + title + ") · CI " + ci + "\n"
	}
	old1, old2, red, ready := pr("1", "通过", false), pr("2", "通过", false), pr("3", "失败", false), pr("4", "通过", true)
	finding := ProjectFinding{Title: "重连时崩", Kind: "bug"}
	promise := func(title string, day int) task.Task {
		return task.Task{ID: "pr_" + title, Kind: task.KindPromise, Title: title, State: task.Doing, Due: at(day, 9, 0), Created: at(day, 8, 0)}
	}
	// Overdue 8 and 7 days on Tuesday 11-10.
	stale, late := promise("早过期的", 2), promise("刚过期的", 3)

	const head = "自 11/9 08:31 以来："
	for name, tc := range map[string]struct {
		prs     []ProjectPR
		found   []ProjectFinding
		tasks   []task.Task
		summary string // of Tuesday's brief, "" when none is sent
		body    string
	}{
		"new and failing ones listed": {
			[]ProjectPR{old1, ready, old2, red}, nil, []task.Task{stale, late},
			"巡查 2 · 未完成的任务 1",
			"\n### 巡查（2）\n" + prLine("4", "通过") + prLine("3", "失败") + "- 另有 2 个已备好的 PR 还没合并\n" +
				"\n### 未完成的任务（1）\n- 刚过期的 · 承诺 · 进行中 · 到期 11/3 09:00 · 已 7 天\n- 另有 1 条承诺过期超过 7 天\n"},
		"no new pull request, a new finding": {
			[]ProjectPR{old1, old2}, []ProjectFinding{finding}, nil,
			"巡查 1",
			"\n### 巡查（1）\n- 新发现：重连时崩 · bug\n- 另有 2 个已备好的 PR 还没合并\n"},
		// Nothing of a section is listed: no heading over the count.
		"only old ones, in a brief about something else": {
			[]ProjectPR{old1, old2}, nil, []task.Task{stale, {ID: "task:a", Kind: task.KindPromise, Title: "今早的", State: task.Doing, Due: at(10, 8, 0), Created: at(10, 7, 0)}},
			"未完成的任务 1",
			"\n巡查：2 个已备好的 PR 还没合并\n" +
				"\n### 未完成的任务（1）\n- 今早的 · 承诺 · 进行中 · 到期 11/10 08:00 · 已 1 小时\n- 另有 1 条承诺过期超过 7 天\n"},
		"only stale promises beside a new pull request": {
			[]ProjectPR{ready}, nil, []task.Task{stale},
			"巡查 1",
			"\n### 巡查（1）\n" + prLine("4", "通过") + "\n未完成的任务：1 条承诺过期超过 7 天\n"},
		"nothing but what an earlier brief listed": {
			[]ProjectPR{old1, red}, nil, []task.Task{stale}, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			p := &patrolled{rep: ProjectPatrol{PRs: []ProjectPR{old1, ready, old2, red}}}
			f.tasks = []task.Task{promise("上上周的", 1), stale}
			b := f.patrolBriefer(p)
			f.now = at(9, 8, 31) // Monday: all of them
			b.Check()
			if r := b.Recent(1); len(r) != 1 || strings.Count(r[0].Markdown, "- 已备好的 PR：") != 4 || strings.Contains(r[0].Markdown, "另有") ||
				!strings.Contains(r[0].Markdown, "- 上上周的 · 承诺") || f.pushes[0].Body != "巡查 4 · 未完成的任务 2" {
				t.Fatalf("Monday: %+v, pushes %+v", r, f.pushes)
			}

			p.rep, f.tasks = ProjectPatrol{PRs: tc.prs, New: tc.found}, tc.tasks
			f.now = at(10, 8, 31)
			b.Check()
			if tc.summary == "" {
				if b.last.Day != "2026-11-10" || b.last.Sent || len(f.pushes) != 1 {
					t.Fatalf("Tuesday sent %+v", b.last)
				}
				return
			}
			if len(f.pushes) != 2 || f.pushes[1].Body != tc.summary {
				t.Fatalf("Tuesday's push = %+v, want %q", f.pushes, tc.summary)
			}
			if got, want := b.Recent(1)[0].Markdown, head+tc.summary+"\n"+tc.body; got != want {
				t.Errorf("markdown:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

// A Monday with nothing new sends nothing; the week's first brief is then
// the day's that has something to say, and it lists them all.
func TestFoldedAfterSilentMonday(t *testing.T) {
	f := newFixture(t)
	old := ProjectPR{Title: "去掉重复的退避实现", URL: "https://github.com/owner/repo/pull/29"}
	p := &patrolled{rep: ProjectPatrol{PRs: []ProjectPR{old}}}
	b := f.patrolBriefer(p)
	f.now = at(9, 8, 31)
	b.Check()
	if b.last.Day != "2026-11-09" || b.last.Sent {
		t.Fatalf("Monday: %+v", b.last)
	}
	p.rep.New = []ProjectFinding{{Title: "重连时崩", Kind: "bug"}}
	f.now = at(10, 8, 31)
	b.Check()
	r := b.Recent(1)
	if len(r) != 1 || !strings.Contains(r[0].Markdown, "- 已备好的 PR：[去掉重复的退避实现]") || r[0].Counts.Patrol != 2 {
		t.Fatalf("Tuesday: %+v", r)
	}
}
