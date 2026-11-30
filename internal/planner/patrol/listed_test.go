package patrol

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/planner/front"
)

// The sizes as a deep check's output spells them.
const (
	sizeM = `"M"`
	sizeL = `"L"`
)

// The deep check's record as v0.12 read it, key for key: that version
// refuses a file with a key it does not know, so what this version writes
// must still decode into it. This guards one thing, going back from the
// version that brought StateListed (v0.13) to v0.12 with the records it
// wrote. Once that is no longer a way back anyone takes — the release after
// v0.13 is out — delete these types and the read at the end of
// TestListedFromEarlierVersion: a key added to the record then is not a
// regression, only a file an older naozhi does not read.
type (
	stateV012 struct {
		V         int          `json:"v"`
		Workspace string       `json:"workspace"`
		Week      string       `json:"week,omitempty"`
		Tries     int          `json:"tries,omitempty"`
		Repo      string       `json:"repo,omitempty"`
		Head      string       `json:"head,omitempty"`
		Checked   time.Time    `json:"checked,omitzero"`
		Last      *runV012     `json:"last,omitempty"`
		Findings  []recordV012 `json:"findings"`
	}
	runV012 struct {
		ID       string    `json:"id"`
		Trigger  string    `json:"trigger"`
		Started  time.Time `json:"started"`
		Ended    time.Time `json:"ended"`
		State    string    `json:"state"`
		Error    string    `json:"error,omitempty"`
		Head     string    `json:"head,omitempty"`
		Findings int       `json:"findings"`
		New      int       `json:"new"`
		Dropped  int       `json:"dropped"`
	}
	recordV012 struct {
		ID         string    `json:"id"`
		Title      string    `json:"title"`
		Kind       string    `json:"kind"`
		Evidence   []string  `json:"evidence"`
		Impact     string    `json:"impact"`
		Fix        string    `json:"fix"`
		Size       string    `json:"size"`
		Reversible bool      `json:"reversible"`
		Confidence string    `json:"confidence"`
		Links      []string  `json:"links,omitempty"`
		First      time.Time `json:"first"`
		Seen       time.Time `json:"seen"`
		State      string    `json:"state"`
		Pending    bool      `json:"pending,omitempty"`
		Sent       int       `json:"sent,omitempty"`
		Task       string    `json:"task,omitempty"`
		Item       string    `json:"item,omitempty"`
		PR         string    `json:"pr,omitempty"`
		CI         string    `json:"ci,omitempty"`
		Looked     time.Time `json:"looked,omitzero"`
		Ready      time.Time `json:"ready,omitzero"`
		Surfaced   time.Time `json:"surfaced,omitzero"`
		Disposed   time.Time `json:"disposed,omitzero"`
		Adopted    bool      `json:"adopted,omitempty"`
		Tallied    bool      `json:"tallied,omitempty"`
	}
)

// TestListedNotFiled (§15.24, D151): a medium or large finding is listed
// for the user from the moment it is found and is never an open item of
// the gateway's making — not when the Planner's turn says nothing of it,
// not when that turn fails, not when the Planner writes an item for it, not
// when a question about it is refused. The small ones go on as before.
func TestListedNotFiled(t *testing.T) {
	d := newDeep(t)
	d.repo(wsA, "gateway", "a")
	d.at(wsA, 0)
	d.found(finding("bug-small", nil),
		finding("debt-medium", map[string]string{"kind": `"debt"`, "size": sizeM, "title": `"退避有两份实现"`}),
		finding("risk-large", map[string]string{"kind": `"risk"`, "size": sizeL, "title": `"会话表没有上限"`}))
	if got := states(d.state(wsA)); got != "bug-small=told debt-medium=listed risk-large=listed" {
		t.Fatalf("as found: %s", got)
	}
	want := []Listed{
		{Ref: ref("debt-medium"), Title: "退避有两份实现", Workspace: wsA, First: d.now},
		{Ref: ref("risk-large"), Title: "会话表没有上限", Workspace: wsA, First: d.now},
	}
	listed := func() []Listed {
		got := d.p.Listed()
		for i := range got {
			got[i].First = got[i].First.In(d.now.Location())
		}
		return got
	}
	if got := listed(); !slices.Equal(got, want) {
		t.Fatalf("Listed() = %+v, want %+v", got, want)
	}
	// The Planner writes an item for the medium one: it is not filed, and
	// the Planner is told why.
	if known, filed, err := d.p.File(ref("debt-medium"), "退避合成一份（Planner 的话）", "gateway-refactor"); !known || filed || !errors.Is(err, front.ErrPatrolListed) {
		t.Errorf("File of a listed finding = %v, %v, %v; want it known, not filed and said to be listed", known, filed, err)
	}
	// The turn ends having said nothing more: only the small one is filed.
	d.over(nil)
	d.later(handGrace + time.Minute)
	if got := states(d.state(wsA)); got != "bug-small=item debt-medium=listed risk-large=listed" {
		t.Fatalf("after the turn: %s", got)
	}
	if got := d.open(); !slices.Equal(got, []string{"patrol:" + ref("bug-small") + "|重连时会话为空会崩"}) {
		t.Fatalf("open items %q, want the small finding's alone", got)
	}
	// Nothing more comes of them by themselves, and they are handed over
	// once.
	d.later(time.Hour)
	d.later(7 * day)
	if len(d.blocks()) != 1 || len(d.items.Items()) != 1 || !slices.Equal(listed(), want) {
		t.Errorf("a week on: %d blocks, %d items, listed %+v", len(d.blocks()), len(d.items.Items()), d.p.Listed())
	}
	// The daily brief does not name them as new; the weekly sum has them.
	rep := d.p.Brief(d.now.Add(-30 * day))
	if len(rep.New) != 1 || rep.New[0].Kind != "bug" {
		t.Errorf("new findings in the brief: %+v, want the small one alone", rep.New)
	}
	if got := rep.Listed; len(got) != 2 || got[0] != (NewFinding{Title: "退避有两份实现", Kind: "debt", Workspace: "gateway"}) || got[1].Title != "会话表没有上限" {
		t.Errorf("listed in the brief: %+v", got)
	}
	// One more found since: the week's sum leads with it, or every week
	// would name the same oldest few; the page keeps them as they came.
	d.found(finding("debt-medium", map[string]string{"kind": `"debt"`, "size": sizeM, "title": `"退避有两份实现"`}),
		finding("debt-newer", map[string]string{"kind": `"debt"`, "size": sizeM, "title": `"重连路径没有测试"`}))
	if got := d.p.Brief(d.now.Add(-30 * day)).Listed; len(got) != 3 || got[0].Title != "重连路径没有测试" {
		t.Errorf("listed in the brief: %+v, want the newest first", got)
	}
	if got := d.p.Listed(); len(got) != 3 || got[2].Ref != ref("debt-newer") {
		t.Errorf("Listed() = %+v, want the oldest first", got)
	}
}

// TestListedJudgedAgain: the size is the deep check's to judge each week. A
// listed finding it now calls small leaves the list and goes to the Planner
// as a small one does, which may have it fixed with no word of the user's;
// a small one filed as an open item that it now calls larger is listed, its
// item closed.
func TestListedJudgedAgain(t *testing.T) {
	d := newDeep(t)
	d.repo(wsA, "gateway", "a")
	d.at(wsA, 0)
	d.found(finding("bug-shrinks", map[string]string{"size": sizeM}), finding("bug-grows", nil))
	d.over(nil)
	d.later(handGrace + time.Minute)
	if got := states(d.state(wsA)); got != "bug-shrinks=listed bug-grows=item" || len(d.blocks()) != 1 {
		t.Fatalf("the first week: %s, %d blocks", got, len(d.blocks()))
	}
	if _, err := d.p.CanDispatch(ref("bug-shrinks"), true); err == nil {
		t.Fatal("a medium finding may be dispatched with no word of the user's")
	}

	d.now = d.now.Add(7 * day)
	d.found(finding("bug-shrinks", nil), finding("bug-grows", map[string]string{"size": sizeL}))
	blocks := d.blocks()
	if len(blocks) != 2 || !strings.Contains(blocks[1], `"ref":"`+ref("bug-shrinks")+`"`) || !strings.Contains(blocks[1], `"size":"S"`) ||
		!strings.Contains(blocks[1], `"auto":true`) || strings.Contains(blocks[1], ref("bug-grows")) || strings.Contains(blocks[1], "上次交给你") {
		t.Fatalf("blocks after the second check: %q; want the one now small handed over as new, alone", blocks)
	}
	if r, _ := d.p.Finding(ref("bug-shrinks")); r.State != StateTold || r.Sent != 1 || len(d.p.Listed()) != 0 {
		t.Errorf("the one now small: %+v, %d listed", r, len(d.p.Listed()))
	}
	if _, err := d.p.CanDispatch(ref("bug-shrinks"), true); err != nil {
		t.Errorf("the one now small may not be dispatched: %v", err)
	}
	// The round lists the one now large and closes its item.
	d.later(time.Hour)
	if r, _ := d.p.Finding(ref("bug-grows")); r.State != StateListed || r.Item != "" || len(d.open()) != 0 {
		t.Errorf("the one now large: %+v, open items %q", r, d.open())
	}
	if got := d.p.Listed(); len(got) != 1 || got[0].Ref != ref("bug-grows") {
		t.Errorf("Listed() = %+v", got)
	}
}

// TestListedJudgedSmallAsked: a listed finding the user was asked about, or
// answered a question of, stays theirs when a later check calls it small:
// handed back as new it could be fixed with no word of theirs beside the
// question. One asked about in a turn the user started is on no record, so
// it is handed back, and its card closes with that.
func TestListedJudgedSmallAsked(t *testing.T) {
	d := newDeep(t)
	d.repo(wsA, "gateway", "a")
	d.at(wsA, 0)
	medium := map[string]string{"size": sizeM}
	d.found(finding("bug-asked", medium), finding("bug-answered", medium), finding("bug-theirs", medium), finding("bug-plain", medium))
	d.over(nil)
	if err := d.p.Surface(ref("bug-asked"), "ask", true); err != nil {
		t.Fatal(err)
	}
	if _, err := d.p.Decided(ref("bug-answered"), "下周再说"); err != nil {
		t.Fatal(err)
	}
	if err := d.p.Surface(ref("bug-theirs"), "ask", false); err != nil {
		t.Fatal(err)
	}
	if got := states(d.state(wsA)); got != "bug-asked=listed bug-answered=listed bug-theirs=listed bug-plain=listed" {
		t.Fatalf("the first week: %s", got)
	}
	d.cardsClosed()

	d.now = d.now.Add(7 * day)
	d.found(finding("bug-asked", nil), finding("bug-answered", nil), finding("bug-theirs", nil), finding("bug-plain", nil))
	if got := states(d.state(wsA)); got != "bug-asked=listed bug-answered=listed bug-theirs=told bug-plain=told" {
		t.Errorf("after the check that calls them small: %s", got)
	}
	blocks := d.blocks()
	if last := blocks[len(blocks)-1]; len(blocks) != 2 || strings.Contains(last, ref("bug-asked")) || strings.Contains(last, ref("bug-answered")) ||
		!strings.Contains(last, ref("bug-theirs")) || !strings.Contains(last, ref("bug-plain")) {
		t.Errorf("blocks: %q; want the two nobody was asked about on record handed over, alone", blocks)
	}
	for _, id := range []string{"bug-asked", "bug-answered"} {
		if r, _ := d.p.Finding(ref(id)); r.Size != SizeS || r.Pending {
			t.Errorf("%s: %+v, want it listed with its new size", id, r)
		}
	}
	closed := d.cardsClosed()
	slices.Sort(closed)
	if len(closed) != 2 || !strings.HasPrefix(closed[0], ref("bug-plain")+"|这条发现这次判成了小的") || !strings.HasPrefix(closed[1], ref("bug-theirs")+"|") {
		t.Errorf("cards closed %q, want those of the two handed back", closed)
	}
}

// TestListedTurnFailed: a turn that failed takes nothing from a listed
// finding, which is not handed over a second time; the small one of the
// same batch goes again as before.
func TestListedTurnFailed(t *testing.T) {
	d := newDeep(t)
	d.repo(wsA, "gateway", "a")
	d.at(wsA, 0)
	d.found(finding("bug-small", nil), finding("debt-medium", map[string]string{"size": sizeM}))
	d.over(os.ErrDeadlineExceeded)
	d.later(time.Hour)
	blocks := d.blocks()
	if len(blocks) != 2 || !strings.Contains(blocks[1], ref("bug-small")) || strings.Contains(blocks[1], ref("debt-medium")) {
		t.Fatalf("blocks after the failed turn: %q", blocks)
	}
	if got := states(d.state(wsA)); got != "bug-small=told debt-medium=listed" || len(d.p.Listed()) != 1 {
		t.Errorf("after the failed turn: %s, %d listed", got, len(d.p.Listed()))
	}
}

// TestListedSettled: a listed finding leaves the list by the user's say —
// 做 hands it to the Planner in their words and it is an open item from
// then on, 不做 and 这类别再提 turn it down — or by the Planner letting it
// be. A question about it leaves it listed, and counts towards the day's
// cap as any.
func TestListedSettled(t *testing.T) {
	d := newDeep(t)
	d.repo(wsA, "gateway", "a")
	d.at(wsA, 0)
	d.found(finding("debt-do", map[string]string{"kind": `"debt"`, "size": sizeM}),
		finding("risk-skip", map[string]string{"kind": `"risk"`, "size": sizeL}),
		finding("doc-mute", map[string]string{"kind": doc, "size": sizeM}),
		finding("doc-other", map[string]string{"kind": doc, "size": sizeL}),
		finding("bug-pass", map[string]string{"size": sizeM}),
		finding("bug-ask", map[string]string{"size": sizeM}))
	refs := func() []string {
		var out []string
		for _, l := range d.p.Listed() {
			out = append(out, strings.TrimPrefix(l.Ref, wsA+"/"))
		}
		return out
	}
	if got := refs(); len(got) != 6 {
		t.Fatalf("listed %q, want all six", got)
	}

	if err := d.p.Surface(ref("bug-ask"), "ask", true); err != nil {
		t.Fatal(err)
	}
	if r, _ := d.p.Finding(ref("bug-ask")); r.State != StateListed || r.Surfaced.IsZero() {
		t.Errorf("asked about: %+v, want it listed still and counted for the day", r)
	}
	if known, err := d.p.Pass(ref("bug-pass")); !known || err != nil {
		t.Fatalf("Pass = %v, %v", known, err)
	}
	if err := d.p.Decide(ref("debt-do"), ChoiceDo); err != nil {
		t.Fatal(err)
	}
	if got := d.told(); len(got) != 1 || !strings.HasPrefix(got[0], "做|") || !strings.Contains(got[0], `"size":"M"`) {
		t.Errorf("the Planner was told %q, want the user's 做 with the finding", got)
	}
	if err := d.p.Decide(ref("risk-skip"), ChoiceSkip); err != nil {
		t.Fatal(err)
	}
	if err := d.p.Decide(ref("doc-mute"), ChoiceMuteKind); err != nil {
		t.Fatal(err)
	}
	if got := states(d.state(wsA)); got != "debt-do=doing risk-skip=declined doc-mute=declined doc-other=declined bug-pass=passed bug-ask=listed" {
		t.Errorf("records: %s", got)
	}
	if got := refs(); !slices.Equal(got, []string{"bug-ask"}) {
		t.Errorf("listed %q, want the one asked about alone", got)
	}
	// Said to do, it shows as the open item it is until a task has it.
	if got := d.open(); !slices.Equal(got, []string{"patrol:" + ref("debt-do") + "|重连时会话为空会崩"}) {
		t.Errorf("open items %q", got)
	}
	// The user's dispatch takes it; the task over with nothing to show, it
	// keeps the item it has.
	d.atWork["task:t1"] = true
	d.p.Dispatched(ref("debt-do"), "task:t1")
	d.set(func() { d.atWork["task:t1"] = false })
	d.later(time.Hour)
	if r, _ := d.p.Finding(ref("debt-do")); r.State != StateItem || r.Item == "" {
		t.Errorf("after its task ended: %+v", r)
	}
	// The Planner lets the one it asked about be: the question closes with
	// it, or the card would go on asking about a finding that is over.
	d.cardsClosed()
	if known, err := d.p.Pass(ref("bug-ask")); !known || err != nil {
		t.Fatalf("Pass of the one asked about = %v, %v", known, err)
	}
	if got := d.cardsClosed(); len(got) != 1 || !strings.HasPrefix(got[0], ref("bug-ask")+"|Planner 已放过") {
		t.Errorf("cards closed %q, want the question about the finding let be", got)
	}
	if got := refs(); len(got) != 0 {
		t.Errorf("listed %q after the Planner let the last one be", got)
	}
	// The workspace taken out of the patrol takes the listed ones along.
	d.found(finding("debt-last", map[string]string{"kind": `"debt"`, "size": sizeM}))
	if got := refs(); !slices.Equal(got, []string{"debt-last"}) {
		t.Fatalf("listed %q", got)
	}
	if err := d.p.MuteWorkspace(wsA); err != nil {
		t.Fatal(err)
	}
	if got := refs(); len(got) != 0 {
		t.Errorf("listed %q after the workspace left the patrol", got)
	}
}

// TestListedTaskLeft: a listed finding dispatched on the user's word in
// the conversation (no 做 clicked, so no item) goes back to the list when
// its task ends with nothing to show, not into the ledger.
func TestListedTaskLeft(t *testing.T) {
	d := newDeep(t)
	d.repo(wsA, "gateway", "a")
	d.at(wsA, 0)
	d.found(finding("debt-medium", map[string]string{"size": sizeM}))
	if _, err := d.p.CanDispatch(ref("debt-medium"), true); err == nil {
		t.Fatal("a medium finding dispatched with no word of the user's")
	}
	if _, err := d.p.CanDispatch(ref("debt-medium"), false); err != nil {
		t.Fatalf("the user's dispatch: %v", err)
	}
	d.atWork["task:t1"] = true
	d.p.Dispatched(ref("debt-medium"), "task:t1")
	if len(d.p.Listed()) != 0 {
		t.Fatal("listed while a task has it")
	}
	d.set(func() { d.atWork["task:t1"] = false })
	d.later(time.Hour)
	if r, _ := d.p.Finding(ref("debt-medium")); r.State != StateListed || r.Item != "" || len(d.items.Items()) != 0 {
		t.Errorf("after its task ended: %+v, %d items; want it listed again", r, len(d.items.Items()))
	}
	// The next deep check is told where it stands.
	d.found(finding("debt-medium", map[string]string{"size": sizeM}))
	if text := d.calls[len(d.calls)-1].text; !strings.Contains(text, "- debt-medium · 重连时会话为空会崩 · 已列出，等用户处置") {
		t.Errorf("the next check is not told the finding is listed:\n%s", text)
	}
	// The task taken up again reports its pull request: the finding's all
	// the same, and an open item saying so from then on.
	d.set(func() { d.atWork["task:t1"] = true })
	d.p.Reported(ref("debt-medium"), "task:t1", "done", []string{"https://github.com/owner/gateway/pull/52"})
	if r, _ := d.p.Finding(ref("debt-medium")); r.State != StatePR || r.Item == "" || len(d.p.Listed()) != 0 {
		t.Errorf("after the task's report: %+v", r)
	}
	if got := d.open(); !slices.Equal(got, []string{"patrol:" + ref("debt-medium") + "|已备好 PR #52：重连时会话为空会崩"}) {
		t.Errorf("open items %q", got)
	}
}

// TestListedLeftByPlanner: a medium finding an earlier version handed to
// the Planner twice with nothing coming of it is listed, not filed, by
// whichever comes first: the round, or the end of a deep check asked for.
func TestListedLeftByPlanner(t *testing.T) {
	d := newDeep(t)
	d.repo(wsA, "gateway", "a")
	stamp := now.Add(-3 * day).Format(time.RFC3339)
	old := `{"v":1,"workspace":"` + wsA + `","findings":[{"id":"debt-told","title":"退避有两份实现","kind":"debt","evidence":["a.go:2"],"impact":"x","fix":"y",` +
		`"size":"M","reversible":true,"confidence":"high","first":"` + stamp + `","seen":"` + stamp + `","state":"told","sent":2}]}`
	if err := os.MkdirAll(d.cfg.Dir+"/"+deepDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.p.deepPath(wsA), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	d.found()
	if got := states(d.state(wsA)); got != "debt-told=listed" || len(d.items.Items()) != 0 || len(d.blocks()) != 0 {
		t.Errorf("after a deep check: %s, %d items, %d blocks; want it listed, not filed and not handed over again", got, len(d.items.Items()), len(d.blocks()))
	}
}

// TestListedFromEarlierVersion: the records and the declined list an
// earlier version wrote read as they are, and the medium and large
// findings it left with the Planner, asked about, or filed as open items
// with no word of the user's, are listed at the next round, their items
// closed. What the user said to do or took an answer about, what a task
// had, and the small ones stay.
func TestListedFromEarlierVersion(t *testing.T) {
	d := newDeep(t)
	d.repo(wsA, "gateway", "a")
	add := func(text, id string) string {
		it, _, err := d.items.AddItem(front.Item{Text: text, Workspace: wsA, Source: ItemSource(ref(id)), From: front.FromPatrol})
		if err != nil {
			t.Fatal(err)
		}
		return it.ID
	}
	filed, said, tasked, small := add("退避有两份实现", "debt-filed"), add("用户说了做的", "debt-said"), add("任务留下的", "debt-task"), add("小的", "bug-small")
	asked := add("问过又记了条目的", "debt-asked-item")
	stamp := now.Add(-3 * day).Format(time.RFC3339)
	rec := func(id, size, state, more string) string {
		return `{"id":"` + id + `","title":"` + id + `","kind":"debt","evidence":["a.go:2"],"impact":"x","fix":"y","size":"` + size +
			`","reversible":true,"confidence":"high","first":"` + stamp + `","seen":"` + stamp + `","state":"` + state + `"` + more + `}`
	}
	// The file as v0.12 wrote it: every key it knows, none it does not.
	old := `{"v":1,"workspace":"` + wsA + `","week":"2026-W47","repo":"owner/gateway","findings":[` + strings.Join([]string{
		rec("debt-told", "M", StateTold, `,"sent":1`),
		rec("debt-new", "L", StateNew, `,"pending":true`),
		rec("debt-filed", "M", StateItem, `,"sent":1,"item":"`+filed+`"`),
		rec("debt-said", "M", StateItem, `,"item":"`+said+`","disposed":"`+stamp+`","adopted":true`),
		rec("debt-task", "L", StateItem, `,"item":"`+tasked+`","task":"task:t9"`),
		rec("bug-small", "S", StateItem, `,"item":"`+small+`"`),
		rec("debt-asked", "M", StateAsked, ``),
		rec("debt-asked-item", "L", StateAsked, `,"item":"`+asked+`"`),
		rec("debt-answered", "M", StateAsked, `,"disposed":"`+stamp+`","adopted":true`),
	}, ",") + `]}`
	if err := os.MkdirAll(d.cfg.Dir+"/"+deepDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.p.deepPath(wsA), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	// And its declined.json, which a round does not run without reading.
	declined := `{"v":1,"findings":[{"workspace":"` + wsA + `","id":"doc-gone","kind":"doc","title":"旧的","at":"` + stamp + `"}],` +
		`"kinds":[{"workspace":"","kind":"stale","by":"auto","at":"` + stamp + `","adopted":2,"of":10,"briefed":true}],"workspaces":[]}`
	if err := os.WriteFile(d.p.declinedPath(), []byte(declined), 0o600); err != nil {
		t.Fatal(err)
	}
	d.restart()
	if r, ok := d.p.Finding(ref("debt-filed")); !ok || r.State != StateItem {
		t.Fatalf("the earlier version's record does not read: %+v, %v", r, ok)
	}
	// Before the round has looked: the Planner's item for a medium one is
	// not filed, whatever state the earlier version left it in.
	for _, id := range []string{"debt-told", "debt-asked"} {
		if known, filed, err := d.p.File(ref(id), "", ""); !known || filed || !errors.Is(err, front.ErrPatrolListed) {
			t.Errorf("File(%s) = %v, %v, %v; want it known, not filed and said to be listed", id, known, filed, err)
		}
	}
	d.round()
	d.wait()
	if got := states(d.state(wsA)); got != "debt-told=listed debt-new=listed debt-filed=listed debt-said=item debt-task=item bug-small=item "+
		"debt-asked=listed debt-asked-item=listed debt-answered=asked" {
		t.Fatalf("after a round: %s", got)
	}
	want := []string{"patrol:" + ref("bug-small") + "|小的", "patrol:" + ref("debt-said") + "|用户说了做的", "patrol:" + ref("debt-task") + "|任务留下的"}
	if got := d.open(); !slices.Equal(got, want) {
		t.Errorf("open items %q, want %q", got, want)
	}
	if r, _ := d.p.Finding(ref("debt-filed")); r.Item != "" {
		t.Errorf("the listed finding keeps its item's ID: %+v", r)
	}
	// What this version writes is still a file the earlier one reads: it
	// refused a key it did not know, and there is none.
	var st stateV012
	if exists, err := readStrict(d.p.deepPath(wsA), &st); !exists || err != nil {
		t.Fatalf("v0.12 would not read the record: %v", err)
	}
	if st.V != 1 || len(st.Findings) != 9 {
		t.Errorf("read as v0.12: v %d, %d findings", st.V, len(st.Findings))
	}
}
