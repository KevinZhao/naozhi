package brief

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/notify"
	"github.com/naozhi/naozhi/internal/planner/task"
)

// patrolled is a briefer with the project patrol's part wired: rep is what
// the patrol has, since the window starts it was asked for, briefed the
// stopped kinds it was told a brief named.
type patrolled struct {
	rep     ProjectPatrol
	since   []time.Time
	briefed [][]string
}

func (f *fixture) patrolBriefer(p *patrolled) *Briefer {
	b := f.briefer(nil, nil)
	b.cfg.Projects = func(since time.Time) ProjectPatrol { p.since = append(p.since, since); return p.rep }
	b.cfg.ProjectsBriefed = func(kinds []string) { p.briefed = append(p.briefed, kinds) }
	return b
}

// TestPatrolSection (§15.23 ⑤): among the smaller parts, after the notices,
// the brief lists the pull requests the patrol had made that wait on the
// user, each with its link and checks, then the new findings, three of
// them and a count of the rest, then, once, the kinds it stopped reporting.
func TestPatrolSection(t *testing.T) {
	f := newFixture(t)
	f.loose = []task.FrontSession{fresh("task:ab12", "清理旧分支", at(2, 22, 0))}
	f.inbox = []notify.Item{{ID: "in_n1", Kind: notify.KindNotice, State: notify.StateOpen, Source: "planner:k", Title: "证书下周到期", Created: at(2, 22, 0)}}
	f.tasks = []task.Task{{ID: "pr_1", Kind: task.KindPromise, Title: "CI 绿了告诉你", State: task.Doing, Due: at(3, 8, 0), Created: at(2, 9, 0)}}
	f.now = at(3, 8, 30)
	p := &patrolled{rep: ProjectPatrol{
		PRs: []ProjectPR{
			{Title: "修正重连时的[会话]恢复", URL: "https://github.com/owner/repo/pull/31", CI: "通过", Workspace: "网关仓库", Fresh: true},
			{Title: "去掉重复的退避实现", URL: "https://github.com/owner/repo/pull/29", Workspace: "网关仓库"},
		},
		New: []ProjectFinding{
			{Title: "配置热加载丢了 watchdog 的新值", Kind: "bug", Workspace: "网关仓库"},
			{Title: "README 的安装步骤与脚本不符", Kind: "doc", Workspace: "文档"},
			{Title: "过期的 TODO", Kind: "stale"},
			{Title: "第四条", Kind: "debt", Workspace: "网关仓库"},
			{Title: "第五条", Kind: "debt", Workspace: "网关仓库"},
		},
		Stopped: []ProjectStopped{{Kind: "debt", Adopted: 3, Of: 10}},
	}}
	b := f.patrolBriefer(p)
	b.Check()
	got := b.Recent(1)
	if len(got) != 1 || len(f.pushes) != 1 {
		t.Fatalf("briefs %d, pushes %d", len(got), len(f.pushes))
	}
	want := "自 11/2 08:30 以来：新结果 1 · 通知 1 · 巡查 8 · 未完成的任务 1\n" +
		"\n### 新结果（1）\n" +
		"- [清理旧分支](#session=task%3Aab12)\n" +
		"\n### 通知（1）\n" +
		"- 证书下周到期 · 11/2 22:00\n" +
		"\n### 巡查（8）\n" +
		"- 已备好的 PR：[修正重连时的［会话］恢复](https://github.com/owner/repo/pull/31) · CI 通过 · 工作区 网关仓库\n" +
		"- 已备好的 PR：[去掉重复的退避实现](https://github.com/owner/repo/pull/29) · 工作区 网关仓库\n" +
		"- 新发现：配置热加载丢了 watchdog 的新值 · bug · 工作区 网关仓库\n" +
		"- 新发现：README 的安装步骤与脚本不符 · doc · 工作区 文档\n" +
		"- 新发现：过期的 TODO · stale\n" +
		"- …另有 2 条\n" +
		"- debt 类你处置过的最近 10 条只采纳了 3 条，已停报；要恢复，从 planner/patrol/declined.json 的 kinds 里删掉它\n" +
		"\n### 未完成的任务（1）\n" +
		"- CI 绿了告诉你 · 承诺 · 进行中 · 到期 11/3 08:00 · 已 23 小时\n"
	if got[0].Markdown != want {
		t.Errorf("markdown:\n%s\nwant:\n%s", got[0].Markdown, want)
	}
	if c := got[0].Counts; c.Patrol != 8 || c.PatrolNews != 7 {
		t.Errorf("counts = %+v, want 8 listed and 7 of them news", c)
	}
	if f.pushes[0].Body != "新结果 1 · 通知 1 · 巡查 8 · 未完成的任务 1" {
		t.Errorf("push body %q", f.pushes[0].Body)
	}
	// The patrol was asked for the brief's own window, and told which
	// stopped kinds the brief named.
	if len(p.since) == 0 || !p.since[len(p.since)-1].Equal(f.now.Add(-firstLookback)) {
		t.Errorf("asked for the window since %v, want %s", p.since, f.now.Add(-firstLookback))
	}
	if len(p.briefed) != 1 || !slices.Equal(p.briefed[0], []string{"debt"}) {
		t.Errorf("told of the stopped kinds %q", p.briefed)
	}
}

// TestPatrolSectionAbsent: with nothing from the patrol the brief is, byte
// for byte, the brief without it.
func TestPatrolSectionAbsent(t *testing.T) {
	briefOf := func(wire func(*fixture) *Briefer) (string, Counts) {
		f := newFixture(t)
		f.loose = []task.FrontSession{fresh("task:ab12", "清理旧分支", at(2, 22, 0))}
		f.now = at(3, 8, 30)
		b := wire(f)
		b.Check()
		got := b.Recent(1)
		if len(got) != 1 {
			t.Fatalf("%d briefs", len(got))
		}
		return got[0].Markdown, got[0].Counts
	}
	p := &patrolled{}
	plain, plainCounts := briefOf(func(f *fixture) *Briefer { return f.briefer(nil, nil) })
	with, withCounts := briefOf(func(f *fixture) *Briefer { return f.patrolBriefer(p) })
	if with != plain || withCounts != plainCounts || strings.Contains(with, "巡查") {
		t.Errorf("brief with an empty patrol:\n%s\nwant the brief without it:\n%s", with, plain)
	}
	if len(p.briefed) != 0 {
		t.Errorf("told of stopped kinds %q with none", p.briefed)
	}
}

// TestPatrolWorthABrief: what is new from the patrol is worth a brief of
// its own — a finding, a pull request that became ready, a kind stopped —
// and a pull request an earlier brief listed, still waiting, is not: it is
// listed in a brief that has something else to say.
func TestPatrolWorthABrief(t *testing.T) {
	pr := ProjectPR{Title: "修重连", URL: "https://github.com/owner/repo/pull/31", CI: "通过", Workspace: "网关仓库"}
	fresh := pr
	fresh.Fresh = true
	for name, tc := range map[string]struct {
		rep  ProjectPatrol
		sent bool
	}{
		"a pull request that still waits": {ProjectPatrol{PRs: []ProjectPR{pr}}, false},
		"a pull request newly ready":      {ProjectPatrol{PRs: []ProjectPR{fresh}}, true},
		"a new finding":                   {ProjectPatrol{New: []ProjectFinding{{Title: "重连时崩", Kind: "bug"}}}, true},
		"a kind stopped":                  {ProjectPatrol{Stopped: []ProjectStopped{{Kind: "doc", Adopted: 0, Of: 10}}}, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.now = at(3, 8, 30)
			p := &patrolled{rep: tc.rep}
			b := f.patrolBriefer(p)
			b.Check()
			if got := len(b.Recent(1)) == 1; got != tc.sent || len(f.pushes) == 1 != tc.sent {
				t.Fatalf("sent = %v (pushes %d), want %v", got, len(f.pushes), tc.sent)
			}
			// A stopped kind is marked said only by a brief that said it.
			if said := len(p.briefed) == 1; said != (tc.sent && len(tc.rep.Stopped) > 0) {
				t.Errorf("told of stopped kinds %q", p.briefed)
			}
			if tc.sent && !strings.Contains(b.Recent(1)[0].Markdown, "\n### 巡查（1）\n") {
				t.Errorf("markdown:\n%s", b.Recent(1)[0].Markdown)
			}
		})
	}
}

// TestPatrolFixerSaidOnce: the session dispatched to fix a finding whose
// pull request the patrol's part lists is said there, not a second time
// under 新结果; one that left no pull request is a new result like any.
func TestPatrolFixerSaidOnce(t *testing.T) {
	f := newFixture(t)
	const dup, router = "ws_ab12cd34/debt-dup-timeout", "ws_ab12cd34/bug-router-nil"
	withPR, without := fresh("task:fx01", "修：去掉重复的超时常量", at(2, 22, 0)), fresh("task:fx02", "修：重连时判空", at(2, 23, 0))
	withPR.Finding, without.Finding = dup, router
	f.loose = []task.FrontSession{withPR, without}
	f.now = at(3, 8, 30)
	p := &patrolled{rep: ProjectPatrol{PRs: []ProjectPR{
		{Title: "去掉重复的超时常量", URL: "https://github.com/owner/repo/pull/31", CI: "通过", Workspace: "网关仓库", Fresh: true, Finding: dup},
	}}}
	b := f.patrolBriefer(p)
	b.Check()
	got := b.Recent(1)
	if len(got) != 1 {
		t.Fatal("no brief")
	}
	want := "自 11/2 08:30 以来：新结果 1 · 巡查 1\n" +
		"\n### 新结果（1）\n" +
		"- [修：重连时判空](#session=task%3Afx02)\n" +
		"\n### 巡查（1）\n" +
		"- 已备好的 PR：[去掉重复的超时常量](https://github.com/owner/repo/pull/31) · CI 通过 · 工作区 网关仓库\n"
	if got[0].Markdown != want {
		t.Errorf("markdown:\n%s\nwant:\n%s", got[0].Markdown, want)
	}
}

// TestPatrolSectionCaps: the pull requests are listed up to a section's
// cap, the findings up to three.
func TestPatrolSectionCaps(t *testing.T) {
	var p ProjectPatrol
	for i := range maxItems + 2 {
		p.PRs = append(p.PRs, ProjectPR{Title: "PR", URL: "https://github.com/owner/repo/pull/" + string(rune('a'+i))})
	}
	p.New = []ProjectFinding{{Title: "一", Kind: "bug"}, {Title: "二", Kind: "bug"}, {Title: "三", Kind: "bug"}}
	var b strings.Builder
	patrolSection(&b, p, 0)
	got := b.String()
	if strings.Count(got, "- 已备好的 PR：") != maxItems || !strings.Contains(got, "- …另有 2 个 PR\n") ||
		strings.Count(got, "- 新发现：") != 3 || strings.Contains(got, "另有 0 条") || !strings.HasPrefix(got, "\n### 巡查（15）\n") {
		t.Errorf("section:\n%s", got)
	}
}

// TestPatrolListedWeekly (§15.24, D151): the week's first brief sums up the
// patrol's findings that wait on the user's say — how many, by workspace
// the first few titles, where they are settled — and is worth sending for
// them alone; the other briefs of the week say nothing of them.
func TestPatrolListedWeekly(t *testing.T) {
	f := newFixture(t)
	p := &patrolled{rep: ProjectPatrol{Listed: []ProjectFinding{
		{Title: "退避有 *两份* 实现", Kind: "debt", Workspace: "网关仓库"},
		{Title: "安装步骤与脚本不符", Kind: "doc", Workspace: "文档"},
		{Title: "会话表没有上限", Kind: "risk", Workspace: "网关仓库"},
		{Title: "重连路径没有测试", Kind: "debt", Workspace: "网关仓库"},
		{Title: "配置项重复解析", Kind: "debt", Workspace: "网关仓库"},
	}}}
	b := f.patrolBriefer(p)

	f.now = at(2, 8, 31) // Monday
	b.Check()
	got := b.Recent(1)
	if len(got) != 1 || len(f.pushes) != 1 || got[0].Counts != (Counts{PatrolListed: 5}) {
		t.Fatalf("Monday: briefs %+v, pushes %d", got, len(f.pushes))
	}
	want := "自 11/1 08:31 以来：巡查待处置 5\n" +
		"\n### 巡查待处置（5）\n" +
		"- 网关仓库 4 条\n" +
		"  - 退避有 ＊两份＊ 实现 · debt\n" +
		"  - 会话表没有上限 · risk\n" +
		"  - 重连路径没有测试 · debt\n" +
		"  - …另有 1 条\n" +
		"- 文档 1 条\n" +
		"  - 安装步骤与脚本不符 · doc\n" +
		"\n在 Planner 页的「其他 · 巡查」里逐条处置：做、不做，或这类别再提\n"
	if got[0].Markdown != want {
		t.Errorf("markdown:\n%s\nwant:\n%s", got[0].Markdown, want)
	}
	if f.pushes[0].Body != "巡查待处置 5" {
		t.Errorf("push body %q", f.pushes[0].Body)
	}

	// Tuesday: they still wait, and are not said again; nothing else to
	// report, so nothing is sent.
	f.now = at(3, 8, 31)
	b.Check()
	if b.last.Day != "2026-11-03" || b.last.Sent || b.last.Counts.PatrolListed != 0 || len(f.pushes) != 1 {
		t.Fatalf("Tuesday summed them up again: %+v", b.last)
	}
	// Wednesday has something to say: still no sum.
	f.loose = []task.FrontSession{fresh("task:ab12", "清理旧分支", at(3, 20, 0))}
	f.now = at(4, 8, 31)
	b.Check()
	if r := b.Recent(1); len(r) != 1 || r[0].Day != "2026-11-04" || strings.Contains(r[0].Markdown, "巡查") {
		t.Fatalf("Wednesday: %+v", r)
	}
	// The next week's first brief, Tuesday's with Monday slept through.
	f.loose = nil
	f.now = at(10, 8, 31)
	b.Check()
	if r := b.Recent(1); len(r) != 1 || r[0].Day != "2026-11-10" || r[0].Counts.PatrolListed != 5 || !strings.Contains(r[0].Markdown, "### 巡查待处置（5）") {
		t.Fatalf("the week after: %+v", r)
	}
}

// TestPatrolListedCaps: ten workspaces are listed and the rest counted.
func TestPatrolListedCaps(t *testing.T) {
	var listed []ProjectFinding
	for i := range maxItems + 2 {
		listed = append(listed, ProjectFinding{Title: "一条", Kind: "debt", Workspace: "工作区" + string(rune('a'+i))})
	}
	listed = append(listed, ProjectFinding{Title: "没有名字的工作区", Kind: "doc"})
	var b strings.Builder
	listedSection(&b, listed[maxItems+2:])
	if got := b.String(); !strings.Contains(got, "- 没有工作区 1 条\n") {
		t.Errorf("section:\n%s", got)
	}
	b.Reset()
	listedSection(&b, listed)
	got := b.String()
	if !strings.HasPrefix(got, "\n### 巡查待处置（13）\n") || strings.Count(got, " 1 条\n") != maxItems || !strings.Contains(got, "- …另有 3 个工作区\n") {
		t.Errorf("section:\n%s", got)
	}
}
