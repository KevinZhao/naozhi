package note

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/journal"
)

// activity.go — what was done for one line of work behind the user's back
// (docs/rfc/planner.md §15.24 第 2 期): the 活动 tab of the line's panel.
// Read from the Planner journal by the line's sessions and its own unit, in
// one pass, like the side notes are; nothing is kept here and no model is
// called. What the line's conversation takes from the journal (Talk) is
// read the same way.

// ActivityWindow and ActivityLimit bound one Activity: what was done in the
// last ActivityWindow, the latest ActivityLimit of it. The window is longer
// than a session's notes': a line lives for weeks, and the read costs the
// same month files either way.
const (
	ActivityWindow = 30 * 24 * time.Hour
	ActivityLimit  = 200
)

// joinWindow is how long after its dispatch a session put on the line is
// the dispatch's own doing (planner/action puts it there once it is up),
// which the dispatch's line tells already.
const joinWindow = 5 * time.Minute

// ActKind is what an Act is. Values are wire-stable.
type ActKind string

const (
	ActNote     ActKind = "note"     // a side note the Planner wrote on a session
	ActLedger   ActKind = "ledger"   // the ledger written: the line, its open items
	ActAsk      ActKind = "ask"      // a "要你处理" item opened or closed
	ActDispatch ActKind = "dispatch" // the Planner dispatched a session
	ActReport   ActKind = "report"   // a session reported to the Planner
	ActCustody  ActKind = "custody"  // custody sent a message for the user, or stopped
	ActTask     ActKind = "task"     // a session's task marked done, or back in progress
	ActReap     ActKind = "reap"     // a done session put away, or reopened
	ActHanded   ActKind = "handed"   // the user's words to the line handed to the Planner
)

// Act is one thing done for a line of work.
type Act struct {
	// ID is stable across reads and unique within the line.
	ID   string    `json:"id"`
	Time time.Time `json:"time"`
	Kind ActKind   `json:"kind"`
	// Key is the session it was done on, "" for the line itself.
	Key string `json:"key,omitempty"`
	// Text says what was done, on one line; Why is what it went by, or the
	// words it was about (a note's ground, a mark's reason, what the user
	// said), "" for none.
	Text string `json:"text"`
	Why  string `json:"why,omitempty"`
}

// Said is what the user said to a line that the gateway handed to the
// Planner, none of the line's sessions taking a message (front.Store.Handed).
type Said struct {
	Time time.Time
	Text string
}

// taskData and reapData are the fields of the journal entries an Act reads
// (planner/task's task_state, planner/reap's record).
type taskData struct {
	Event string `json:"event"`
	State string `json:"state"`
	By    string `json:"by"`
	Why   string `json:"why"`
}

type reapData struct {
	Event string `json:"event"`
}

// Who marked a task, who filed an open item and who closed one, as the page
// says them elsewhere.
var (
	taskBy = map[string]string{"planner": "Planner 判断", "user": "你标记", "auto": "自动完成", "health": "按健康状态", "ended": "会话已结束", "report": "会话汇报完成"}
	itemBy = map[string]string{string(front.FromReport): "会话汇报留下的", string(front.FromPatrol): "巡查", string(front.FromPlanner): "Planner", string(front.FromUser): "你"}
	doneBy = map[string]string{front.ByUser: "你划掉", front.ByPlanner: "Planner", front.ByReport: "会话不再提它", front.ByFact: "PR 或 issue 已合并或关闭", front.ByPatrol: "巡查不再命中"}
	askBy  = map[string]string{"decision": "待你决定", "question": "提问", "error": "失败", "notice": "通知"}
)

// paren is "（s）", "" for an empty s.
func paren(s string) string {
	if s == "" {
		return ""
	}
	return "（" + s + "）"
}

// ledgerAct is what a write of the ledger reads as.
func ledgerAct(c front.Change) (Act, bool) {
	a := Act{Kind: ActLedger}
	who := "Planner "
	switch c.By {
	case front.ByUser:
		who = "你"
	case front.ByGateway:
		who = "网关"
	}
	var parts []string
	if c.Name != "" && c.Event != front.ChangeMade {
		parts = append(parts, "改名为「"+c.Name+"」")
	}
	for _, f := range []struct {
		v          *string
		set, unset string
	}{{c.State, "现状：", "现状清空"}, {c.Next, "下一步：", "下一步清空"}, {c.Waiting, "等：", "不再等谁"}} {
		switch {
		case f.v == nil:
		case *f.v == "":
			parts = append(parts, f.unset)
		default:
			parts = append(parts, f.set+*f.v)
		}
	}
	if c.Decision != "" {
		parts = append(parts, "定了："+c.Decision)
	}
	if n := len(c.Sessions); n > 0 && c.Event != front.ChangeSession {
		parts = append(parts, fmt.Sprintf("挂上 %d 个会话", n))
	}
	detail := strings.Join(parts, "；")
	switch c.Event {
	case front.ChangeMade:
		a.Text = "建了这件事「" + c.Name + "」"
		a.Why = detail
	case front.ChangeUpdate:
		if detail == "" {
			return Act{}, false
		}
		a.Text = who + "更新台账：" + detail
	case front.ChangeClosed:
		a.Text = who + "结束了这件事"
		a.Why = detail
		if c.By == front.ByGateway {
			// The one rule it ends a line by (front.Store.End).
			a.Why = "名下的会话都做完并看过，没有未了事项，三天没有动静"
		}
	case front.ChangeReopened:
		a.Text = who + "重新打开了这件事"
		a.Why = detail
	case front.ChangeSession:
		if len(c.Sessions) != 1 {
			return Act{}, false
		}
		a.Key, a.Text = c.Sessions[0], "会话挂到这件事上"
	case front.ChangeItem:
		a.Text = "记一条未了：" + c.Text + paren(itemBy[c.By])
	case front.ChangeItemDone:
		a.Text = "了结一条未了：" + c.Text + paren(doneBy[c.By])
	case front.ChangeHanded:
		a.Kind, a.Text, a.Why = ActHanded, "这件事没有能接着聊的会话，你的话交给了 Planner 续派", c.Text
	default:
		return Act{}, false
	}
	return a, true
}

// custodyAct is what custody did on a session that the user would want to
// know of afterwards: a message sent for them, a card handed to the Planner,
// a stop. Its switch turning and a message held back are not things done.
func custodyAct(d CustodyData) (string, bool) {
	switch d.Event {
	case "sent":
		text := "托管替你发了一条消息" + paren(d.Reason)
		if d.N > 0 {
			text += fmt.Sprintf(" · 第 %d 次", d.N)
		}
		return text, true
	case "handoff":
		return "托管把提问卡交给 Planner 替你回答" + paren(d.Reason), true
	case CustodyStopped:
		if d.Reason == "" {
			return "托管已停，等你接手", true
		}
		return "托管已停：" + d.Reason, true
	}
	return "", false
}

// act is the Act journal entry e makes for line, whose sessions are keys,
// if any.
func (n *Notes) act(e journal.Entry, keys []string, line string) (Act, bool) {
	a := Act{ID: fmt.Sprintf("%s%d", e.Kind, e.TS.UnixNano()), Time: e.TS}
	if e.Unit == front.Unit(line) {
		_, c, ok := front.ChangeOf(e)
		if !ok {
			return Act{}, false
		}
		l, ok := ledgerAct(c)
		a.Kind, a.Key, a.Text, a.Why = l.Kind, l.Key, l.Text, l.Why
		return a, ok
	}
	mine := slices.Contains(keys, e.Unit)
	switch e.Kind {
	case journal.KindNote:
		d, ok := plannerData(e)
		if !mine || !ok || d.Event != EventWrite {
			return Act{}, false
		}
		a.Kind, a.Key, a.Text, a.Why = ActNote, e.Unit, d.Text, d.Why
	case journal.KindCustody:
		var d CustodyData
		if !mine || json.Unmarshal(e.Data, &d) != nil {
			return Act{}, false
		}
		text, ok := custodyAct(d)
		if !ok {
			return Act{}, false
		}
		a.Kind, a.Key, a.Text = ActCustody, e.Unit, text
	case journal.KindReap:
		var d reapData
		if !mine || json.Unmarshal(e.Data, &d) != nil {
			return Act{}, false
		}
		switch d.Event {
		case "reaped":
			a.Text = "做完后收起了会话，记录还在"
		case "reopened":
			a.Text = "重新打开了会话"
		default:
			return Act{}, false
		}
		a.Kind, a.Key = ActReap, e.Unit
	case journal.KindNotify:
		var t taskData
		if json.Unmarshal(e.Data, &t) != nil {
			return Act{}, false
		}
		if t.Event == "task_state" {
			if !mine {
				return Act{}, false
			}
			switch t.State {
			case "done":
				a.Text = "标为已完成" + paren(taskBy[t.By])
			case "doing":
				a.Text = "标回进行中" + paren(taskBy[t.By])
			default:
				return Act{}, false
			}
			a.Kind, a.Key, a.Why = ActTask, e.Unit, t.Why
			return a, true
		}
		var d notifyData
		if json.Unmarshal(e.Data, &d) != nil || d.ID == "" || d.Event != "open" && d.Event != "close" {
			return Act{}, false
		}
		// The Planner's question is its own unit's item: about the line
		// itself (its source the line's, of no session), or about a session
		// (notify.Item.Task).
		key := e.Unit
		switch {
		case mine:
		case d.Source == front.AskSource(line):
			key = ""
		case n.cfg.About == nil:
			return Act{}, false
		default:
			if key = n.cfg.About(d.ID); key == "" || !slices.Contains(keys, key) {
				return Act{}, false
			}
		}
		title := ""
		if n.cfg.Item != nil {
			title, _ = n.cfg.Item(d.ID)
		}
		word := askBy[d.Kind]
		switch {
		case d.Event == "open":
			a.Text = strings.Join(slices.DeleteFunc([]string{word, title}, func(s string) bool { return s == "" }), "：")
			if a.Text == "" {
				a.Text = "一条通知"
			}
		case d.ClosedBy == "auto" && d.Reason != "":
			// A question that expired says why (notify.Expire).
			a.Text = "已关闭（" + d.Reason + "）"
			a.Why = title
		case d.ClosedBy == "auto":
			a.Text = "已关闭（条件已消失）"
			a.Why = title
		default:
			a.Text = "你处理了" + word
			a.Why = title
		}
		// One item opens and closes: the ID tells the two apart.
		a.Kind, a.Key, a.ID = ActAsk, key, d.Event+"-"+d.ID
	default:
		return Act{}, false
	}
	return a, true
}

// Activity returns what was done for line, whose sessions are keys, in the
// ActivityWindow before now, the latest first, at most ActivityLimit: the
// Planner's notes on its sessions, the writes of the ledger about it, the
// "要你处理" items of its sessions opening and closing, its sessions
// dispatched and reporting, what custody sent for the user, its tasks
// marked and put away, the Planner's questions about the line itself, and
// what the user said to it that was handed to the Planner.
func (n *Notes) Activity(keys []string, line string, now time.Time) []Act {
	since := now.Add(-ActivityWindow)
	out := []Act{}
	if n.cfg.Journal != nil {
		entries, err := n.cfg.Journal.Read(since, now.Add(time.Minute),
			journal.KindNote, journal.KindCustody, journal.KindReap, journal.KindNotify, journal.KindFront)
		if err != nil {
			slog.Warn("line activity: journal read", "line", line, "err", err)
		}
		// One write of the ledger may journal several entries at one
		// instant (a report's leftovers): the later ones are numbered, in
		// the journal's order, which a later read keeps.
		same := map[string]int{}
		for _, e := range entries {
			a, ok := n.act(e, keys, line)
			if !ok {
				continue
			}
			if same[a.ID]++; same[a.ID] > 1 {
				a.ID = fmt.Sprintf("%s-%d", a.ID, same[a.ID])
			}
			out = append(out, a)
		}
	}
	for _, key := range keys {
		if n.cfg.Dispatched != nil {
			if at := n.cfg.Dispatched(key); !at.IsZero() && !at.Before(since) {
				// The ledger's acts on a session are the ones that put it
				// on the line (ledgerAct).
				out = slices.DeleteFunc(out, func(a Act) bool {
					return a.Kind == ActLedger && a.Key == key && !a.Time.Before(at) && a.Time.Sub(at) <= joinWindow
				})
				out = append(out, Act{ID: "dispatch-" + key, Time: at, Kind: ActDispatch, Key: key, Text: "Planner 派出了这个会话"})
			}
		}
		if n.cfg.Reports != nil {
			for _, at := range n.cfg.Reports(key) {
				if !at.Before(since) {
					out = append(out, Act{ID: fmt.Sprintf("report-%s-%d", key, at.UnixNano()), Time: at, Kind: ActReport, Key: key, Text: "会话向 Planner 汇报"})
				}
			}
		}
	}
	slices.SortStableFunc(out, func(a, b Act) int { return b.Time.Compare(a.Time) })
	if len(out) > ActivityLimit {
		out = out[:ActivityLimit]
	}
	return out
}

// Talk is what a line's conversation takes from the journal, in one read:
// the Planner's notes (KindPlanner) on the sessions keys, and what the user
// said to line that was handed to the Planner ("" for no line), both
// written from since on, oldest first. The notes go no further back than
// the Window before now, as on their sessions. The words go back the
// ActivityWindow: they are the user's side of the conversation, which a
// line with no session has nothing else of, and the 活动 tab tells of them
// that long. The marks of the notes the user found useless are read up to
// now whatever since is.
func (n *Notes) Talk(keys []string, line string, since, now time.Time) (notes []Note, said []Said) {
	if n.cfg.Journal == nil || len(keys) == 0 && line == "" {
		return nil, nil
	}
	noted := since
	if floor := now.Add(-Window); noted.Before(floor) {
		noted = floor
	}
	if line == "" {
		since = noted
	} else if floor := now.Add(-ActivityWindow); since.Before(floor) {
		since = floor
	}
	entries, err := n.cfg.Journal.Read(since, now.Add(time.Minute), journal.KindNote, journal.KindFront)
	if err != nil {
		slog.Warn("line conversation: journal read", "keys", len(keys), "err", err)
	}
	useless := map[string]bool{}
	unit := front.Unit(line)
	for _, e := range entries {
		if line != "" && e.Unit == unit {
			if _, c, ok := front.ChangeOf(e); ok && c.Event == front.ChangeHanded {
				said = append(said, Said{Time: e.TS, Text: c.Text})
			}
			continue
		}
		if !slices.Contains(keys, e.Unit) {
			continue
		}
		if d, ok := plannerData(e); ok && d.Event == EventUseless {
			useless[e.Unit+"\x00"+d.ID] = true
		}
		if nt, ok := FromEntry(e); ok && nt.Kind == KindPlanner && !nt.Time.Before(noted) {
			notes = append(notes, nt)
		}
	}
	for i := range notes {
		notes[i].Useless = useless[notes[i].Key+"\x00"+notes[i].ID]
	}
	slices.SortStableFunc(notes, func(a, b Note) int { return a.Time.Compare(b.Time) })
	slices.SortStableFunc(said, func(a, b Said) int { return a.Time.Compare(b.Time) })
	return notes, said
}
