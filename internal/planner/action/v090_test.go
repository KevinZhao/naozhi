package action

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/bgtask"
	"github.com/naozhi/naozhi/internal/planner/task"
)

// peerAt has the rig's Reports answer a cross-session message from its
// session that reached the Planner at at, and none other.
func (e *endRig) peerAt(at time.Time) {
	e.r.cfg.Reports = func(from, to time.Time) []string {
		if at.After(from) && !at.After(to) {
			return []string{e.key}
		}
		return nil
	}
}

// TestReportAlsoSentByPeer (D114): a progress report, the session's work
// still running, whose turn also sent the Planner a cross-session message
// starts no receipt turn: its line rides on the next receipt, and the
// conversation still gets its 📨 note. Done, blocked and need_user, and
// progress from a session stopped, say what only the gateway knows at the
// turn's end, and the message may have been a question asked on the way
// (the dispatch prompt has them so ask): they are told at once, saying the
// message came too. None is reminded of afterwards: the report block is
// what the gateway goes by, done marked by it and the rest left 进行中
// (§15.24 ①), whichever prompt the session was dispatched on. A message
// from an earlier turn is not this report.
func TestReportAlsoSentByPeer(t *testing.T) {
	for _, c := range []struct {
		name  string
		state string
		bg    bool
		old   bool
		along bool
	}{
		{"progress with work running", "progress", true, false, true},
		{"progress stopped", "progress", false, false, false},
		{"done", "done", false, false, false},
		{"blocked", "blocked", false, false, false},
		{"need_user", "need_user", false, false, false},
		{"old prompt done", "done", false, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := endedRunner(t)
			var along []string
			e.r.cfg.TellAlong = func(text string) { along = append(along, text) }
			if c.bg {
				e.r.cfg.Background = func(string) bgtask.State {
					return bgtask.State{Tasks: []bgtask.Task{{ID: "m1", Kind: bgtask.KindMonitor, Last: e.now}}}.At(e.now)
				}
			}
			if c.old {
				e.sendMessagePrompt()
			}
			e.wait(time.Minute)
			e.peerAt(e.now)
			// The Planner answers the message, a question, in a turn of its own.
			e.planner("收到它的消息。")
			e.g.told = nil
			e.wait(time.Second)
			e.reportEnd(reportReply(c.state, "测试全部通过"))
			told := slices.ContainsFunc(e.g.told, func(x string) bool { return strings.Contains(x, "汇报：") })
			if c.along {
				if told || len(along) != 1 || !strings.Contains(along[0], e.key+"（iso 跑测试）汇报：") || !strings.Contains(along[0], "SendMessage 发给过你") {
					t.Fatalf("told = %q, along = %q, want the line along only", e.g.told, along)
				}
			} else {
				if !told || len(along) != 0 || !strings.Contains(e.g.told[len(e.g.told)-1], "也用 SendMessage 给你发过消息") {
					t.Fatalf("told = %q, along = %q, want the line told at once", e.g.told, along)
				}
			}
			if c.state == "progress" && !c.bg && !strings.Contains(e.g.told[len(e.g.told)-1], "不会自己接着做") {
				t.Errorf("told = %q, want the stopped hint", e.g.told)
			}
			if !slices.ContainsFunc(e.g.notes, func(n string) bool { return strings.HasPrefix(n, "📨 "+e.key+" 汇报：") }) {
				t.Errorf("notes = %q, want the 📨 line", e.g.notes)
			}
			e.g.told = nil
			e.wait(time.Minute)
			e.planner("好。")
			if slices.ContainsFunc(e.g.told, func(x string) bool { return strings.Contains(x, "刚向你汇报") }) {
				t.Errorf("told = %q, want no reminder to mark the task", e.g.told)
			}
			if st := e.r.cfg.Tasks.List()[0]; (st.State == task.Done) != (c.state == "done") {
				t.Errorf("task = %+v after a %s report", st, c.state)
			}
		})
	}

	t.Run("earlier turn's message", func(t *testing.T) {
		e := endedRunner(t)
		var along []string
		e.r.cfg.TellAlong = func(text string) { along = append(along, text) }
		e.peerAt(e.now.Add(time.Second))
		e.wait(time.Minute)
		e.end("问过了，接着做")
		e.g.told = nil
		e.wait(time.Minute)
		e.reportEnd(reportReply("done", "做完了"))
		if len(along) != 0 || len(e.g.told) != 1 || !strings.Contains(e.g.told[0], "汇报：完成") || strings.Contains(e.g.told[0], "SendMessage") {
			t.Errorf("told = %q, along = %q, want the line told", e.g.told, along)
		}
	})
}

// TestReceiptsToldAtOnce: a report's line, whatever its state, and a
// dispatch's receipt, started or failed, each go to the Planner as they
// come. The session that takes them is the back's, which the user does not
// talk in: there is no conversation of theirs for a receipt to wait out.
func TestReceiptsToldAtOnce(t *testing.T) {
	for _, state := range []string{"progress", "done", "blocked", "need_user"} {
		t.Run(state, func(t *testing.T) {
			e := endedRunner(t)
			e.reportEnd(reportReply(state, "跑了一半"))
			if n := len(slices.DeleteFunc(slices.Clone(e.g.told), func(x string) bool { return !strings.Contains(x, "汇报：") })); n != 1 {
				t.Errorf("told = %q, want the report's line once", e.g.told)
			}
		})
	}

	r, g, _, side, dir := newRunner(t)
	r.cfg.Tasks = task.New(task.Config{Sessions: side})
	r.Handle(block(`{"type":"dispatch","workspace":"` + filepath.Base(dir) + `","title":"iso 写 hello","model":"","message":"写一个 hello.md"}`))
	if len(g.told) != 1 || !strings.HasPrefix(g.told[0], "已派出：iso 写 hello") {
		t.Errorf("dispatch: told = %q", g.told)
	}
	g.spawnErr = errors.New("拉不起来")
	g.told = nil
	r.Handle(block(`{"type":"dispatch","workspace":"` + filepath.Base(dir) + `","title":"iso 写 world","model":"","message":"写一个 world.md"}`))
	if len(g.told) != 1 || !strings.Contains(g.told[0], "失败") {
		t.Errorf("failed dispatch: told = %q", g.told)
	}
}
