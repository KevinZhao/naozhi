package action

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/notify"
	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/sessionkey"
)

const (
	frontKey = sessionkey.PlannerMainKey
	backKey  = sessionkey.PlannerBgKey
)

// split is a Runner whose Planner is two sessions, every receipt recorded by
// the session it was sent to.
type split struct {
	*fakeGateway
	r *Runner
	// to are the receipts by channel and session.
	told, unrun, refused, watchRefused, patrolRefused, answered map[string][]string
	lookups                                                     []string // by|q
	inbox                                                       *notify.Notifier
	dir                                                         string
	// state is the turn state each session reports: key → what it says.
	outside map[string]string
	words   map[string][]Words
}

func newSplit(t *testing.T) *split {
	t.Helper()
	r, g, inbox, side, dir := newRunner(t)
	s := &split{fakeGateway: g, r: r, inbox: inbox, dir: dir,
		told: map[string][]string{}, unrun: map[string][]string{}, refused: map[string][]string{}, watchRefused: map[string][]string{},
		patrolRefused: map[string][]string{}, answered: map[string][]string{}, outside: map[string]string{}, words: map[string][]Words{}}
	rec := func(m map[string][]string) func(key, text string) error {
		return func(key, text string) error { m[key] = append(m[key], text); return nil }
	}
	r.cfg.Tell = rec(s.told)
	r.cfg.TellUnrun = rec(s.unrun)
	r.cfg.TellRefused = rec(s.refused)
	r.cfg.TellWatchRefused = rec(s.watchRefused)
	r.cfg.TellPatrolRefused = rec(s.patrolRefused)
	r.cfg.TellAnswer = func(key, text string, _ Words) error { s.answered[key] = append(s.answered[key], text); return nil }
	r.cfg.Outside = func(key string) string { return s.outside[key] }
	r.cfg.Words = func(key string) []Words { return s.words[key] }
	r.cfg.Lookup = func(q, _, by string) error { s.lookups = append(s.lookups, by+"|"+q); return nil }
	r.cfg.Fronts = front.New("", nil)
	_ = side
	return s
}

func (s *split) dispatchBlock(title string) string {
	return block(`{"type":"dispatch","workspace":"` + filepath.Base(s.dir) + `","title":"` + title + `","goal":"做好","message":"去做"}`)
}

// A dispatch of the front's that started tells the front nothing by a
// receipt: the conversation gets a line, naming the line of work, and the
// session goes to the front's next snapshot with its key and line. One of the
// back's is told by a receipt as it always was, and starts no such line.
func TestSplitDispatchSuccess(t *testing.T) {
	s := newSplit(t)
	s.r.handle(reply{key: frontKey, words: []Words{{Text: "做吧"}}, text: s.dispatchBlock("费用跟踪 周报")})
	if len(s.spawned) != 1 {
		t.Fatalf("spawned %q", s.spawned)
	}
	if len(s.told[frontKey])+len(s.told[backKey]) != 0 {
		t.Errorf("a receipt for a dispatch that started: %v", s.told)
	}
	if len(s.notes) != 1 || !strings.HasPrefix(s.notes[0], "已派出：费用跟踪 周报（工作线「费用跟踪 周报」）") || strings.Contains(s.notes[0], sessionkey.TaskKeyPrefix) {
		t.Errorf("notes = %q", s.notes)
	}
	if len(s.dispatched) != 1 || s.dispatched[0].Key != s.spawned[0] || s.dispatched[0].Title != "费用跟踪 周报" || s.dispatched[0].Front == "" || s.dispatched[0].FrontName != "费用跟踪 周报" {
		t.Errorf("dispatched = %+v", s.dispatched)
	}
	if m, _ := s.r.cfg.Sessions.Get(s.spawned[0]); m.Parent != frontKey || m.Front != s.dispatched[0].Front {
		t.Errorf("sidecar parent %q front %q", m.Parent, m.Front)
	}

	// The back's dispatch (a patrol or a report's follow-up) has no front to
	// tell: the back is told by a receipt, and no line is written.
	s.notes = nil
	s.r.handle(reply{key: backKey, text: s.dispatchBlock("清 worktree")})
	if len(s.told[backKey]) != 1 || !strings.Contains(s.told[backKey][0], "已派出：清 worktree（task:") || len(s.told[frontKey]) != 0 {
		t.Errorf("told = %v", s.told)
	}
	if len(s.notes) != 0 || len(s.dispatched) != 1 {
		t.Errorf("a line for the back's dispatch: notes %q, dispatched %d", s.notes, len(s.dispatched))
	}
	if m, _ := s.r.cfg.Sessions.Get(s.spawned[1]); m.Parent != backKey {
		t.Errorf("sidecar parent %q, want the back", m.Parent)
	}
}

// A dispatch that did not start is told to the session whose reply asked for
// it, and is a line in the conversation either way.
func TestSplitDispatchFailureGoesBack(t *testing.T) {
	for _, from := range []string{frontKey, backKey} {
		s := newSplit(t)
		s.spawnErr = errString("max_procs full")
		s.r.handle(reply{key: from, words: []Words{{Text: "做吧"}}, text: s.dispatchBlock("清 worktree")})
		other := frontKey
		if from == frontKey {
			other = backKey
		}
		if len(s.told[from]) != 1 || !strings.Contains(s.told[from][0], "max_procs full") || len(s.told[other]) != 0 {
			t.Errorf("from %s: told = %v", from, s.told)
		}
		if len(s.notes) != 1 || !strings.Contains(s.notes[0], "派出「清 worktree」失败") || len(s.dispatched) != 0 {
			t.Errorf("from %s: notes %q, dispatched %+v", from, s.notes, s.dispatched)
		}
	}
}

type errString string

func (e errString) Error() string { return string(e) }

// The receipt of the blocks a reply did not run goes to the session that
// wrote the reply, by the channel its turn's kind picks; a turn answering
// such a receipt gets none of its own.
func TestSplitReceiptsGoBack(t *testing.T) {
	bad := block(`{"type":"read_external"}`)
	for _, c := range []struct {
		name  string
		from  string
		state func(*split)
		got   func(*split) map[string][]string
	}{
		{"front, an ordinary turn", frontKey, func(*split) {}, func(s *split) map[string][]string { return s.unrun }},
		{"back, an ordinary turn", backKey, func(*split) {}, func(s *split) map[string][]string { return s.unrun }},
		{"back, outside content", backKey, func(s *split) { s.outside[backKey] = "巡检" }, func(s *split) map[string][]string { return s.refused }},
		// The front's own lookup is outside content on the front.
		{"front, a lookup's answer", frontKey, func(s *split) { s.outside[frontKey] = "网页查询结果" }, func(s *split) map[string][]string { return s.refused }},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSplit(t)
			c.state(s)
			s.r.handle(reply{key: c.from, outside: s.outside[c.from], text: bad})
			other := frontKey
			if c.from == frontKey {
				other = backKey
			}
			got := c.got(s)
			if len(got[c.from]) != 1 || len(got[other]) != 0 {
				t.Errorf("receipts = %v, want one to %s", got, c.from)
			}
			// The turn that answers it runs no receipt of its own.
			s.r.handle(reply{key: c.from, outside: s.outside[c.from], unrunTurn: true, text: bad})
			if len(c.got(s)[c.from]) != 1 {
				t.Errorf("a receipt answered with a receipt: %v", c.got(s))
			}
		})
	}
}

// A question remembers who asked it: the user's answer goes back to that
// session. A card opened before there were two, with no asker, is the
// front's. One naming a task still goes by the gateway to that session, and
// the asker is told it did.
func TestSplitAnswerGoesToAsker(t *testing.T) {
	s := newSplit(t)
	s.r.handle(reply{key: backKey, text: block(`{"type":"ask","question":"要合并吗？","options":["合","不合"]}`)})
	s.r.handle(reply{key: frontKey, words: []Words{{Text: "问问"}}, text: block(`{"type":"ask","question":"选哪个？","options":["甲","乙"]}`)})
	open, _ := s.inbox.List(0)
	var bgCard, frontCard notify.Item
	for _, it := range open {
		switch {
		case strings.HasPrefix(it.Title, "要合并"):
			bgCard = it
		case strings.HasPrefix(it.Title, "选哪个"):
			frontCard = it
		}
	}
	if bgCard.ID == "" || frontCard.ID == "" {
		t.Fatalf("cards: %+v", open)
	}
	// The card is the Planner's whichever asked: the page opens it there.
	if bgCard.Unit != frontKey || frontCard.Unit != frontKey {
		t.Errorf("units %q, %q", bgCard.Unit, frontCard.Unit)
	}
	if err := s.inbox.Decide(bgCard.ID, "合"); err != nil {
		t.Fatal(err)
	}
	if err := s.inbox.Decide(frontCard.ID, "甲"); err != nil {
		t.Fatal(err)
	}
	if len(s.answered[backKey]) != 1 || !strings.Contains(s.answered[backKey][0], "要合并吗？") || !strings.HasSuffix(s.answered[backKey][0], "合") {
		t.Errorf("the back's answer: %q", s.answered[backKey])
	}
	if len(s.answered[frontKey]) != 1 || !strings.Contains(s.answered[frontKey][0], "选哪个？") || !strings.HasSuffix(s.answered[frontKey][0], "甲") {
		t.Errorf("the front's answer: %q", s.answered[frontKey])
	}

	// The back's conversation is short: by the time the user answers, the one
	// that asked may be gone. What the back wrote beside its question goes
	// with the answer, quoted as its own words of then, the blocks left out.
	s.r.handle(reply{key: backKey, text: "task:abc 汇报完成，PR 已开，CI 通过。\n" + block(`{"type":"ask","question":"现在发版吗？","options":["发","先不发"]}`) + "\n收尾。"})
	open, _ = s.inbox.List(0)
	for _, it := range open {
		if strings.HasPrefix(it.Title, "现在发版") {
			if err := s.inbox.Decide(it.ID, "发"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := s.answered[backKey]; len(got) != 2 || !strings.Contains(got[1], "你问用户的「现在发版吗？」，用户的回答：发。") ||
		!strings.HasSuffix(got[1], "「task:abc 汇报完成，PR 已开，CI 通过。 收尾。」") || strings.Contains(got[1], "naozhi-action") {
		t.Errorf("the back's answer with what it said: %q", got)
	}

	// A card with no asker: the front's.
	s.r.handle(reply{key: frontKey, words: []Words{{Text: "问问"}}, text: block(`{"type":"ask","question":"旧的？","options":["是"]}`)})
	open, _ = s.inbox.List(0)
	var old notify.Item
	for _, it := range open {
		if strings.HasPrefix(it.Title, "旧的") {
			old = it
		}
	}
	old.Decision.Payload = []byte(`{"question":"旧的？"}`)
	if err := s.r.decideAsk(old, "是"); err != nil {
		t.Fatal(err)
	}
	if len(s.answered[frontKey]) != 2 || len(s.answered[backKey]) != 2 {
		t.Errorf("answered = %v", s.answered)
	}
}

// A question with no options is answered by the user writing in the Planner
// conversation, the front's: the front may ask so, the back may not. The
// back's is not asked and comes back in its receipt, with no line in the
// conversation, the block being one it wrote right.
func TestSplitBackAskNeedsOptions(t *testing.T) {
	open := block(`{"type":"ask","question":"下一步做什么？","options":[]}`)
	s := newSplit(t)
	s.r.handle(reply{key: frontKey, words: []Words{{Text: "问问"}}, text: open})
	if cards, _ := s.inbox.List(0); len(cards) != 1 || cards[0].Decision != nil || !strings.Contains(cards[0].Why, "在 Planner 对话里回复") {
		t.Fatalf("the front's question: %+v", cards)
	}
	if len(s.unrun[frontKey]) != 0 {
		t.Errorf("the front's question refused: %q", s.unrun[frontKey])
	}

	s = newSplit(t)
	s.r.handle(reply{key: backKey, text: open})
	if cards, _ := s.inbox.List(0); len(cards) != 0 {
		t.Errorf("the back's question with no options was asked: %+v", cards)
	}
	if len(s.unrun[backKey]) != 1 || !strings.Contains(s.unrun[backKey][0], "第 1 块（ask「下一步做什么？」）：这个提问没有 options") || len(s.unrun[frontKey]) != 0 {
		t.Errorf("receipts = %v, want one to the back", s.unrun)
	}
	if len(s.notes) != 0 {
		t.Errorf("notes = %q, want none", s.notes)
	}
}

// A status block answers the receipt of a turn that ended without a report
// whichever session wrote it: the user may have the front mark the task. The
// task's next unreported turn end is told the back again.
func TestSplitStatusRearmsFromEither(t *testing.T) {
	for _, from := range []string{backKey, frontKey} {
		e := endedRunner(t)
		e.end("改好了一半")
		if n := len(e.receipts()); n != 1 {
			t.Fatalf("%s: receipts %d, want the turn end told", from, n)
		}
		e.wait(5 * time.Minute)
		e.r.Result(from, block(`{"type":"status","task":"`+e.key+`","state":"doing","why":"还没做完"}`))
		e.r.handle(<-e.r.ch)
		e.wait(2 * doingQuiet)
		e.end("又一轮没汇报")
		e.fire()
		if n := len(e.receipts()); n != 2 {
			t.Errorf("a doing block by %s: receipts %d, want the later turn end told", from, n)
		}
	}
}

// A lookup is the back's: the front has a session's own tools and searches
// with them (D149), so its lookup block is not run and its receipt says to
// look it up itself — a lookup's answer is outside content, and no turn of
// the front's is started by any.
func TestSplitLookupIsTheBacks(t *testing.T) {
	s := newSplit(t)
	s.r.handle(reply{key: frontKey, words: []Words{{Text: "查"}}, text: block(`{"type":"lookup","q":"费用跟踪的报价","why":"用户问"}`)})
	s.r.handle(reply{key: backKey, text: block(`{"type":"lookup","q":"另一件事","why":"x"}`)})
	if !slices.Equal(s.lookups, []string{backKey + "|另一件事"}) {
		t.Errorf("lookups = %q, want the back's alone", s.lookups)
	}
	if len(s.unrun[frontKey]) != 1 || !strings.Contains(s.unrun[frontKey][0], "你自己有搜索和读网页的工具，直接查") || len(s.unrun[backKey]) != 0 {
		t.Errorf("receipts of blocks not run = %v, want the front told to look it up itself", s.unrun)
	}
}

// The back cannot speak in the conversation, so the receipts it gets send it
// to the blocks that reach the user: its dispatch's receipt no longer tells
// it to report there, and a turn outside content started is told to ask.
func TestSplitBackReceiptsNameNoConversation(t *testing.T) {
	s := newSplit(t)
	s.r.handle(reply{key: backKey, text: s.dispatchBlock("清 worktree")})
	if len(s.told[backKey]) != 1 || !strings.Contains(s.told[backKey][0], "网关一行转给你") || strings.Contains(s.told[backKey][0], "在对话里") {
		t.Errorf("the back's dispatch receipt = %q", s.told[backKey])
	}
	s.outside[backKey] = "巡检"
	s.r.handle(reply{key: backKey, outside: "巡检", text: s.dispatchBlock("回一封邮件")})
	if len(s.refused[backKey]) != 1 || !strings.Contains(s.refused[backKey][0], "就用 ask（带 options）问用户，他同意的那一轮再做") ||
		strings.Contains(s.refused[backKey][0], "在对话里") {
		t.Errorf("the outside turn's receipt = %q", s.refused[backKey])
	}
	s.r.handle(reply{key: backKey, watch: true, text: s.dispatchBlock("顺手修一下")})
	if len(s.watchRefused[backKey]) != 1 || strings.Contains(s.watchRefused[backKey][0], "在对话里") {
		t.Errorf("the watch turn's receipt = %q", s.watchRefused[backKey])
	}
}

// The result of either session is a reply; another key's is not. A reply is
// judged by the turn state of its own session, and the time its turn ran in
// is counted from that session's last reply: two sessions answering by turns
// do not take each other's span.
func TestSplitResultByKey(t *testing.T) {
	s := newSplit(t)
	r := s.r
	var asked []string
	r.cfg.PatrolTurn = func(key string) bool { asked = append(asked, "patrol:"+key); return key == backKey }
	r.cfg.WatchTurn = func(key string) bool { asked = append(asked, "watch:"+key); return false }
	s.words[frontKey] = []Words{{Text: "做吧"}}
	text := block(`{"type":"note","key":"x","text":"y"}`)

	clock := r.cfg.Now()
	startFront, startBack := r.last[frontKey], r.last[backKey]
	step := 0
	r.cfg.Now = func() time.Time { step++; return clock.Add(time.Duration(step) * time.Minute) }
	r.Result(frontKey, text)
	f1 := <-r.ch
	r.Result(backKey, text)
	b1 := <-r.ch
	r.Result(frontKey, text)
	f2 := <-r.ch
	r.Result("task:abc", "no fence")
	r.Result("dashboard:direct:u:general", text)
	select {
	case rep := <-r.ch:
		t.Fatalf("a reply from %q", rep.key)
	default:
	}

	if f1.key != frontKey || b1.key != backKey || f2.key != frontKey {
		t.Fatalf("keys %q %q %q", f1.key, b1.key, f2.key)
	}
	if len(f1.words) != 1 || len(b1.words) != 0 || b1.patrol != true || f1.patrol {
		t.Errorf("turn state mixed up: front %+v back %+v", f1, b1)
	}
	if !f1.from.Equal(startFront) || !b1.from.Equal(startBack) || !f2.from.Equal(f1.to) || b1.from.Equal(f1.to) {
		t.Errorf("spans: f1 %v..%v b1 %v..%v f2 %v..%v", f1.from, f1.to, b1.from, b1.to, f2.from, f2.to)
	}
	if !slices.Contains(asked, "patrol:"+frontKey) || !slices.Contains(asked, "patrol:"+backKey) {
		t.Errorf("asked = %q", asked)
	}
}

// What the dispatched sessions did is the back's to hear: custody's choice
// handed over, a report's line, a turn's end. The front's replies are not
// checked for the reports the back took.
func TestSplitReportsGoToBack(t *testing.T) {
	s := newSplit(t)
	r := s.r
	r.cfg.Tasks = nil
	r.cfg.Custody = &fakeCustody{on: map[string]bool{"task:abc": true}, settled: true}
	if err := r.HandOff("task:abc", "在问用户：先修哪个？选项：A / B"); err != nil {
		t.Fatal(err)
	}
	if len(s.told[backKey]) != 1 || len(s.told[frontKey]) != 0 {
		t.Errorf("told = %v, want the hand-off to the back", s.told)
	}
}
