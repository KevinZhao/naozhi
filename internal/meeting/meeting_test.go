package meeting

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// fakeClock is a settable wall clock.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// writeSegment writes a 16 kHz mono segment of n samples of value v.
func writeSegment(t *testing.T, path string, n int, v int16) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, n*2)
	for i := range n {
		binary.LittleEndian.PutUint16(b[i*2:], uint16(v))
	}
	if err := os.WriteFile(path, append(wavHeader(int64(len(b))), b...), 0o600); err != nil {
		t.Fatal(err)
	}
}

// fakeHelper stands in for naozhi-audio. Each Record call writes perPart segments, then either
// waits for stop (exit 0) or, while exits is not empty, exits with the next code. exitNoProcess is
// decided before anything is recorded, as in the helper.
type fakeHelper struct {
	t       *testing.T
	auth    Auth
	snaps   chan []Proc
	perPart int
	silent  bool
	mu      sync.Mutex
	exits   []int
	starts  []int
	records int
	// optional is each Record call's optionalTap; bundles the last call's bundles.
	optional []bool
	bundles  []string
	// beforePart, when set, runs as the n-th part starts.
	beforePart func(n int)
	// tapped are the bundles the next part's "started" line reports.
	tapped []string
}

func (f *fakeHelper) Status(context.Context) (Auth, error)  { return f.auth, nil }
func (f *fakeHelper) Request(context.Context) (Auth, error) { return f.auth, nil }
func (f *fakeHelper) Watch(ctx context.Context, snap func([]Proc)) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case p := <-f.snaps:
			snap(p)
		}
	}
}

func (f *fakeHelper) Record(_ context.Context, dir string, bundles []string, optional bool, start int, stop <-chan struct{}, events func(Event)) (Event, error) {
	f.mu.Lock()
	f.records++
	if f.beforePart != nil {
		f.beforePart(f.records)
	}
	f.starts = append(f.starts, start)
	f.optional = append(f.optional, optional)
	f.bundles = bundles
	if len(f.exits) > 0 && f.exits[0] == exitNoProcess {
		f.exits = f.exits[1:]
		f.mu.Unlock()
		return Event{Event: "error", Error: "no audio process", ExitCode: exitNoProcess}, nil
	}
	var procs []Proc
	for _, b := range f.tapped {
		procs = append(procs, Proc{Bundle: b, Output: true})
	}
	f.mu.Unlock()
	events(Event{Event: "started", Procs: procs})
	remote := int16(1000)
	if f.silent {
		remote = 0
	}
	for i := range f.perPart {
		idx := start + i
		mp := filepath.Join(dir, "mic", fmt.Sprintf("%06d.wav", idx))
		rp := filepath.Join(dir, "remote", fmt.Sprintf("%06d.wav", idx))
		writeSegment(f.t, mp, SampleRate, 500)
		writeSegment(f.t, rp, SampleRate, remote)
		events(Event{Event: "segment", Index: idx, Seconds: 1, Mic: &Level{Path: mp, Peak: 0.015}, Remote: &Level{Path: rp, Peak: float64(remote) / 32768}})
	}
	f.mu.Lock()
	if len(f.exits) > 0 {
		code := f.exits[0]
		f.exits = f.exits[1:]
		f.mu.Unlock()
		return Event{Event: "stopped", ExitCode: code}, nil
	}
	f.mu.Unlock()
	<-stop
	return Event{Event: "stopped", ExitCode: 0}, nil
}

func (f *fakeHelper) Encode(_ context.Context, in, out string) error {
	if strings.HasSuffix(out, ".wav") {
		if b, err := os.ReadFile(in); err != nil || string(b) != "aac" {
			return fmt.Errorf("AudioFileOpenURL failed: %v", err)
		}
		writeSegment(f.t, out, 3*SampleRate, 700)
		return nil
	}
	return os.WriteFile(out, []byte("aac"), 0o600)
}

// fakeASR returns one segment per call, saying which track it heard.
type fakeASR struct {
	mu    sync.Mutex
	calls []string
}

func (a *fakeASR) Name() string { return "fake" }
func (a *fakeASR) Transcribe(_ context.Context, wav string, h Hints) ([]Segment, error) {
	a.mu.Lock()
	a.calls = append(a.calls, filepath.Base(wav)+"|"+h.Title+"|"+strings.Join(h.Terms, ",")+"|"+h.Language)
	a.mu.Unlock()
	secs, err := WAVSeconds(wav)
	if err != nil {
		return nil, err
	}
	return []Segment{{Start: 0.5, End: secs, Text: strings.TrimSuffix(filepath.Base(wav), ".wav") + " 说了话"}}, nil
}

type fakeDiar struct{}

func (fakeDiar) Diarize(context.Context, string) ([]Turn, error) {
	return []Turn{{Start: 0, End: 100, Speaker: "SPK_7"}}, nil
}

type harness struct {
	m        *Manager
	h        *fakeHelper
	asr      *fakeASR
	clock    *fakeClock
	cancel   context.CancelFunc
	done     chan struct{}
	mu       sync.Mutex
	notices  []string
	promises []string
	// lines is the line of work each promise was registered under, "" for none.
	lines   []string
	journal []string
	prompts []string
}

const summaryReply = "## 结论\n上线定在下周。\n\n```json\n{\"todos\":[{\"owner\":\"你\",\"text\":\"发报价单\",\"due\":\"2026-11-20\",\"mine\":true},{\"owner\":\"Bob\",\"text\":\"准备演示\",\"due\":\"\",\"mine\":false}]}\n```\n"

func newHarness(t *testing.T, mut func(*Config, *fakeHelper)) *harness {
	t.Helper()
	x := &harness{
		h:     &fakeHelper{t: t, auth: Auth{Microphone: "authorized", AudioCapture: "authorized"}, snaps: make(chan []Proc), perPart: 3},
		asr:   &fakeASR{},
		clock: &fakeClock{t: time.Date(2026, 11, 9, 10, 0, 0, 0, time.Local)},
		done:  make(chan struct{}),
	}
	wsDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(wsDir, "CLAUDE.md"), []byte("naozhi talks to the GTM team"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Root:       t.TempDir(),
		Helper:     x.h,
		Recognizer: x.asr,
		Diarizer:   fakeDiar{},
		Summarize: func(_ context.Context, key, dir, text string) (string, error) {
			x.mu.Lock()
			x.prompts = append(x.prompts, key+"\n"+text)
			x.mu.Unlock()
			return summaryReply, nil
		},
		Calendar: func() []CalendarEvent {
			return []CalendarEvent{{Title: "客户 A 周会", Start: x.clock.Now().Add(-2 * time.Minute), End: x.clock.Now().Add(time.Hour), Attendees: []string{"Bob"}}}
		},
		Clues: func() Clues {
			return Clues{Workspaces: []ClueWorkspace{{Name: "naozhi", Path: wsDir}}, PlannerDir: "/state/planner"}
		},
		Promise: func(text string, due time.Time, front string) (string, error) {
			x.mu.Lock()
			defer x.mu.Unlock()
			x.promises = append(x.promises, text+"@"+due.Format("01-02 15:04"))
			x.lines = append(x.lines, front)
			return fmt.Sprintf("p%d", len(x.promises)), nil
		},
		Notify: func(key, title, body string) {
			x.mu.Lock()
			x.notices = append(x.notices, title+"|"+body)
			x.mu.Unlock()
		},
		Journal: func(d map[string]any) {
			x.mu.Lock()
			x.journal = append(x.journal, fmt.Sprint(d["step"]))
			x.mu.Unlock()
		},
		Now: x.clock.Now,
	}
	if mut != nil {
		mut(&cfg, x.h)
	}
	x.m = New(cfg)
	var ctx context.Context
	ctx, x.cancel = context.WithCancel(context.Background())
	go func() { x.m.Run(ctx); close(x.done) }()
	t.Cleanup(x.stop)
	return x
}

func (x *harness) stop() {
	x.cancel()
	<-x.done
}

func (x *harness) snap(p ...Proc) { x.h.snaps <- p }

// record is the user starting the recording of a Teams meeting the detector offers.
func (x *harness) record(t *testing.T) {
	t.Helper()
	x.snap(teams)
	waitFor(t, "detected", func() bool { d := x.m.Status().Detected; return d != nil && d.App == "Teams" })
	if _, err := x.m.Start(); err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

var teams = Proc{PID: 100, Bundle: "com.microsoft.teams2.modulehost", Input: true, Output: true}

func (x *harness) only(t *testing.T) Meeting {
	t.Helper()
	ms := x.m.Store().List()
	if len(ms) != 1 {
		t.Fatalf("meetings = %d, want 1", len(ms))
	}
	return ms[0]
}

func TestDetector(t *testing.T) {
	var d Detector
	now := time.Now()
	own := Proc{Bundle: HelperBundle, Input: true}
	if a := d.Observe(now, []Proc{own, {Bundle: "com.microsoft.teams2", Output: true}}); a != ActNone {
		t.Fatalf("output only / own helper started a meeting: %v", a)
	}
	if a := d.Observe(now, []Proc{teams}); a != ActStart || d.App().Name != "Teams" {
		t.Fatalf("mic in use: %v %v", a, d.App())
	}
	if a := d.Observe(now.Add(Grace-time.Second), nil); a != ActNone {
		t.Fatalf("stopped within grace: %v", a)
	}
	if a := d.Observe(now.Add(Grace+time.Second), []Proc{teams}); a != ActNone {
		t.Fatalf("mic back: %v", a)
	}
	if a := d.Observe(now.Add(2*Grace+2*time.Second), nil); a != ActStop || d.App() != nil {
		t.Fatalf("after grace: %v", a)
	}
	// A declined meeting stays off until the program leaves the mic, then the next one starts.
	d.Observe(now, []Proc{teams})
	d.Decline()
	if a := d.Observe(now.Add(time.Minute), []Proc{teams}); a != ActNone {
		t.Fatalf("declined restarted: %v", a)
	}
	if a := d.Observe(now.Add(time.Minute+Grace), nil); a != ActNone {
		t.Fatalf("declined meeting reported stop: %v", a)
	}
	if a := d.Observe(now.Add(time.Hour), []Proc{{Bundle: "com.google.Chrome.helper", Input: true}}); a != ActStart || d.App().Name != "Chrome" {
		t.Fatalf("browser meeting: %v", a)
	}
}

func TestRecordSummarizeEndToEnd(t *testing.T) {
	x := newHarness(t, nil)
	x.record(t)
	waitFor(t, "recording", func() bool { st := x.m.Status(); return st.Recording != nil && st.Recording.Segments == 3 })
	st := x.m.Status()
	if st.Recording.Title != "客户 A 周会" || st.Recording.App != "Teams" {
		t.Fatalf("recording = %+v", st.Recording)
	}
	// The program releases the mic; nothing happens within the grace, then the meeting ends.
	x.snap()
	x.clock.Add(Grace + time.Second)
	x.snap()
	// The loop writes StateDone before it journals the summary and sends the
	// done notice, so wait for the notice too.
	waitFor(t, "done", func() bool {
		ms := x.m.Store().List()
		x.mu.Lock()
		defer x.mu.Unlock()
		return len(ms) == 1 && ms[0].State == StateDone && len(x.notices) == 2
	})
	mt := x.only(t)
	if mt.Seconds != 3 || mt.StopBy != "auto" || mt.Silent || mt.Speakers != 1 {
		t.Fatalf("meeting = %+v", mt)
	}
	dir := x.m.Store().Dir(mt.ID)
	md, err := os.ReadFile(filepath.Join(dir, "transcript.md"))
	if err != nil || !strings.Contains(string(md), "**你**") || !strings.Contains(string(md), "**说话人 A**") {
		t.Fatalf("transcript.md: %v\n%s", err, md)
	}
	sum, err := os.ReadFile(filepath.Join(dir, "summary.md"))
	if err != nil || !strings.Contains(string(sum), "上线定在下周") || strings.Contains(string(sum), "```json") {
		t.Fatalf("summary.md: %v\n%s", err, sum)
	}
	if len(mt.Todos) != 2 || mt.Todos[0].Promise != "p1" || mt.Todos[1].Promise != "" {
		t.Fatalf("todos = %+v", mt.Todos)
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if len(x.promises) != 1 || x.promises[0] != "发报价单（会议「客户 A 周会」）@11-20 09:00" {
		t.Fatalf("promises = %q", x.promises)
	}
	if len(x.notices) != 2 || !strings.Contains(x.notices[1], "纪要好了") || !strings.Contains(x.notices[1], "你的 1 条") {
		t.Fatalf("notices = %q", x.notices)
	}
	// The summary is pointed at the projects and the Planner's clues.
	// Only the user's own list goes to the recogniser (none here).
	if !strings.Contains(x.asr.calls[0], "|客户 A 周会||") {
		t.Fatalf("recogniser hints: %q", x.asr.calls)
	}
	for _, want := range []string{"工作区 naozhi：", "/state/planner/github", "## 相关项目与线索", "（原文：X）"} {
		if !strings.Contains(x.prompts[0], want) {
			t.Fatalf("prompt lacks %q", want)
		}
	}
	if !strings.HasPrefix(x.prompts[0], SummaryKeyPrefix+mt.ID) || !strings.Contains(x.prompts[0], "你：mic 说了话") || !strings.Contains(x.prompts[0], "Bob") {
		t.Fatalf("prompt = %s", x.prompts[0])
	}
	if got := strings.Join(x.journal, ","); got != "record_start,record_stop,transcript,summary" {
		t.Fatalf("journal = %s", got)
	}
	// The WAV segments gave way to the AAC copies, kept for 30 days.
	if _, err := os.Stat(filepath.Join(dir, "audio", "mic")); !os.IsNotExist(err) {
		t.Fatalf("segments kept: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "audio", "remote.m4a")); err != nil {
		t.Fatal(err)
	}
	if !mt.AudioExpires.Equal(x.clock.Now().Add(AudioRetention)) {
		t.Fatalf("expires %v", mt.AudioExpires)
	}
}

func TestUserStopHoldsUntilMicReleased(t *testing.T) {
	x := newHarness(t, nil)
	x.record(t)
	waitFor(t, "recording", func() bool { return x.m.Status().Recording != nil })
	if !x.m.StopRecording("user") {
		t.Fatal("nothing to stop")
	}
	if x.m.Status().Recording != nil {
		t.Fatal("still recording")
	}
	x.snap(teams)
	x.clock.Add(time.Minute)
	x.snap(teams)
	if st := x.m.Status(); st.Recording != nil || st.Detected != nil || x.h.records != 1 {
		t.Fatalf("restarted after the user stopped it (%d records)", x.h.records)
	}
	waitFor(t, "processed", func() bool { return x.only(t).State == StateDone })
	if x.only(t).StopBy != "user" {
		t.Fatalf("stop_by = %s", x.only(t).StopBy)
	}
}

func TestRestartContinuesSegments(t *testing.T) {
	x := newHarness(t, func(_ *Config, h *fakeHelper) { h.exits = []int{ExitInputChanged, 1} })
	x.record(t)
	waitFor(t, "three parts", func() bool { r := x.m.Status().Recording; return r != nil && r.Segments == 9 })
	x.h.mu.Lock()
	starts := fmt.Sprint(x.h.starts)
	x.h.mu.Unlock()
	if starts != "[1 4 7]" {
		t.Fatalf("start indexes %s", starts)
	}
	x.m.StopRecording("user")
	waitFor(t, "processed", func() bool { return x.only(t).State == StateDone })
	if mt := x.only(t); mt.Parts != 2 || mt.Seconds != 9 {
		t.Fatalf("meeting = %+v", mt)
	}
}

func TestHelperFailingWithoutSegmentsGivesUp(t *testing.T) {
	x := newHarness(t, func(_ *Config, h *fakeHelper) { h.perPart = 0; h.exits = []int{77} })
	x.record(t)
	waitFor(t, "failed", func() bool { ms := x.m.Store().List(); return len(ms) == 1 && ms[0].State == StateFailed })
	if x.m.Status().Recording != nil {
		t.Fatal("still recording")
	}
}

// synced is a meeting being recorded in a synctest bubble, on the bubble's clock, whose helper
// then exits with exits.
func synced(t *testing.T, perPart int, exits ...int) *harness {
	x := newHarness(t, func(c *Config, h *fakeHelper) {
		c.Now, c.Calendar = time.Now, nil
		h.perPart, h.exits = perPart, exits
	})
	x.record(t)
	return x
}

// The program has no audio process for a while (it reconnects): the recording goes on, and when
// it does not come back it ends as the detector says, not as a broken one.
func TestNoProcessWaitsForTheDetector(t *testing.T) {
	gone := slices.Repeat([]int{exitNoProcess}, 60)
	t.Run("back", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			x := synced(t, 3, append([]int{ExitInputChanged}, gone...)...)
			time.Sleep(90 * time.Second)
			if r := x.m.Status().Recording; r == nil || r.Segments != 6 || r.Parts != 2 {
				t.Fatalf("recording = %+v, meetings = %+v", r, x.m.Store().List())
			}
		})
	})
	t.Run("left", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			x := synced(t, 3, append([]int{ExitInputChanged}, slices.Repeat(gone, 5)...)...)
			x.snap()
			time.Sleep(Grace + time.Second)
			x.snap()
			time.Sleep(time.Minute)
			if mt := x.only(t); mt.State != StateDone || mt.StopBy != "auto" || mt.Error != "" {
				t.Fatalf("meeting = %+v", mt)
			}
		})
	})
}

// A recording that broke off says so once processed, and after being recognised again.
func TestBrokenRecordingKeepsItsError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The detector says nothing, so the wait for the program runs out.
		x := synced(t, 3, append([]int{ExitInputChanged}, slices.Repeat([]int{exitNoProcess}, 600)...)...)
		time.Sleep(maxNoProcess + time.Minute)
		check := func(when string) {
			t.Helper()
			mt := x.only(t)
			x.mu.Lock()
			last := x.notices[len(x.notices)-1]
			x.mu.Unlock()
			if mt.State != StateDone || mt.StopBy != "error" || !strings.Contains(mt.Error, "录音中途断了") {
				t.Fatalf("%s: meeting = %+v", when, mt)
			}
			if !strings.Contains(last, "纪要好了") || !strings.Contains(last, "录音中途断了") {
				t.Fatalf("%s: notice = %q", when, last)
			}
		}
		check("processed")
		if err := x.m.Retranscribe(t.Context(), x.only(t).ID, "English"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		check("recognised again")
	})
}

// The microphone changing is no failure, however often it does before a segment is closed.
func TestInputChangesDoNotEndTheRecording(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := synced(t, 0, slices.Repeat([]int{ExitInputChanged}, maxRestarts+3)...)
		time.Sleep(time.Minute)
		if x.m.Status().Recording == nil {
			t.Fatalf("meetings = %+v", x.m.Store().List())
		}
	})
}

// Two starts at once make one recording: the second would be out of reach of 停止.
func TestStartsAtOnceMakeOneRecording(t *testing.T) {
	var x *harness
	var nested atomic.Bool
	var first Meeting
	ready := make(chan struct{})
	x = newHarness(t, func(c *Config, _ *fakeHelper) {
		c.Calendar = func() []CalendarEvent {
			<-ready
			// Asked while the lock is released: another start goes through meanwhile.
			if nested.CompareAndSwap(false, true) {
				first, _ = x.m.startRecording(context.Background(), nil, "user")
			}
			return nil
		}
	})
	close(ready)
	second := x.manual(t)
	if first.ID == "" || second.ID != first.ID || x.only(t).ID != first.ID {
		t.Fatalf("first %q, second %q", first.ID, second.ID)
	}
	waitFor(t, "recorder", func() bool { return x.records() == 1 })
	x.m.StopRecording("user")
	if st := x.m.Status(); st.Recording != nil || x.records() != 1 {
		t.Fatalf("recording = %+v, records = %d", st.Recording, x.records())
	}
}

func TestUnauthorisedDoesNotRecord(t *testing.T) {
	x := newHarness(t, func(_ *Config, h *fakeHelper) {
		h.auth = Auth{Microphone: "authorized", AudioCapture: "not_determined"}
	})
	x.snap(teams)
	x.snap(teams)
	if len(x.m.Store().List()) != 0 {
		t.Fatal("recorded without authorisation")
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if len(x.notices) != 1 || !strings.Contains(x.notices[0], "还没有录音授权") {
		t.Fatalf("notices = %q", x.notices)
	}
}

func TestSilentFarEndIsFlagged(t *testing.T) {
	x := newHarness(t, func(_ *Config, h *fakeHelper) { h.silent = true })
	x.record(t)
	waitFor(t, "recording", func() bool { r := x.m.Status().Recording; return r != nil && r.Segments == 3 })
	x.m.StopRecording("user")
	waitFor(t, "processed", func() bool { return x.only(t).State == StateDone })
	mt := x.only(t)
	if !mt.Silent || mt.MicSilent {
		t.Fatalf("silent=%v mic_silent=%v", mt.Silent, mt.MicSilent)
	}
	x.asr.mu.Lock()
	calls := len(x.asr.calls)
	x.asr.mu.Unlock()
	if calls != 1 {
		t.Fatalf("silent far end was transcribed (%d calls)", calls)
	}
}

func TestShutdownResumesSameMeeting(t *testing.T) {
	root := t.TempDir()
	x := newHarness(t, func(c *Config, _ *fakeHelper) { c.Root = root })
	x.record(t)
	waitFor(t, "recording", func() bool { r := x.m.Status().Recording; return r != nil && r.Segments == 3 })
	x.stop()
	if mt := x.only(t); mt.State != StateRecording {
		t.Fatalf("state after shutdown %s", mt.State)
	}
	y := newHarness(t, func(c *Config, _ *fakeHelper) { c.Root = root })
	y.snap(teams)
	waitFor(t, "resumed", func() bool { r := y.m.Status().Recording; return r != nil && r.Segments == 6 })
	y.h.mu.Lock()
	start := y.h.starts[0]
	y.h.mu.Unlock()
	if start != 4 {
		t.Fatalf("resumed at index %d", start)
	}
	if n := len(y.m.Store().List()); n != 1 {
		t.Fatalf("meetings = %d", n)
	}
}

// What the first run heard counts after a restart: the far end that falls silent then is still
// transcribed, and one silent throughout is still flagged.
func TestRestartKeepsWhatWasHeard(t *testing.T) {
	for _, silentBefore := range []bool{false, true} {
		t.Run(fmt.Sprintf("silentBefore=%v", silentBefore), func(t *testing.T) {
			root := t.TempDir()
			x := newHarness(t, func(c *Config, h *fakeHelper) { c.Root = root; h.silent = silentBefore })
			x.record(t)
			waitFor(t, "recording", func() bool { r := x.m.Status().Recording; return r != nil && r.Segments == 3 })
			x.stop()
			y := newHarness(t, func(c *Config, h *fakeHelper) { c.Root = root; h.silent = true })
			y.snap(teams)
			waitFor(t, "resumed", func() bool { r := y.m.Status().Recording; return r != nil && r.Segments == 6 })
			y.m.StopRecording("user")
			waitFor(t, "processed", func() bool { return y.only(t).State == StateDone })
			calls := y.asrCalls()
			if heard := slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, "remote.wav|") }); y.only(t).Silent != silentBefore || heard == silentBefore {
				t.Fatalf("silent=%v calls=%q", y.only(t).Silent, calls)
			}
		})
	}
}

// A segment the helper closed after the gateway died is on disk but in no count: the resumed
// recording's timeline includes it, and as nobody read its level, neither track is judged silent.
func TestResumeCountsTheSegmentsOnDisk(t *testing.T) {
	root := t.TempDir()
	x := newHarness(t, func(c *Config, h *fakeHelper) { c.Root = root; h.silent = true })
	x.record(t)
	waitFor(t, "recording", func() bool { r := x.m.Status().Recording; return r != nil && r.Segments == 3 })
	x.stop()
	adir := filepath.Join(x.m.Store().Dir(x.only(t).ID), "audio")
	writeSegment(t, filepath.Join(adir, "mic", "000004.wav"), 20*SampleRate, 500)
	writeSegment(t, filepath.Join(adir, "remote", "000004.wav"), 20*SampleRate, 1000)
	y := newHarness(t, func(c *Config, h *fakeHelper) { c.Root = root; h.silent = true })
	y.snap(teams)
	waitFor(t, "resumed", func() bool { r := y.m.Status().Recording; return r != nil && r.Segments == 7 })
	mt, err := y.m.PauseMine(true)
	if err != nil {
		t.Fatal(err)
	}
	if mt.Seconds != 26 || mt.MinePaused[0].Start != 25.5 {
		t.Fatalf("seconds=%v paused=%+v", mt.Seconds, mt.MinePaused)
	}
	y.m.StopRecording("user")
	waitFor(t, "processed", func() bool { return y.only(t).State == StateDone })
	if y.only(t).Silent {
		t.Fatal("judged silent with a segment nobody read")
	}
}

// The gateway died within the first segment: what the helper still wrote is a recording.
func TestOrphanWithAnUncountedSegmentIsProcessed(t *testing.T) {
	root := t.TempDir()
	started := time.Date(2026, 11, 9, 9, 0, 0, 0, time.Local)
	s := &Store{Root: root}
	mt, err := s.Create(Meeting{Title: "周会", App: "Teams", Started: started, State: StateRecording})
	if err != nil {
		t.Fatal(err)
	}
	for _, track := range []string{"mic", "remote"} {
		writeSegment(t, filepath.Join(s.Dir(mt.ID), "audio", track, "000001.wav"), 2*SampleRate, 500)
	}
	x := newHarness(t, func(c *Config, _ *fakeHelper) { c.Root = root })
	waitFor(t, "processed", func() bool { st := x.only(t).State; return st == StateDone || st == StateFailed })
	if got := x.only(t); got.State != StateDone || got.Seconds != 2 {
		t.Fatalf("meeting = %+v", got)
	}
}

func TestOrphanProcessedAfterAge(t *testing.T) {
	root := t.TempDir()
	x := newHarness(t, func(c *Config, _ *fakeHelper) { c.Root = root })
	x.record(t)
	waitFor(t, "recording", func() bool { r := x.m.Status().Recording; return r != nil && r.Segments == 3 })
	x.stop()
	mt := x.only(t)
	clock := &fakeClock{t: mt.LastSegment.Add(orphanAge)}
	y := newHarness(t, func(c *Config, _ *fakeHelper) { c.Root = root; c.Now = clock.Now })
	waitFor(t, "processed", func() bool { return y.only(t).State == StateDone })
	if y.only(t).StopBy != "restart" {
		t.Fatalf("stop_by = %s", y.only(t).StopBy)
	}
}

func TestAudioRetention(t *testing.T) {
	x := newHarness(t, nil)
	x.record(t)
	waitFor(t, "recording", func() bool { r := x.m.Status().Recording; return r != nil && r.Segments == 3 })
	x.m.StopRecording("user")
	waitFor(t, "processed", func() bool { return x.only(t).State == StateDone })
	id := x.only(t).ID
	if _, err := x.m.KeepAudio(id, true); err != nil {
		t.Fatal(err)
	}
	x.clock.Add(AudioRetention + time.Hour)
	x.m.sweepAudio()
	if x.only(t).AudioDeleted {
		t.Fatal("kept audio deleted")
	}
	x.m.KeepAudio(id, false)
	x.m.sweepAudio()
	if !x.only(t).AudioDeleted {
		t.Fatal("expired audio kept")
	}
	if _, err := os.Stat(filepath.Join(x.m.Store().Dir(id), "audio")); !os.IsNotExist(err) {
		t.Fatalf("audio dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(x.m.Store().Dir(id), "summary.md")); err != nil {
		t.Fatal("summary went with the audio")
	}
}

// A meeting queued behind another keeps its audio, whoever asks: its transcript is gone until it
// is recognised again.
func TestQueuedMeetingKeepsItsAudio(t *testing.T) {
	m, id := idle(t, StateDone, &fakeHelper{t: t})
	audio := filepath.Join(m.store.Dir(id), "audio", "mic.m4a")
	if _, err := m.store.Update(id, func(mt *Meeting) { mt.AudioExpires = time.Now().Add(-time.Hour) }); err != nil {
		t.Fatal(err)
	}
	m.processing = "another"
	if err := m.Retranscribe(context.Background(), id, "English"); err != nil {
		t.Fatal(err)
	}
	kept := func(what string) {
		t.Helper()
		if mt, _ := m.store.Get(id); mt.AudioDeleted {
			t.Errorf("%s: marked deleted", what)
		}
		if _, err := os.Stat(audio); err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	if err := m.DeleteAudio(id); err == nil {
		t.Error("deleting a queued meeting's audio was accepted")
	}
	kept("delete")
	m.sweepAudio()
	kept("sweep")

	if _, err := m.store.Update(id, func(mt *Meeting) { mt.State = StateRecording }); err != nil {
		t.Fatal(err)
	}
	if err := m.DeleteAudio(id); err == nil {
		t.Error("deleting a recording's audio was accepted")
	}
	kept("recording")

	if _, err := m.store.Update(id, func(mt *Meeting) { mt.State = StateDone }); err != nil {
		t.Fatal(err)
	}
	if err := m.DeleteAudio(id); err != nil {
		t.Fatalf("delete once processed: %v", err)
	}
	if mt, _ := m.store.Get(id); !mt.AudioDeleted {
		t.Error("not marked deleted once processed")
	}
	if _, err := os.Stat(audio); !os.IsNotExist(err) {
		t.Errorf("audio once processed: %v", err)
	}
}

func TestSummaryFailureThenRetry(t *testing.T) {
	var fail = true
	var mu sync.Mutex
	x := newHarness(t, func(c *Config, _ *fakeHelper) {
		c.Summarize = func(context.Context, string, string, string) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			if fail {
				return "", errors.New("model down")
			}
			return "纪要正文", nil
		}
	})
	x.record(t)
	waitFor(t, "recording", func() bool { r := x.m.Status().Recording; return r != nil && r.Segments == 3 })
	x.m.StopRecording("user")
	waitFor(t, "failed", func() bool { return x.only(t).State == StateFailed })
	if !strings.Contains(x.only(t).Error, "model down") {
		t.Fatalf("error = %s", x.only(t).Error)
	}
	x.asr.mu.Lock()
	before := len(x.asr.calls)
	x.asr.mu.Unlock()
	mu.Lock()
	fail = false
	mu.Unlock()
	if err := x.m.Retry(x.only(t).ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "done", func() bool { return x.only(t).State == StateDone })
	x.asr.mu.Lock()
	after := len(x.asr.calls)
	x.asr.mu.Unlock()
	if after != before {
		t.Fatalf("retry transcribed again (%d → %d)", before, after)
	}
}

// idle is a manager whose processing loop does not run, with one meeting in state: what it was
// asked to process stays in its queue.
func idle(t *testing.T, state string, helper Helper) (*Manager, string) {
	t.Helper()
	m := New(Config{Root: t.TempDir(), Helper: helper, Now: time.Now})
	mt, err := m.store.Create(Meeting{Title: "周会", Started: time.Now(), State: state, Segments: 3, Error: "model down"})
	if err != nil {
		t.Fatal(err)
	}
	audio := filepath.Join(m.store.Dir(mt.ID), "audio")
	if err := os.MkdirAll(audio, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, track := range []string{"mic", "remote"} {
		if err := os.WriteFile(filepath.Join(audio, track+".m4a"), []byte("aac"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return m, mt.ID
}

// Retries of one failed meeting at once (a double click, a second tab) process it once.
func TestRetryTwiceQueuesOnce(t *testing.T) {
	m, id := idle(t, StateFailed, &fakeHelper{t: t})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := m.Retry(id); err != nil {
				t.Errorf("Retry = %v", err)
			}
		}()
	}
	wg.Wait()
	if n := len(m.queue); n != 1 {
		t.Fatalf("queued %d times, want 1", n)
	}
}

// decoding is a helper that runs during once, inside its first Encode.
type decoding struct {
	*fakeHelper
	once   sync.Once
	during func()
}

func (d *decoding) Encode(ctx context.Context, in, out string) error {
	d.once.Do(d.during)
	return d.fakeHelper.Encode(ctx, in, out)
}

// A meeting queued by another call while its audio is decoded is not queued again, and what
// that run is working from is left alone.
func TestRetranscribeWhileDecoding(t *testing.T) {
	h := &decoding{fakeHelper: &fakeHelper{t: t}}
	m, id := idle(t, StateFailed, h)
	transcript := filepath.Join(m.store.Dir(id), "transcript.json")
	h.during = func() {
		if err := m.Retry(id); err != nil {
			t.Errorf("Retry = %v", err)
		}
		if err := os.WriteFile(transcript, []byte("{}"), 0o600); err != nil {
			t.Error(err)
		}
	}
	if err := m.Retranscribe(context.Background(), id, "English"); err == nil {
		t.Error("a meeting being processed was accepted")
	}
	if n := len(m.queue); n != 1 {
		t.Errorf("queued %d times, want 1", n)
	}
	if mt, _ := m.store.Get(id); mt.State != StateProcessing || mt.Language != "" {
		t.Errorf("meeting = %+v, want the retry's", mt)
	}
	if _, err := os.Stat(transcript); err != nil {
		t.Errorf("transcript of the run in progress: %v", err)
	}
}

// With the queue full the call says so and the meeting can be retried, rather than showing as
// processing until the next start.
func TestQueueFullLeavesMeetingRetryable(t *testing.T) {
	for name, call := range map[string]func(*Manager, string) error{
		"retry":        (*Manager).Retry,
		"retranscribe": func(m *Manager, id string) error { return m.Retranscribe(context.Background(), id, "English") },
	} {
		t.Run(name, func(t *testing.T) {
			m, id := idle(t, StateFailed, &fakeHelper{t: t})
			for range cap(m.queue) {
				m.queue <- "other"
			}
			if err := call(m, id); err == nil {
				t.Error("no error with the queue full")
			}
			if mt, _ := m.store.Get(id); mt.State != StateFailed || mt.Error == "" {
				t.Errorf("state = %q (%q), want failed with the reason", mt.State, mt.Error)
			}
			for range cap(m.queue) {
				<-m.queue
			}
			if err := m.Retry(id); err != nil || len(m.queue) != 1 {
				t.Errorf("retry once there is room: %v, queued %d", err, len(m.queue))
			}
		})
	}
}

func TestConcatPadsMissingSegment(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.wav"), filepath.Join(dir, "b.wav")
	writeSegment(t, a, 8000, 1)
	writeSegment(t, b, 16000, 2)
	secs, err := ConcatWAV(filepath.Join(dir, "out.wav"), []string{a, filepath.Join(dir, "missing.wav"), b}, []float64{0, 0.25, 0})
	if err != nil || secs != 1.75 {
		t.Fatalf("secs=%v err=%v", secs, err)
	}
	if got, _ := WAVSeconds(filepath.Join(dir, "out.wav")); got != 1.75 {
		t.Fatalf("WAVSeconds = %v", got)
	}
}

func TestParseSummary(t *testing.T) {
	md, todos := parseSummary(summaryReply)
	if strings.Contains(md, "json") || len(todos) != 2 || !todos[0].Mine || todos[1].Mine {
		t.Fatalf("md=%q todos=%+v", md, todos)
	}
	md, todos = parseSummary("只有正文")
	if md != "只有正文" || todos != nil {
		t.Fatalf("plain: %q %v", md, todos)
	}
	now := time.Date(2026, 11, 9, 10, 0, 0, 0, time.Local)
	if d := dueOf("2026-11-08", now); !d.IsZero() {
		t.Fatalf("past due kept: %v", d)
	}
}

func TestRetranscribeInAnotherLanguage(t *testing.T) {
	x := newHarness(t, nil)
	x.record(t)
	waitFor(t, "recording", func() bool { r := x.m.Status().Recording; return r != nil && r.Segments == 3 })
	x.m.StopRecording("user")
	waitFor(t, "done", func() bool { return x.only(t).State == StateDone })
	id := x.only(t).ID
	if err := x.m.Retranscribe(context.Background(), id, "Klingon"); err == nil {
		t.Fatal("unknown language accepted")
	}
	if err := x.m.Retranscribe(context.Background(), id, "English"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "done again", func() bool {
		mt := x.only(t)
		return mt.State == StateDone && mt.Language == "English" && len(x.asrCalls()) == 4
	})
	calls := x.asrCalls()
	if !strings.HasSuffix(calls[2], "|English") || !strings.HasSuffix(calls[3], "|English") {
		t.Fatalf("calls = %q", calls)
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	// The same to-do keeps its promise; no second one is made.
	if len(x.promises) != 1 || x.only(t).Todos[0].Promise != "p1" {
		t.Fatalf("promises = %q todos = %+v", x.promises, x.only(t).Todos)
	}
}

// flaky is a helper whose next Encode is taken over by fault, once.
type flaky struct {
	*fakeHelper
	fault func(out string) error
}

func (f *flaky) Encode(ctx context.Context, in, out string) error {
	if fault := f.fault; fault != nil {
		f.fault = nil
		return fault(out)
	}
	return f.fakeHelper.Encode(ctx, in, out)
}

// A decode that stopped half way (disk full, request gone), said so or not, leaves nothing the
// next attempt would take for the recording.
func TestRetranscribeAfterHalfDecode(t *testing.T) {
	for name, exit := range map[string]error{"reported": errors.New("exit status 73"), "unreported": nil} {
		t.Run(name, func(t *testing.T) {
			h := &flaky{fakeHelper: &fakeHelper{t: t}, fault: func(out string) error {
				writeSegment(t, out, SampleRate, 700)
				return exit
			}}
			m, id := idle(t, StateDone, h)
			if _, err := m.store.Update(id, func(mt *Meeting) { mt.Seconds = 3 }); err != nil {
				t.Fatal(err)
			}
			if err := m.Retranscribe(context.Background(), id, "English"); err == nil {
				t.Fatal("a half decode was accepted")
			}
			audio := filepath.Join(m.store.Dir(id), "audio")
			if left, _ := filepath.Glob(filepath.Join(audio, "*.wav")); len(left) != 0 {
				t.Fatalf("left behind: %q", left)
			}
			if err := m.Retranscribe(context.Background(), id, "English"); err != nil {
				t.Fatal(err)
			}
			for _, track := range []string{"mic", "remote"} {
				if secs, err := WAVSeconds(filepath.Join(audio, track+".wav")); err != nil || secs != 3 {
					t.Errorf("%s = %v s, %v; want the whole 3", track, secs, err)
				}
			}
		})
	}
}

// Asked for twice at once (a double click), a meeting is recognised once: the second call does
// not write over the file the first is still decoding into.
func TestRetranscribeTwiceAtOnce(t *testing.T) {
	h := &flaky{fakeHelper: &fakeHelper{t: t}}
	m, id := idle(t, StateDone, h)
	again := func() error { return m.Retranscribe(context.Background(), id, "English") }
	overlaps, first, second := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	h.fault = func(out string) error {
		writeSegment(t, out, 3*SampleRate, 700)
		h.fault = func(out string) error {
			os.Remove(out)
			close(overlaps)
			<-first
			writeSegment(t, out, 3*SampleRate, 700)
			return nil
		}
		go func() { second <- again() }()
		select {
		case <-overlaps:
		case <-time.After(100 * time.Millisecond):
			h.fault = nil // it waits its turn
		}
		return nil
	}
	if err := again(); err != nil {
		t.Errorf("first call: %v", err)
	}
	close(first)
	if err := <-second; err == nil {
		t.Error("second call was accepted too")
	}
	if n := len(m.queue); n != 1 {
		t.Errorf("queued %d times, want 1", n)
	}
}

// A copy that failed, or that the helper wrongly called done (the disk filled up as it closed
// the file), costs neither the WAVs nor the copy already there.
func TestCompressKeepsAudioWhenCopyFails(t *testing.T) {
	broken := func(exit error) func(out string) error {
		return func(out string) error {
			os.WriteFile(out, []byte("half"), 0o600)
			return exit
		}
	}
	for name, exit := range map[string]error{"reported": errors.New("exit status 73"), "unreported": nil} {
		t.Run(name, func(t *testing.T) {
			h := &flaky{fakeHelper: &fakeHelper{t: t}, fault: broken(exit)}
			m, id := idle(t, StateProcessing, h)
			audio := filepath.Join(m.store.Dir(id), "audio")
			for _, track := range []string{"mic", "remote"} {
				writeSegment(t, filepath.Join(audio, track+".wav"), 3*SampleRate, 700)
			}
			mt, _ := m.store.Get(id)
			m.compressAudio(context.Background(), mt)
			if b, _ := os.ReadFile(filepath.Join(audio, "mic.m4a")); string(b) != "aac" {
				t.Errorf("mic.m4a = %q, want the earlier copy", b)
			}
			for _, track := range []string{"mic", "remote"} {
				if _, err := os.Stat(filepath.Join(audio, track+".wav")); err != nil {
					t.Error(err)
				}
			}
			// With room again both tracks are compressed and nothing else stays.
			m.compressAudio(context.Background(), mt)
			var names []string
			ents, _ := os.ReadDir(audio)
			for _, e := range ents {
				names = append(names, e.Name())
			}
			if !slices.Equal(names, []string{"mic.m4a", "remote.m4a"}) {
				t.Errorf("audio = %q", names)
			}
		})
	}
}

// A far end judged silent by mistake is listened to when the user asks for the meeting again.
func TestRetranscribeIgnoresSilent(t *testing.T) {
	x := newHarness(t, nil)
	x.record(t)
	waitFor(t, "recording", func() bool { r := x.m.Status().Recording; return r != nil && r.Segments == 3 })
	x.m.StopRecording("user")
	waitFor(t, "done", func() bool { return x.only(t).State == StateDone })
	id := x.only(t).ID
	if _, err := x.m.Store().Update(id, func(mt *Meeting) { mt.Silent = true }); err != nil {
		t.Fatal(err)
	}
	if err := x.m.Retranscribe(context.Background(), id, "English"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "done again", func() bool { mt := x.only(t); return mt.State == StateDone && mt.Language == "English" })
	if calls := x.asrCalls(); len(calls) != 4 || x.only(t).Silent {
		t.Fatalf("calls = %q silent=%v", calls, x.only(t).Silent)
	}
}

// TestRetranscribeRightAfterDone pins that a meeting shown as done can be
// retranscribed at once: the processing loop still runs the done notice for
// it, and that tail must not read as busy.
func TestRetranscribeRightAfterDone(t *testing.T) {
	inNotice, release := make(chan struct{}), make(chan struct{})
	x := newHarness(t, func(c *Config, _ *fakeHelper) {
		c.Notify = func(key, title, body string) {
			if strings.HasSuffix(title, "的纪要好了") {
				select {
				case inNotice <- struct{}{}:
					<-release
				default:
				}
			}
		}
	})
	x.record(t)
	waitFor(t, "recording", func() bool { r := x.m.Status().Recording; return r != nil && r.Segments == 3 })
	x.m.StopRecording("user")
	<-inNotice
	defer close(release)
	if st := x.only(t).State; st != StateDone {
		t.Fatalf("state during the done notice = %q, want done", st)
	}
	if err := x.m.Retranscribe(context.Background(), x.only(t).ID, "English"); err != nil {
		t.Fatalf("retranscribe while the done notice is sent: %v", err)
	}
}

func (x *harness) asrCalls() []string {
	x.asr.mu.Lock()
	defer x.asr.mu.Unlock()
	return append([]string(nil), x.asr.calls...)
}

func TestDetectedMeetingWaitsForTheUser(t *testing.T) {
	x := newHarness(t, nil)
	if _, err := x.m.Start(); err != ErrNoMeeting {
		t.Fatalf("start with no meeting: %v", err)
	}
	x.snap(teams)
	waitFor(t, "detected", func() bool { return x.m.Status().Detected != nil })
	st := x.m.Status()
	if st.Detected.Title != "客户 A 周会" || st.Recording != nil || x.h.records != 0 || len(x.m.Store().List()) != 0 {
		t.Fatalf("detection recorded or lost the calendar title: %+v", st)
	}
	x.mu.Lock()
	notices := strings.Join(x.notices, "\n")
	x.mu.Unlock()
	if !strings.Contains(notices, "检测到「客户 A 周会」，要录音吗？") {
		t.Fatalf("notices = %s", notices)
	}
	// 不录: it stays off while the program keeps the microphone.
	x.m.Dismiss()
	x.snap(teams)
	x.clock.Add(time.Minute)
	x.snap(teams)
	if st := x.m.Status(); st.Detected != nil || st.Recording != nil {
		t.Fatalf("dismissed meeting came back: %+v", st)
	}
	// The program leaves the microphone past the grace; the next use is offered again.
	x.snap()
	x.clock.Add(Grace + time.Second)
	x.snap()
	x.snap(teams)
	waitFor(t, "offered again", func() bool { return x.m.Status().Detected != nil })
	// Leaving the microphone without anyone choosing to record takes the offer away.
	x.snap()
	x.clock.Add(Grace + time.Second)
	x.snap()
	waitFor(t, "offer gone", func() bool { return x.m.Status().Detected == nil })
	if len(x.m.Store().List()) != 0 {
		t.Fatal("a meeting nobody recorded was stored")
	}
}

func TestConcatRefusesUnreadableSegment(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "000001.wav")
	// A CAF file under a .wav name: what AVAudioFile writes for an unknown extension.
	if err := os.WriteFile(bad, []byte("caff\x00\x01\x00\x00desc"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ConcatWAV(filepath.Join(dir, "out.wav"), []string{bad}, []float64{30}); err == nil {
		t.Fatal("unreadable segment padded with silence")
	}
}

func TestPartialSegmentsAreNotListed(t *testing.T) {
	s := &Store{Root: t.TempDir()}
	writeSegment(t, filepath.Join(s.Root, "m", "audio", "mic", "000001.wav"), 10, 1)
	writeSegment(t, filepath.Join(s.Root, "m", "audio", "mic", "part-000002.wav"), 10, 1)
	if got := s.segments("m", "mic"); len(got) != 1 || filepath.Base(got[0]) != "000001.wav" {
		t.Fatalf("segments = %v", got)
	}
}

func TestPauseMineSilencesOnlyMyTrack(t *testing.T) {
	x := newHarness(t, nil)
	x.record(t)
	waitFor(t, "recording", func() bool { r := x.m.Status().Recording; return r != nil && r.Segments == 3 })
	if _, err := x.m.PauseMine(true); err != nil {
		t.Fatal(err)
	}
	x.m.PauseMine(true) // a second pause keeps the one stretch
	x.clock.Add(2 * time.Second)
	mt, err := x.m.PauseMine(false)
	if err != nil {
		t.Fatal(err)
	}
	if len(mt.MinePaused) != 1 || mt.MinePaused[0].Start != 2.5 || mt.MinePaused[0].End != 5.5 {
		t.Fatalf("paused = %+v", mt.MinePaused)
	}
	if st := x.m.Status(); st.Recording == nil || len(st.Recording.MinePaused) != 1 {
		t.Fatalf("status lost the pause: %+v", st.Recording)
	}
	x.m.StopRecording("user")
	if _, err := x.m.PauseMine(true); err == nil {
		t.Fatal("paused with nothing recording")
	}
	waitFor(t, "done", func() bool { return x.only(t).State == StateDone })
}

func TestSilenceWAV(t *testing.T) {
	p := filepath.Join(t.TempDir(), "mic.wav")
	writeSegment(t, p, 4*SampleRate, 1000)
	if err := SilenceWAV(p, []Span{{Start: 1, End: 2}, {Start: 3}}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	pcm := b[44:]
	at := func(sec float64) int16 {
		i := int(sec*SampleRate) * 2
		return int16(binary.LittleEndian.Uint16(pcm[i:]))
	}
	if at(0.5) != 1000 || at(1.5) != 0 || at(2.5) != 1000 || at(3.5) != 0 {
		t.Fatalf("samples %d %d %d %d", at(0.5), at(1.5), at(2.5), at(3.5))
	}
}

func TestGlossary(t *testing.T) {
	root, ws := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(root, GlossaryFile), []byte("# mine\nACME\n灵眸 # DataHub's model\n\n"), 0o600)
	os.WriteFile(filepath.Join(ws, "CLAUDE.md"), []byte("The VPC and ALB plan, VPC again; DataHub on p5en. See `CodeSpan` and https://x.io/NotATerm v1 The"), 0o600)
	old := t.TempDir()
	os.WriteFile(filepath.Join(old, "README.md"), []byte("OldTerm OldTerm"), 0o600)
	past := time.Now().Add(-60 * 24 * time.Hour)
	os.Chtimes(filepath.Join(old, "README.md"), past, past)
	got := Glossary(root, []ClueWorkspace{{Name: "Orbit", Path: ws}, {Name: "stale", Path: old}}, 80, time.Now())
	want := "ACME,灵眸,VPC,ALB,DataHub,p5en,Orbit"
	if strings.Join(got, ",") != want {
		t.Fatalf("glossary = %v, want %s", got, want)
	}
	if got := Glossary(root, nil, 1, time.Now()); len(got) != 1 || got[0] != "ACME" {
		t.Fatalf("capped glossary = %v", got)
	}
}

func TestMatchWorkspaces(t *testing.T) {
	// "QA" is two letters on purpose: the shortest name a meeting can point at.
	all := []ClueWorkspace{{Name: "QA", Path: "/w/qa"}, {Name: "naozhi", Path: "/w/n"}, {Name: "x", Path: "/w/x"}}
	got := matchWorkspaces(all, Meeting{Title: "QA 周会", Attendees: []string{"bob"}})
	if len(got) != 1 || got[0].Name != "QA" {
		t.Fatalf("matched %v", got)
	}
	if got := matchWorkspaces(all, Meeting{Title: "Teams 会议 16:55"}); len(got) != 0 {
		t.Fatalf("matched %v", got)
	}
}

// A Feishu call started minutes before a Zoom webinar on the calendar must not take the
// webinar's name; the same event still names a Zoom meeting or one joined in a browser.
func TestEventAtSkipsAnotherProgramsMeeting(t *testing.T) {
	now := time.Date(2026, 11, 25, 22, 57, 0, 0, time.Local)
	zoom := CalendarEvent{Title: "Webinar", Start: now.Add(3 * time.Minute), End: now.Add(48 * time.Minute),
		Link: "https://amazon.zoom.us/j/123?pwd=x"}
	unlinked := CalendarEvent{Title: "周会", Start: now.Add(-time.Hour), End: now.Add(time.Hour)}
	app := func(name string) App {
		for _, a := range Apps {
			if a.Name == name {
				return a
			}
		}
		t.Fatalf("no app %s", name)
		return App{}
	}
	cases := []struct {
		app    string
		events []CalendarEvent
		want   string
	}{
		{"飞书", []CalendarEvent{zoom}, ""},
		{"飞书", []CalendarEvent{unlinked, zoom}, "周会"},
		{"Zoom", []CalendarEvent{unlinked, zoom}, "Webinar"},
		{"Chrome", []CalendarEvent{zoom}, "Webinar"},
		{"飞书", []CalendarEvent{{Title: "飞书会", Start: now, End: now.Add(time.Hour), Link: "https://vc.feishu.cn/j/1"}}, "飞书会"},
		{"飞书", []CalendarEvent{{Title: "外链", Start: now, End: now.Add(time.Hour), Link: "https://example.com/x"}}, "外链"},
	}
	for _, c := range cases {
		e, _ := eventAt(c.events, now, app(c.app))
		if e.Title != c.want {
			t.Errorf("%s: got %q, want %q", c.app, e.Title, c.want)
		}
	}
}

// TestObserveReadsAuthAtUnderLock runs observe's ActStart against refreshAuth, as housekeeping's
// refresh may overlap a snapshot from Watch: under -race an unlocked read of authAt is reported.
func TestObserveReadsAuthAtUnderLock(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 11, 9, 10, 0, 0, 0, time.Local)}
	h := &fakeHelper{t: t, auth: Auth{Microphone: "authorized", AudioCapture: "not_determined"}}
	m := New(Config{Root: t.TempDir(), Helper: h, Now: clock.Now})
	ctx := context.Background()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 200 {
			m.refreshAuth(ctx)
		}
	}()
	for range 200 {
		m.mu.Lock()
		m.det = Detector{}
		m.mu.Unlock()
		m.observe(ctx, []Proc{teams})
		clock.Add(2 * time.Minute)
	}
	<-done
	if m.Status().Detected != nil {
		t.Fatal("offered a recording without authorisation")
	}
}

// grantHelper answers Status and Request from fields a test changes while Authorize polls.
type grantHelper struct {
	*fakeHelper
	mu              sync.Mutex
	status, request Auth
}

func (g *grantHelper) Status(context.Context) (Auth, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.status, nil
}

func (g *grantHelper) Request(context.Context) (Auth, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.request, nil
}

// TestAuthorizeOffersTheMeetingPassedOver: a meeting that started before the grants were given
// is offered once they are, even though the helper's own answer to the prompts came back stale,
// and each notice closes once what it said no longer holds.
func TestAuthorizeOffersTheMeetingPassedOver(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 11, 24, 14, 0, 0, 0, time.Local)}
	undecided := Auth{Microphone: "not_determined", AudioCapture: "not_determined"}
	g := &grantHelper{fakeHelper: &fakeHelper{t: t}, status: undecided, request: undecided}
	var mu sync.Mutex
	var pushed, closed []string
	m := New(Config{Root: t.TempDir(), Helper: g, Now: clock.Now, AuthPollEvery: time.Millisecond,
		Notify:   func(key, _, _ string) { mu.Lock(); pushed = append(pushed, key); mu.Unlock() },
		Unnotify: func(key string) { mu.Lock(); closed = append(closed, key); mu.Unlock() }})
	ctx := context.Background()

	m.observe(ctx, []Proc{teams})
	if m.Status().Detected != nil {
		t.Fatal("offered a recording without the grants")
	}

	g.mu.Lock()
	g.status = Auth{Microphone: "authorized", AudioCapture: "authorized"}
	g.mu.Unlock()
	if a, err := m.Authorize(ctx); err != nil || !a.Ready() {
		t.Fatalf("Authorize = %+v, %v; want the grants read back as ready", a, err)
	}
	if d := m.Status().Detected; d == nil || d.App != "Teams" {
		t.Fatalf("Detected = %+v; want the Teams meeting offered", d)
	}
	m.observe(ctx, []Proc{teams})
	m.Dismiss()

	mu.Lock()
	defer mu.Unlock()
	if want := []string{"meeting:auth", "meeting:detected"}; !slices.Equal(pushed, want) {
		t.Errorf("pushed %v, want %v", pushed, want)
	}
	if want := []string{"meeting:auth", "meeting:detected"}; !slices.Equal(closed, want) {
		t.Errorf("closed %v, want %v", closed, want)
	}
}

func TestDropHintEchoes(t *testing.T) {
	hint := hintText(Hints{Title: "[Biweekly] Tiger Team Meeting", Attendees: []string{"俊杰"}})
	segs := []Segment{
		{Text: "会议：[Biweekly] Tiger Team Meeting。"},
		{Text: "会议：[Biweekly] Tiger Team Meeting，参会人：俊杰。"},
		{Text: "Tiger Team Meeting 今天先到这里。"},
		{Text: "会议开始吧。"},
		{Text: "Tiger Team Meeting"},
	}
	var got []string
	for _, s := range dropHintEchoes(segs, hint) {
		got = append(got, s.Text)
	}
	if want := []string{"Tiger Team Meeting 今天先到这里。", "会议开始吧。", "Tiger Team Meeting"}; !slices.Equal(got, want) {
		t.Errorf("kept %q, want %q", got, want)
	}
}

// TestTodoLineOfWork: the summary session is shown the user's lines of work in progress and
// may put one of the user's own to-dos under one (planner RFC §15.24). Its word is checked
// against the lines as they stand: a line it made up, one that is over, and a line named for
// somebody else's to-do are as if none were named.
func TestTodoLineOfWork(t *testing.T) {
	reply := "## 结论\n月底前对完账。\n\n```json\n{\"todos\":[" +
		`{"owner":"你","text":"对 11 月的账单","due":"2026-11-20","mine":true,"front":" cost "},` +
		`{"owner":"你","text":"订周三的机票","due":"","mine":true},` +
		`{"owner":"你","text":"问法务合同","due":"","mine":true,"front":"legal"},` +
		`{"owner":"你","text":"收尾旧项目","due":"","mine":true,"front":"old"},` +
		`{"owner":"Bob","text":"准备演示","due":"","mine":false,"front":"cost"}` +
		"]}\n```\n"
	x := newHarness(t, func(c *Config, _ *fakeHelper) {
		// The line "old" ended: the ledger lists only the ones in progress.
		c.Fronts = func() []Front { return []Front{{ID: "cost", Name: "费用\n跟踪"}, {ID: "trip", Name: "出差"}} }
		summarize := c.Summarize
		c.Summarize = func(ctx context.Context, key, dir, text string) (string, error) {
			_, _ = summarize(ctx, key, dir, text)
			return reply, nil
		}
	})
	x.record(t)
	waitFor(t, "recording", func() bool { r := x.m.Status().Recording; return r != nil && r.Segments == 3 })
	x.m.StopRecording("user")
	waitFor(t, "done", func() bool { return x.only(t).State == StateDone })
	x.mu.Lock()
	defer x.mu.Unlock()
	// The prompt lists the lines, each on one line, and says when to name one.
	for _, want := range []string{"<fronts>\ncost：费用 跟踪\ntrip：出差\n</fronts>", `"front":"<那件事的 id>"`, "拿不准、或哪件都不属于，就不加"} {
		if !strings.Contains(x.prompts[0], want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	if want := []string{"cost", "", "", ""}; !slices.Equal(x.lines, want) {
		t.Errorf("promises registered under %q, want %q", x.lines, want)
	}
	var got []string
	for _, td := range x.only(t).Todos {
		got = append(got, td.Text+"|"+td.Front+"|"+td.Promise)
	}
	if want := []string{"对 11 月的账单|cost|p1", "订周三的机票||p2", "问法务合同||p3", "收尾旧项目||p4", "准备演示||"}; !slices.Equal(got, want) {
		t.Errorf("todos = %q, want %q", got, want)
	}
}

// TestSummaryPromptWithoutFronts: with no line of work in progress (or no ledger) the summary
// is asked for none.
func TestSummaryPromptWithoutFronts(t *testing.T) {
	p := summaryPrompt(Meeting{Title: "周会"}, "[00:01] 你：开始吧\n", Clues{}, nil, time.Date(2026, 11, 9, 10, 0, 0, 0, time.Local))
	if strings.Contains(p, "fronts") || strings.Contains(p, `"front"`) {
		t.Errorf("prompt names lines of work with none in progress:\n%s", p)
	}
}

// TestRetranscribeKeepsTheLine: a meeting recognised again keeps each to-do's promise, and the
// line the promise was registered under, whatever the new summary says of it.
func TestRetranscribeKeepsTheLine(t *testing.T) {
	front := "cost"
	var mu sync.Mutex
	x := newHarness(t, func(c *Config, _ *fakeHelper) {
		c.Fronts = func() []Front { return []Front{{ID: "cost", Name: "费用跟踪"}, {ID: "trip", Name: "出差"}} }
		c.Summarize = func(context.Context, string, string, string) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			return "纪要\n\n```json\n{\"todos\":[{\"owner\":\"你\",\"text\":\"对账\",\"due\":\"\",\"mine\":true,\"front\":\"" + front + "\"}]}\n```\n", nil
		}
	})
	x.record(t)
	waitFor(t, "recording", func() bool { r := x.m.Status().Recording; return r != nil && r.Segments == 3 })
	x.m.StopRecording("user")
	waitFor(t, "done", func() bool { return x.only(t).State == StateDone })
	mu.Lock()
	front = "trip"
	mu.Unlock()
	if err := x.m.Retranscribe(context.Background(), x.only(t).ID, "English"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "done again", func() bool {
		mt := x.only(t)
		return mt.State == StateDone && mt.Language == "English" && len(x.asrCalls()) == 4
	})
	x.mu.Lock()
	defer x.mu.Unlock()
	if td := x.only(t).Todos; len(x.promises) != 1 || len(td) != 1 || td[0].Promise != "p1" || td[0].Front != "cost" {
		t.Fatalf("promises = %q under %q, todos = %+v; want the one promise still under cost", x.promises, x.lines, td)
	}
}

// TestRetranscribeKnowsTheSameToDo: a re-recognised meeting's summary words a to-do its own way
// and is told which are registered: one it says is the same keeps its promise, a new one gets
// its own, and one it leaves out stays known, so a third summary naming it registers nothing.
func TestRetranscribeKnowsTheSameToDo(t *testing.T) {
	replies := []string{
		`{"owner":"你","text":"对账","mine":true},{"owner":"你","text":"订机票","mine":true}`,
		`{"owner":"你","text":"核对 11 月的账目","mine":true,"same":"p1"},{"owner":"你","text":"写周报","mine":true,"same":"p9"}`,
		`{"owner":"你","text":"订机票","mine":true}`,
	}
	var prompts []string
	var mu sync.Mutex
	x := newHarness(t, func(c *Config, _ *fakeHelper) {
		c.Summarize = func(_ context.Context, _, _, text string) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			prompts = append(prompts, text)
			return "纪要\n\n```json\n{\"todos\":[" + replies[len(prompts)-1] + "]}\n```\n", nil
		}
	})
	x.record(t)
	waitFor(t, "recording", func() bool { r := x.m.Status().Recording; return r != nil && r.Segments == 3 })
	x.m.StopRecording("user")
	waitFor(t, "done", func() bool { return x.only(t).State == StateDone })
	for i, lang := range []string{"English", "Chinese"} {
		if err := x.m.Retranscribe(context.Background(), x.only(t).ID, lang); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "done again", func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(prompts) == i+2 && x.only(t).State == StateDone
		})
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Contains(prompts[0], "<registered>") || !strings.Contains(prompts[1], "p1：对账\np2：订机票\n</registered>") {
		t.Errorf("second prompt does not list what is registered:\n%s", prompts[1])
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	got := map[string]string{}
	for _, td := range x.only(t).Todos {
		got[td.Promise] = td.Text
		if td.Same != "" {
			t.Errorf("to-do kept what the reply said it was: %+v", td)
		}
	}
	want := map[string]string{"p1": "核对 11 月的账目", "p2": "订机票", "p3": "写周报"}
	if len(x.promises) != 3 || !maps.Equal(got, want) {
		t.Errorf("registered %q, to-dos %v; want three promises, %v", x.promises, got, want)
	}
}

// TestGapIsTold: time that passed with nothing recorded — the Mac slept — is on the meeting,
// where in the recording it is, in the summary's prompt and in the notice; a new part's few
// seconds are not.
func TestGapIsTold(t *testing.T) {
	x := newHarness(t, func(_ *Config, h *fakeHelper) { h.exits = []int{ExitInputChanged, ExitInputChanged} })
	x.h.beforePart = func(n int) {
		switch n {
		case 2:
			x.clock.Add(20 * time.Second)
		case 3:
			x.clock.Add(44 * time.Minute)
		}
	}
	x.record(t)
	waitFor(t, "segments", func() bool { r := x.m.Status().Recording; return r != nil && r.Segments == 9 })
	x.m.StopRecording("user")
	waitFor(t, "done", func() bool { return x.only(t).State == StateDone })
	mt := x.only(t)
	if len(mt.Gaps) != 1 || mt.Gaps[0].At != 6 || math.Round(mt.Gaps[0].Seconds/60) != 44 {
		t.Fatalf("gaps = %+v, want one of 44 minutes at 6s", mt.Gaps)
	}
	const want = "中间约 44 分钟没有录到（电脑睡眠或录音中断；00:06 处缺 44 分钟）"
	// Sent after the meeting is marked done; the detector's offer came before it.
	var notice string
	waitFor(t, "notice", func() bool {
		x.mu.Lock()
		defer x.mu.Unlock()
		notice = x.notices[len(x.notices)-1]
		return strings.Contains(notice, "的纪要好了")
	})
	if !strings.Contains(notice, want) {
		t.Errorf("notice = %q", notice)
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if !strings.Contains(x.prompts[len(x.prompts)-1], want) {
		t.Errorf("prompt does not say the recording lacks a stretch")
	}
}

// TestManualGapAtTheEnd: a manual recording runs until the user stops it, so what was not
// recorded before they did is missing too; a meeting's end is only seen late, and is not.
func TestManualGapAtTheEnd(t *testing.T) {
	x := newHarness(t, func(c *Config, _ *fakeHelper) { c.Calendar = nil })
	x.manual(t)
	waitFor(t, "segments", func() bool { r := x.m.Status().Recording; return r != nil && r.Segments == 3 })
	x.clock.Add(10 * time.Minute)
	x.m.StopRecording("user")
	waitFor(t, "done", func() bool { return x.only(t).State == StateDone })
	if g := x.only(t).Gaps; len(g) != 1 || g[0].At != 3 {
		t.Errorf("gaps = %+v, want one at the end", g)
	}
}

// manual is the user's 手动录音, once Run is under way.
func (x *harness) manual(t *testing.T) Meeting {
	t.Helper()
	var mt Meeting
	waitFor(t, "manual start", func() bool {
		var err error
		mt, err = x.m.StartManual()
		if errors.Is(err, errNotRunning) {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		return true
	})
	return mt
}

func (x *harness) records() int {
	x.h.mu.Lock()
	defer x.h.mu.Unlock()
	return x.h.records
}

func TestManualRecordingRunsUntilTheUserStops(t *testing.T) {
	x := newHarness(t, func(c *Config, h *fakeHelper) { c.Calendar = nil; h.silent = true })
	mt := x.manual(t)
	if !mt.Manual || mt.App != "" || mt.Title != "手动录音 10:00" {
		t.Fatalf("manual = %+v", mt)
	}
	waitFor(t, "segments", func() bool { r := x.m.Status().Recording; return r != nil && r.Segments == 3 })
	x.h.mu.Lock()
	optional, bundles := x.h.optional, x.h.bundles
	x.h.mu.Unlock()
	// The microphone alone when nothing plays; every meeting program and browser when one does.
	if fmt.Sprint(optional) != "[true]" || !slices.Contains(bundles, "com.microsoft.teams") || !slices.Contains(bundles, "com.google.Chrome") {
		t.Fatalf("optional=%v bundles=%v", optional, bundles)
	}
	if _, err := x.m.StartManual(); !errors.Is(err, ErrRecording) {
		t.Fatalf("second start: %v", err)
	}
	if _, err := x.m.Start(); !errors.Is(err, ErrRecording) {
		t.Fatalf("meeting start while recording: %v", err)
	}
	// A meeting program taking the microphone is not offered: the helper starts a new part to
	// take it in, and its leaving ends nothing.
	x.snap(teams)
	waitFor(t, "retap", func() bool { return x.records() == 2 })
	if st := x.m.Status(); st.Detected != nil || st.Recording == nil {
		t.Fatalf("status = %+v", st)
	}
	x.snap()
	x.clock.Add(Grace + time.Second)
	x.snap()
	x.snap()
	if x.m.Status().Recording == nil {
		t.Fatal("the meeting program's leaving stopped a manual recording")
	}
	x.h.mu.Lock()
	starts := fmt.Sprint(x.h.starts)
	x.h.mu.Unlock()
	if starts != "[1 4]" {
		t.Fatalf("starts %s", starts)
	}
	if !x.m.StopRecording("user") {
		t.Fatal("nothing to stop")
	}
	waitFor(t, "done", func() bool {
		x.mu.Lock()
		defer x.mu.Unlock()
		return x.only(t).State == StateDone && len(x.notices) == 1
	})
	mt = x.only(t)
	if !mt.Manual || mt.StopBy != "user" || mt.Seconds != 6 || mt.Error != "" {
		t.Fatalf("meeting = %+v", mt)
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	// No 录音吗 offer, and a silent far end is no grant missing for a manual recording.
	if strings.Contains(x.notices[0], "要录音吗") || strings.Contains(x.notices[0], "静音") || !strings.Contains(x.notices[0], "纪要好了") {
		t.Fatalf("notices = %q", x.notices)
	}
	if !strings.Contains(x.prompts[0], "手动开的录音") || !strings.Contains(x.prompts[0], "软件：手动录音") {
		t.Fatalf("prompt = %s", x.prompts[0])
	}
}

func TestManualTakesTheCalendarEvent(t *testing.T) {
	x := newHarness(t, nil)
	mt := x.manual(t)
	if mt.Title != "客户 A 周会" || fmt.Sprint(mt.Attendees) != "[Bob]" {
		t.Fatalf("manual = %+v", mt)
	}
}

func TestManualDoesNotRetapAProgramAlreadyTapped(t *testing.T) {
	x := newHarness(t, func(_ *Config, h *fakeHelper) { h.tapped = []string{"com.microsoft.teams2"} })
	x.manual(t)
	waitFor(t, "segments", func() bool { r := x.m.Status().Recording; return r != nil && r.Segments == 3 })
	x.snap(teams)
	x.snap(teams)
	if n := x.records(); n != 1 {
		t.Fatalf("records = %d", n)
	}
	if x.m.Status().Detected != nil {
		t.Fatal("offered while recording")
	}
}

func TestManualTakesOverTheOfferedMeeting(t *testing.T) {
	x := newHarness(t, nil)
	x.snap(teams)
	waitFor(t, "detected", func() bool { return x.m.Status().Detected != nil })
	x.manual(t)
	if st := x.m.Status(); st.Detected != nil || st.Recording == nil || !st.Recording.Manual {
		t.Fatalf("status = %+v", st)
	}
	x.snap()
	x.clock.Add(Grace + time.Second)
	x.snap()
	x.snap()
	if x.m.Status().Recording == nil {
		t.Fatal("the offered meeting's end stopped the manual recording")
	}
}

func TestManualResumesAfterRestart(t *testing.T) {
	root := t.TempDir()
	x := newHarness(t, func(c *Config, _ *fakeHelper) { c.Root = root })
	x.manual(t)
	waitFor(t, "recording", func() bool { r := x.m.Status().Recording; return r != nil && r.Segments == 3 })
	x.stop()
	// Nobody stopped it: the next run goes on with it, no meeting program needed.
	y := newHarness(t, func(c *Config, _ *fakeHelper) { c.Root = root })
	waitFor(t, "resumed", func() bool { r := y.m.Status().Recording; return r != nil && r.Segments == 6 })
	if mt := y.only(t); !mt.Manual {
		t.Fatalf("meeting = %+v", mt)
	}
}

func TestManualWithOldHelperFails(t *testing.T) {
	x := newHarness(t, func(_ *Config, h *fakeHelper) {
		h.perPart = 0
		h.exits = []int{exitNoProcess}
	})
	x.manual(t)
	waitFor(t, "failed", func() bool { ms := x.m.Store().List(); return len(ms) == 1 && ms[0].State == StateFailed })
	if mt := x.only(t); mt.Error != errOldHelper.Error() {
		t.Fatalf("error = %q", mt.Error)
	}
}
