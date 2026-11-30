// Package habit counts the dispatches the Planner gave a topic and, once one
// topic of one workspace came up on three days in thirty, asks the user
// whether it should be a standing task (docs/rfc/planner.md §15.24, D152).
//
// The Planner only names the kind of thing a dispatch is, by a short name it
// uses again (Name). Counting, the question and what becomes of the answer
// are the gateway's, with no model: a prompt's "the third time, offer a
// standing task" was never once followed.
package habit

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/naozhi/naozhi/internal/notify"
	"github.com/naozhi/naozhi/internal/osutil"
	"github.com/naozhi/naozhi/internal/osutil/jsonfile"
	"github.com/naozhi/naozhi/internal/textutil"
)

// Version is the habit.json format this build reads and writes.
const Version = 1

const (
	// Times dispatches of one topic within Window are a habit, a day's
	// counting once.
	Times  = 3
	Window = 30 * 24 * time.Hour
	// Quiet is how long a topic put to the user is not put to them again:
	// from the question, and from their "不用".
	Quiet = 90 * 24 * time.Hour

	// Handler names the card's answers to the inbox (notify.HandleDecisions).
	Handler = "habit"
	// LabelNo is the answer that turns the standing task down.
	LabelNo notify.Action = "不用"

	// maxTopics bounds the topics kept, the least lately used going first: a
	// Planner that names a new topic every time cannot grow the file. One
	// topic's dispatches are at most one a day of Window.
	maxTopics = 200
	maxBytes  = 1 << 20
	// usedMax is how many topics Recent lists: the list rides in the
	// Planner's snapshot.
	usedMax = 5
)

var topicRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

var topicFolder = strings.NewReplacer("_", "-", " ", "-")

// Name is a dispatch's topic as it is counted, "" for none: lower case
// letters, digits and "-", at most 32. One that is no such name counts as
// none rather than failing its dispatch: the block is the user's errand, and
// sent again in the receipt's turn it would no longer be theirs.
func Name(s string) string {
	s = topicFolder.Replace(strings.ToLower(strings.TrimSpace(s)))
	if !topicRE.MatchString(s) {
		return ""
	}
	return s
}

// Run is a day's dispatch of a topic: the latest, when the day had several.
type Run struct {
	At    time.Time `json:"at"`
	Title string    `json:"title"`
	// Key is the session dispatched, for the Planner to read what it was
	// told when it writes the standing task.
	Key string `json:"key,omitempty"`
}

// Topic is what one topic of one workspace has to its name: its dispatches
// of the last Window, and when the user was asked about it and said no.
type Topic struct {
	Workspace string    `json:"workspace"`
	Topic     string    `json:"topic"`
	Runs      []Run     `json:"runs,omitempty"`
	Asked     time.Time `json:"asked,omitzero"`
	Declined  time.Time `json:"declined,omitzero"`
}

// quiet reports whether the user is not to be asked about t at now.
func (t Topic) quiet(now time.Time) bool {
	return !t.Asked.IsZero() && now.Sub(t.Asked) < Quiet || !t.Declined.IsZero() && now.Sub(t.Declined) < Quiet
}

type file struct {
	V      int     `json:"v"`
	Topics []Topic `json:"topics"`
}

// Inbox is what the habits use of notify.Notifier.
type Inbox interface {
	Add(notify.Item) (notify.Item, bool)
}

// Config wires the Habits.
type Config struct {
	// Path is habit.json; "" keeps the counts in memory.
	Path string
	// Now is the wall clock; nil is time.Now. Its location is the one the
	// standing tasks run in (cron.timezone): the days are told apart and the
	// times offered read off the dispatches' hours and weekdays in it, and
	// the schedule the Planner is told to write is read in it again.
	Now func() time.Time
	// Inbox takes the question; nil asks none.
	Inbox Inbox
	// Routines are the titles of the standing tasks there are: a topic
	// whose dispatches bear one's name is not asked about. nil is none.
	Routines func() []string
	// Workspace is workspace id's name as the user knows it; nil, or "",
	// says the ID.
	Workspace func(id string) string
	// Answer hands the Planner the time the user picked, as a turn the user
	// started whose words are the pick (words, in answer to question): its
	// routine block is then theirs. nil reaches nobody, and the pick is
	// refused.
	Answer func(text, question, words string) error
}

// Habits counts the topics' dispatches. Safe for concurrent use; a nil
// *Habits counts nothing.
type Habits struct {
	cfg Config

	mu     sync.Mutex
	topics []Topic
	// off is a habit.json on disk this build could not take in: nothing is
	// counted and nothing asked, as who was asked and who said no is what
	// the file holds.
	off bool
}

// New loads the counts at cfg.Path. A file that does not parse is moved
// aside and the counts start over, as with none.
func New(cfg Config) *Habits {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	h := &Habits{cfg: cfg}
	if cfg.Path == "" {
		return h
	}
	f, out, err := jsonfile.Load[file](cfg.Path, jsonfile.Options{MaxBytes: maxBytes, Label: "planner habits"})
	switch {
	case err != nil:
		slog.Warn("planner habits unreadable; topics are not counted", "err", err)
		h.off = true
	case out == jsonfile.Parsed && f.V > Version:
		slog.Warn("planner habits written by a newer naozhi; topics are not counted", "version", f.V)
		h.off = true
	case out == jsonfile.Parsed:
		h.topics = f.Topics
	}
	return h
}

// Dispatched counts one dispatch of topic (a Name) in workspace: session key,
// titled title. A day's dispatches of a topic are one time, the latest
// standing for the day: three sessions sent out by one reply, or a task sent
// again after it failed, are the user asking once. The one that makes the
// topic a habit puts the question to the user, unless they were asked or
// said no within Quiet, or a standing task of that name is there already.
// Nothing here fails: the session is already on its way.
func (h *Habits) Dispatched(workspace, topic, title, key string) {
	if h == nil || topic == "" {
		return
	}
	now := h.cfg.Now()
	h.mu.Lock()
	if h.off {
		h.mu.Unlock()
		return
	}
	t := h.topicLocked(workspace, topic)
	run := Run{At: now, Title: title, Key: key}
	if n := len(t.Runs); n > 0 && dayOf(t.Runs[n-1].At, now.Location()) == dayOf(now, now.Location()) {
		t.Runs[n-1] = run
	} else {
		t.Runs = append(t.Runs, run)
	}
	h.saveLocked(now)
	// saveLocked may have moved the topic.
	t = h.topicLocked(workspace, topic)
	due := len(t.Runs) >= Times && !t.quiet(now)
	runs := slices.Clone(t.Runs)
	h.mu.Unlock()
	if !due || h.cfg.Inbox == nil || h.named(topic, runs) {
		return
	}
	// Add leaves a card standing either way, the one this call opened or
	// one of this topic still open from before, so the topic is asked about
	// from here on. Not marked before it: a dispatch that got no further
	// than the count is asked about at the next one.
	h.cfg.Inbox.Add(h.card(workspace, topic, runs, now))
	h.mu.Lock()
	h.topicLocked(workspace, topic).Asked = now
	h.saveLocked(now)
	h.mu.Unlock()
}

// dayOf is the calendar day at falls on in loc.
func dayOf(at time.Time, loc *time.Location) string { return at.In(loc).Format(time.DateOnly) }

// topicLocked is workspace's topic, made when it is new. The pointer holds
// until the next save.
func (h *Habits) topicLocked(workspace, topic string) *Topic {
	i := slices.IndexFunc(h.topics, func(t Topic) bool { return t.Workspace == workspace && t.Topic == topic })
	if i < 0 {
		h.topics = append(h.topics, Topic{Workspace: workspace, Topic: topic})
		i = len(h.topics) - 1
	}
	return &h.topics[i]
}

// last is when t was last heard of.
func (t Topic) last() time.Time {
	at := t.Asked
	if t.Declined.After(at) {
		at = t.Declined
	}
	if n := len(t.Runs); n > 0 && t.Runs[n-1].At.After(at) {
		at = t.Runs[n-1].At
	}
	return at
}

// pruneLocked drops the dispatches past Window and the topics with nothing
// left to say: none in the window, and no question or "不用" still holding.
func (h *Habits) pruneLocked(now time.Time) {
	for i := range h.topics {
		t := &h.topics[i]
		t.Runs = slices.DeleteFunc(t.Runs, func(r Run) bool { return now.Sub(r.At) > Window })
	}
	h.topics = slices.DeleteFunc(h.topics, func(t Topic) bool { return len(t.Runs) == 0 && !t.quiet(now) })
	if n := len(h.topics); n > maxTopics {
		slices.SortStableFunc(h.topics, func(a, b Topic) int { return a.last().Compare(b.last()) })
		h.topics = slices.Delete(h.topics, 0, n-maxTopics)
	}
}

func (h *Habits) saveLocked(now time.Time) {
	h.pruneLocked(now)
	if h.cfg.Path == "" {
		return
	}
	data, err := json.MarshalIndent(file{V: Version, Topics: h.topics}, "", "  ")
	if err == nil {
		err = osutil.WriteFileAtomic(h.cfg.Path, data, 0o600)
	}
	if err != nil {
		slog.Warn("planner habits save failed", "err", err)
	}
}

// fold is a title as two are compared: case and spacing aside.
func fold(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), "")) }

// named reports whether a standing task bears the name of topic or of one
// of its dispatches: the user, or the Planner on their word, made it one
// already.
func (h *Habits) named(topic string, runs []Run) bool {
	if h.cfg.Routines == nil {
		return false
	}
	names := map[string]bool{fold(topic): true}
	for _, r := range runs {
		names[fold(r.Title)] = true
	}
	return slices.ContainsFunc(h.cfg.Routines(), func(title string) bool { return names[fold(title)] })
}

// payload is the card's own record of what it asks about.
type payload struct {
	Workspace string `json:"workspace"`
	Topic     string `json:"topic"`
	// Schedules are the times offered, by their label: the cron expression
	// the Planner is told to write.
	Schedules map[string]string `json:"schedules"`
}

// Source is the inbox source of the question about workspace's topic.
func Source(workspace, topic string) string { return "habit:" + workspace + ":" + topic }

// card is the question: the latest dispatch names the kind of thing, the
// two times come first and the one read off the dispatches leads.
func (h *Habits) card(workspace, topic string, runs []Run, now time.Time) notify.Item {
	times := offers(runs, now.Location())
	p := payload{Workspace: workspace, Topic: topic, Schedules: map[string]string{}}
	var acts []notify.Action
	for _, o := range times {
		p.Schedules[o.label] = o.cron
		acts = append(acts, notify.Action(o.label))
	}
	raw, _ := json.Marshal(p)
	var when []string
	for _, r := range runs[len(runs)-Times:] {
		when = append(when, r.At.In(now.Location()).Format("01-02 15:04"))
	}
	return notify.Item{
		Kind: notify.KindDecision, Level: notify.LevelTimely, WS: workspace,
		Title:    fmt.Sprintf("「%s」这类事你让我做了 %d 次，要不要定时做？", runs[len(runs)-1].Title, len(runs)),
		Why:      "工作区 " + h.workspace(workspace) + "：" + strings.Join(when, "、"),
		Source:   Source(workspace, topic),
		Decision: &notify.Decision{Handler: Handler, Payload: raw, Actions: append(acts, LabelNo)},
	}
}

func (h *Habits) workspace(id string) string {
	if h.cfg.Workspace != nil {
		if name := h.cfg.Workspace(id); name != "" {
			return name
		}
	}
	return id
}

// offer is one time a standing task could run at.
type offer struct{ label, cron string }

var weekdays = [...]string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}

// offers are the two times the card puts forward, read off the last Times
// dispatches in loc. The hour is the part of the day they all fell in (9:00
// for mornings, 14:00 for afternoons, 20:00 for evenings), 9:00 when they
// did not agree. Dispatches all on one weekday (they are a day apart at the
// least, so of three weeks) are a weekly thing, offered first with every
// working day second; anything else is offered every working day, then
// Mondays.
func offers(runs []Run, loc *time.Location) [2]offer {
	runs = runs[max(len(runs)-Times, 0):]
	hour, day, weekly := 9, time.Monday, len(runs) == Times
	for i, r := range runs {
		at := r.At.In(loc)
		h := 9
		switch {
		case at.Hour() >= 18:
			h = 20
		case at.Hour() >= 12:
			h = 14
		}
		if i == 0 {
			hour, day = h, at.Weekday()
		}
		if h != hour {
			hour = 9
		}
		weekly = weekly && at.Weekday() == day
	}
	every := offer{fmt.Sprintf("每个工作日 %d:00", hour), fmt.Sprintf("0 %d * * 1-5", hour)}
	on := func(d time.Weekday) offer {
		return offer{fmt.Sprintf("每%s %d:00", weekdays[d], hour), fmt.Sprintf("0 %d * * %d", hour, d)}
	}
	if weekly {
		return [2]offer{on(day), every}
	}
	return [2]offer{every, on(time.Monday)}
}

// errPlanner is a time picked with no Planner to make the standing task.
const errPlanner = "现在联系不上 Planner（没开或已停用），没有交出去；等它恢复后再选"

// Decide applies the user's answer to the card (notify.DecisionFunc). "不用"
// is kept, and the topic left alone for Quiet. A time goes to the Planner as
// the user's own words, in a turn that may write the routine block; with no
// Planner to take it the card stays open.
func (h *Habits) Decide(it notify.Item, a notify.Action) error {
	var p payload
	if it.Decision == nil || json.Unmarshal(it.Decision.Payload, &p) != nil || p.Topic == "" {
		return errors.New("habit card: unreadable payload")
	}
	if a == LabelNo {
		now := h.cfg.Now()
		h.mu.Lock()
		if !h.off {
			h.topicLocked(p.Workspace, p.Topic).Declined = now
			h.saveLocked(now)
		}
		h.mu.Unlock()
		return nil
	}
	cron, ok := p.Schedules[string(a)]
	if !ok {
		return fmt.Errorf("habit card: unknown answer %q", a)
	}
	if h.cfg.Answer == nil {
		return notify.Refused{Why: errPlanner}
	}
	if err := h.cfg.Answer(h.handover(p, it.Title, string(a), cron), it.Title, string(a)); err != nil {
		slog.Warn("planner habits: the time picked did not reach the Planner", "topic", p.Topic, "err", err)
		return notify.Refused{Why: errPlanner}
	}
	return nil
}

// handover is what the Planner is told of the time the user picked: the
// question, the pick, the dispatches it is about and the routine block to
// write. The titles are the Planner's own, quoted as the ledger's texts are.
func (h *Habits) handover(p payload, question, pick, cron string) string {
	now := h.cfg.Now()
	h.mu.Lock()
	var runs []Run
	if i := slices.IndexFunc(h.topics, func(t Topic) bool { return t.Workspace == p.Workspace && t.Topic == p.Topic }); i >= 0 {
		runs = slices.Clone(h.topics[i].Runs)
	}
	h.mu.Unlock()
	var b strings.Builder
	// The page reads the first sentence back as the user's bubble
	// (planner_layers.js ANSWER_RE).
	fmt.Fprintf(&b, "网关问用户：%s，用户的回答：%s。\n", textutil.QuoteData(question), pick)
	fmt.Fprintf(&b, "这类事是工作区 %s（%s）里你派活时 topic 写 %s 的那些", textutil.QuoteData(h.workspace(p.Workspace)), p.Workspace, p.Topic)
	if len(runs) > 0 {
		b.WriteString("，最近几次：\n")
		for _, r := range runs[max(len(runs)-Times, 0):] {
			fmt.Fprintf(&b, "- %s %s", r.At.In(now.Location()).Format("01-02 15:04"), textutil.QuoteData(r.Title))
			if r.Key != "" {
				b.WriteString("（" + r.Key + "）")
			}
			b.WriteString("\n")
		}
	} else {
		b.WriteString("。\n")
	}
	// The workspace by its ID: a name two workspaces share finds neither.
	fmt.Fprintf(&b, "现在用 routine 块把它建成例行任务：workspace 填 %s，schedule 写 %s，title 写这类事的名字，prompt 按这几次交代的内容写全（记不清就先读这几个会话的摘要）。建好后告诉用户一声。", p.Workspace, cron)
	return b.String()
}

// Used is a topic as the Planner's snapshot lists it: on how many days it
// was dispatched in the last Window, and what the latest one was called.
type Used struct {
	Topic string
	Title string
	N     int
}

// Recent are the topics dispatched within Window, the latest used first, at
// most usedMax: the Planner names a thing of the same kind by the name it
// used before. A name two workspaces used is listed once, counted together:
// the list is of names, and has no room to say one twice.
func (h *Habits) Recent() []Used {
	if h == nil {
		return nil
	}
	now := h.cfg.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	type used struct {
		Used
		at time.Time
	}
	var all []used
	for _, t := range h.topics {
		runs := slices.DeleteFunc(slices.Clone(t.Runs), func(r Run) bool { return now.Sub(r.At) > Window })
		n := len(runs)
		if n == 0 {
			continue
		}
		u := used{Used{Topic: t.Topic, Title: runs[n-1].Title, N: n}, runs[n-1].At}
		i := slices.IndexFunc(all, func(o used) bool { return o.Topic == t.Topic })
		if i < 0 {
			all = append(all, u)
			continue
		}
		u.N += all[i].N
		if all[i].at.After(u.at) {
			u.Title, u.at = all[i].Title, all[i].at
		}
		all[i] = u
	}
	slices.SortStableFunc(all, func(a, b used) int { return b.at.Compare(a.at) })
	var out []Used
	for _, u := range all[:min(len(all), usedMax)] {
		out = append(out, u.Used)
	}
	return out
}
