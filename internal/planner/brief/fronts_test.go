package brief

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/planner/activity"
	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/task"
)

// tidied is a briefer with the ledger and the morning tidy wired: fronts is
// what the ledger holds, started Tidy's answer, running the tidy turn's
// state; asked collects the texts Tidy got.
type tidied struct {
	fronts  []front.Front
	started bool
	running bool
	asked   []string
}

func (f *fixture) tidyBriefer(td *tidied) *Briefer {
	b := f.briefer(nil, nil)
	b.cfg.Fronts = func() []front.Front { return td.fronts }
	b.cfg.Tidy = func(text string) bool { td.asked = append(td.asked, text); return td.started }
	b.cfg.Tidying = func() bool { return td.running }
	return b
}

// TestMorningTidy (§15.18, D133): a due brief first sends the Planner the
// sessions that moved, by key, and waits for that turn; the brief written
// once it is over names a result's line by the ledger as it then is, and
// does not restate where the lines stand (§15.24, D152). The tidy is asked
// for once a day.
func TestMorningTidy(t *testing.T) {
	f := newFixture(t)
	f.output(at(2, 21, 0), "dashboard:direct:a:general", "ws1", activity.Activity{Type: activity.TypeOutput, Path: "plan.md"})
	f.output(at(2, 22, 0), "task:ab12", "ws1", activity.Activity{Type: activity.TypeOutput, Path: "out.md"})
	// Neither has been looked at; the dispatched one is on no line yet.
	f.loose = []task.FrontSession{fresh("task:ab12", "改路线图"), fresh("dashboard:direct:a:general", "排期草稿")}
	f.now = at(3, 8, 30)
	td := &tidied{started: true, running: true, fronts: []front.Front{
		{ID: "migration", Name: "某项迁移", State: "方案被否", Next: "改路线图", Waiting: "等对方", Updated: at(2, 18, 0)},
	}}
	b := f.tidyBriefer(td)

	b.Check()
	if len(td.asked) != 1 || len(f.pushes) != 0 {
		t.Fatalf("first check: asked %d, pushes %d", len(td.asked), len(f.pushes))
	}
	for _, want := range []string{
		`<naozhi-morning day="2026-11-03">`,
		"- task:ab12 · 工作区 ws1 · 派出的 · 最后输出 11-02 22:00\n",
		"- dashboard:direct:a:general · 工作区 ws1 · 你开的 · 最后输出 11-02 21:00\n",
		"用 front 块更新那条线",
		"</naozhi-morning>",
	} {
		if !strings.Contains(td.asked[0], want) {
			t.Errorf("tidy text lacks %q:\n%s", want, td.asked[0])
		}
	}

	// The turn is not yet counted as in flight: still inside the grace.
	td.running = false
	f.now = f.now.Add(tidyGrace - time.Second)
	b.Check()
	td.running = true
	f.now = at(3, 8, 32)
	b.Check()
	if len(f.pushes) != 0 || len(td.asked) != 1 {
		t.Fatalf("while the tidy runs: pushes %d, asked %d", len(f.pushes), len(td.asked))
	}

	// The Planner moved the line on, put the dispatched session on it and
	// found a new line; its turn is over.
	td.running = false
	td.fronts = []front.Front{
		{ID: "migration", Name: "某项迁移", State: "路线图已改", Next: "发给对方", Sessions: []string{"task:ab12"}, Updated: at(3, 8, 32)},
		{ID: "write-up", Name: "某篇文章", State: "草稿完成", Updated: at(1, 8, 0).AddDate(0, 0, -3)},
	}
	f.members = map[string][]task.FrontSession{"migration": {fresh("task:ab12", "改路线图")}}
	f.loose = f.loose[1:]
	f.now = at(3, 8, 33)
	b.Check()
	got := b.Recent(1)
	if len(f.pushes) != 1 || len(got) != 1 {
		t.Fatalf("after the tidy: pushes %d, briefs %d", len(f.pushes), len(got))
	}
	want := "自 11/2 08:33 以来：新结果 2\n" +
		"\n### 新结果（2）\n" +
		"- 「某项迁移」 · [改路线图](#session=task%3Aab12)\n" +
		"- [排期草稿](#session=dashboard%3Adirect%3Aa%3Ageneral)\n"
	if got[0].Markdown != want {
		t.Errorf("markdown:\n%s\nwant:\n%s", got[0].Markdown, want)
	}
	if got[0].Counts.Fronts != 2 || got[0].Counts.Yours != 1 || got[0].Counts.Done != 1 || got[0].Counts.Results != 2 {
		t.Errorf("counts = %+v", got[0].Counts)
	}
	b.Check()
	if len(td.asked) != 1 || len(f.pushes) != 1 {
		t.Errorf("after the brief: asked %d, pushes %d", len(td.asked), len(f.pushes))
	}
}

// The brief does not hang on the Planner: one that cannot take the tidy, a
// tidy that outlasts its wait, and a morning with no session to look at all
// brief as before.
func TestMorningTidyNoWait(t *testing.T) {
	t.Run("the Planner is off", func(t *testing.T) {
		f := newFixture(t)
		f.output(at(2, 21, 0), "dashboard:direct:a:general", "ws1", activity.Activity{Type: activity.TypeOutput, Path: "plan.md"})
		f.loose = []task.FrontSession{fresh("dashboard:direct:a:general", "排期草稿")}
		f.now = at(3, 8, 30)
		td := &tidied{started: false}
		f.tidyBriefer(td).Check()
		if len(td.asked) != 1 || len(f.pushes) != 1 {
			t.Fatalf("asked %d, pushes %d", len(td.asked), len(f.pushes))
		}
	})
	t.Run("the tidy outlasts its wait", func(t *testing.T) {
		f := newFixture(t)
		f.output(at(2, 21, 0), "dashboard:direct:a:general", "ws1", activity.Activity{Type: activity.TypeOutput, Path: "plan.md"})
		f.loose = []task.FrontSession{fresh("dashboard:direct:a:general", "排期草稿")}
		f.now = at(3, 8, 30)
		td := &tidied{started: true, running: true}
		b := f.tidyBriefer(td)
		b.Check()
		f.now = f.now.Add(tidyWait - time.Second)
		b.Check()
		if len(f.pushes) != 0 {
			t.Fatal("briefed inside the wait")
		}
		f.now = f.now.Add(time.Second)
		b.Check()
		if len(f.pushes) != 1 || len(td.asked) != 1 {
			t.Fatalf("pushes %d, asked %d", len(f.pushes), len(td.asked))
		}
	})
	t.Run("nothing moved", func(t *testing.T) {
		f := newFixture(t)
		f.now = at(3, 8, 30)
		f.midway = at(3, 8, 45) // something to brief that is no session
		td := &tidied{started: true, running: true, fronts: []front.Front{{ID: "a", Name: "甲", Updated: at(2, 9, 0)}}}
		f.tidyBriefer(td).Check()
		if len(td.asked) != 0 || len(f.pushes) != 1 {
			t.Fatalf("asked %d, pushes %d", len(td.asked), len(f.pushes))
		}
	})
	t.Run("the lines of work alone send nothing", func(t *testing.T) {
		f := newFixture(t)
		f.now = at(3, 8, 30)
		td := &tidied{fronts: []front.Front{{ID: "a", Name: "甲", Updated: at(2, 9, 0)}}}
		b := f.tidyBriefer(td)
		b.Check()
		if len(f.pushes) != 0 || len(b.Recent(1)) != 0 {
			t.Fatalf("pushes %d, briefs %d", len(f.pushes), len(b.Recent(1)))
		}
	})
}

// Another node's session that opened many PRs is one line that counts
// them; a few are linked. (This node's sessions are said by their results
// not looked at, not by what they put out.)
func TestDonePRsCounted(t *testing.T) {
	f := newFixture(t)
	for i := range maxPRLinks + 2 {
		f.output(at(2, 21, i), "node2/dashboard:direct:many:general", "ws1",
			activity.Activity{Type: activity.TypePR, URL: fmt.Sprintf("https://github.com/o/r/pull/%d", 100+i)})
	}
	f.output(at(2, 22, 0), "node2/dashboard:direct:few:general", "ws1", activity.Activity{Type: activity.TypePR, URL: "https://github.com/o/r/pull/7"})
	f.now = at(3, 8, 30)
	b := f.briefer(nil, nil)
	b.Check()
	got := b.Recent(1)
	if len(got) != 1 {
		t.Fatal("no brief")
	}
	md := got[0].Markdown
	if !strings.Contains(md, fmt.Sprintf("· 产出 %d 个 PR\n", maxPRLinks+2)) || strings.Contains(md, "pull/100") {
		t.Errorf("many PRs not counted:\n%s", md)
	}
	if !strings.Contains(md, "· 产出 [PR #7](https://github.com/o/r/pull/7)\n") {
		t.Errorf("a few PRs not linked:\n%s", md)
	}
}

// TestNewResults (§15.24, D152): 新结果 is what the user has yet to look at,
// a line of work a line whatever number of its sessions have a result, the
// most recently active of them to open; then the sessions on no line. A
// session that finished in the window and was looked at since is not
// there, and a result older than the window that still waits is.
func TestNewResults(t *testing.T) {
	f := newFixture(t)
	// Finished in the window, and looked at since.
	f.output(at(2, 22, 0), "task:seen", "ws1", activity.Activity{Type: activity.TypeOutput, Path: "out.md"})
	f.now = at(3, 8, 30)
	f.fronts = []front.Front{
		{ID: "gateway-refactor", Name: "网关重构", State: "迁了一半", Updated: at(2, 18, 0)},
		{ID: "docs", Name: "文档", Sessions: []string{"task:seen"}, Updated: at(2, 17, 0)},
		{ID: "cost-tracking", Name: "费用跟踪", Updated: at(2, 16, 0)},
	}
	f.members = map[string][]task.FrontSession{
		"gateway-refactor": {fresh("task:new1", "迁移脚本"), fresh("task:new2", "补测试"), fresh("task:new3", "改文档")},
		"docs":             {{Key: "task:seen", Title: "看过了的", Status: task.StatusIdle}, {Key: "task:busy", Title: "在跑的", Status: task.StatusRunning}},
		// Nothing dated it in the window: it finished last week.
		"cost-tracking": {{Key: "task:wait", Title: "等你的", Status: task.StatusWaiting}, fresh("task:old", "上周的报表")},
	}
	f.loose = []task.FrontSession{{Key: "task:idle", Title: "空闲的", Status: task.StatusIdle}, fresh("task:fix1", "巡查派去修的")}
	b := f.briefer(nil, nil)
	b.Check()
	got := b.Recent(1)
	if len(got) != 1 || len(f.pushes) != 1 {
		t.Fatalf("briefs %d, pushes %d", len(got), len(f.pushes))
	}
	want := "自 11/2 08:30 以来：新结果 3\n" +
		"\n### 新结果（3）\n" +
		"- 「网关重构」 · [迁移脚本](#session=task%3Anew1) 等 3 个会话\n" +
		"- 「费用跟踪」 · [上周的报表](#session=task%3Aold)\n" +
		"- [巡查派去修的](#session=task%3Afix1)\n"
	if got[0].Markdown != want {
		t.Errorf("markdown:\n%s\nwant:\n%s", got[0].Markdown, want)
	}
	if f.pushes[0].Body != "新结果 3" {
		t.Errorf("push body %q", f.pushes[0].Body)
	}

	// The next day the user has looked at all of it: nothing to say.
	f.members, f.loose = nil, nil
	f.now = at(4, 8, 30)
	b.Check()
	if len(f.pushes) != 1 || b.last.Sent {
		t.Errorf("briefed with every result looked at: %+v", b.last)
	}
}
