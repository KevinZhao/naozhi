// Package meeting records online meetings on this Mac and turns them into transcripts, summaries
// and to-dos (docs/rfc/meeting-notes.md, M1).
//
// naozhi-audio (tools/naozhi-audio) does all Core Audio work; this package follows its process
// snapshots, offers 录音 when a meeting program takes the microphone and records once the user
// takes it up (MR1, revised 11-20: not every meeting is to be recorded), keeps the 30-second
// segments it writes, and after the meeting runs recognition, speaker separation and a
// one-shot summary session. Everything a meeting produces lives in its own directory under the
// state root.
package meeting

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// UnitID is the meeting recorder's unit in the journal.
const UnitID = "sys:meeting"

// SummaryKeyPrefix is the namespace of the summary sessions; the key is the prefix plus the
// meeting ID.
const SummaryKeyPrefix = "meeting:"

const (
	// silentPeak is the peak below which a track counts as silence (16-bit LSB ≈ 3e-5).
	silentPeak = 1e-4
	// maxRestarts bounds how often one recording restarts the helper without a new segment.
	maxRestarts = 5
	// maxNoProcess is how long a meeting's recording is retried while its program has no audio
	// process. The detector ends it before that, Grace after the program left the microphone; the
	// minute on top is how far apart its snapshots can be.
	maxNoProcess = Grace + time.Minute
	// orphanAge is how long a recording left by a restarted gateway waits to be resumed by the
	// same meeting before it is processed as ended.
	orphanAge = 10 * time.Minute
	// authEvery is how often the authorisation state is re-read.
	authEvery = 10 * time.Minute
	// summaryTimeout bounds the summary session.
	summaryTimeout = 15 * time.Minute
)

// Session runs the one-shot summary session key in dir with text and returns its reply; the
// session is gone when it returns.
type Session func(ctx context.Context, key, dir, text string) (string, error)

// Config wires a Manager. Only Root and Helper are required.
type Config struct {
	// Root is the meetings directory (<state root>/meetings).
	Root       string
	Helper     Helper
	Recognizer Recognizer
	Diarizer   Diarizer
	Summarize  Session
	// Calendar is the cached calendar (the scout's); nil or empty names meetings by program.
	Calendar func() []CalendarEvent
	// Clues is where the summary may look for project context; nil gives it none.
	Clues func() Clues
	// Fronts lists the user's lines of work in progress, for the summary to put the user's
	// to-dos under; nil or empty puts them under none.
	Fronts func() []Front
	// Promise registers one of the user's to-dos as a promise, under the line of work front
	// ("" for none), and returns its ID.
	Promise func(text string, due time.Time, front string) (string, error)
	// Notify pushes a notice; key ties repeats of one notice together.
	Notify func(key, title, body string)
	// Unnotify closes the notice of key once what it said no longer holds; nil leaves it.
	Unnotify func(key string)
	// Journal records a step as an activity entry.
	Journal func(data map[string]any)
	// Changed is told after every change of Status (the dashboard's recording chip).
	Changed func(Status)
	Now     func() time.Time
	// AuthPollEvery overrides authPollEvery (tests).
	AuthPollEvery time.Duration
}

// Status is the recorder as the dashboard sees it.
type Status struct {
	// Available is set when naozhi-audio is installed and the platform is macOS.
	Available bool `json:"available"`
	Auth      Auth `json:"auth"`
	// Recording is the meeting being recorded, nil when none.
	Recording *Meeting `json:"recording,omitempty"`
	// Detected is the meeting a program is in that nothing records yet: the dashboard offers
	// 录音 for it (MR1 as revised: not every meeting is to be recorded).
	Detected *Detected `json:"detected,omitempty"`
	// Processing is the meeting whose transcript or summary is being made.
	Processing string `json:"processing,omitempty"`
	Error      string `json:"error,omitempty"`
}

// Detected is a meeting program taking the microphone, since Since.
type Detected struct {
	App   string    `json:"app"`
	Since time.Time `json:"since"`
	// Title is the calendar event under way, "" when none.
	Title string `json:"title,omitempty"`
}

// Errors of Start and StartManual.
var (
	ErrNoMeeting  = errors.New("没有检测到正在进行的会议")
	ErrRecording  = errors.New("已经在录音")
	ErrNotReady   = errors.New("还没有录音授权：先在 设置 → 会议录音 里授权")
	errNotRunning = errors.New("录音器还没启动")
	// errOldHelper is a manual recording's error when naozhi-audio predates -optional-tap: it
	// then refuses to record with no meeting program playing.
	errOldHelper = errors.New("naozhi-audio 版本太旧，不支持手动录音：升级 naozhi 后再试")
)

// ManualTitle is a manual recording's title when no calendar event is under way.
const ManualTitle = "手动录音"

// Manager owns detection, recording and processing.
type Manager struct {
	cfg   Config
	store *Store

	mu      sync.Mutex
	det     Detector
	auth    Auth
	authAt  time.Time
	authErr string
	rec     *recording
	// detected is the meeting the detector follows that nobody chose to record (yet).
	detected *Detected
	// runCtx is Run's: a recording the user starts from a request outlives the request.
	runCtx context.Context
	// orphans are recordings a previous run of the gateway left in StateRecording.
	orphans    []Meeting
	processing string
	queue      chan string
	wg         sync.WaitGroup
	// unauthorisedTold is the day the "not authorised" notice went out.
	unauthorisedTold string
	// heldForAuth marks the followed meeting as passed over for want of the grants (not by the
	// user's 不录): once they are given, it is offered after all.
	heldForAuth bool

	// retranscribing lets one Retranscribe decode at a time: two (a double click, a second tab)
	// would write the same temporary file and spoil it for each other.
	retranscribing sync.Mutex
}

type recording struct {
	m       Meeting
	stop    chan struct{}
	stopped chan struct{}
	// retap ends the helper's current part without ending the recording, for a manual
	// recording to take in a meeting program that started after the part did: the tap is
	// made from the programs present when the helper starts.
	retap chan struct{}
	// tapped are the bundle IDs the current part's tap holds (its "started" line).
	tapped []string
	by     string
	// partStart is when the current helper run started: with the last segment's time it places
	// "now" on the recording's timeline.
	partStart time.Time
}

// New loads the meetings directory. It starts nothing: Run does.
func New(cfg Config) *Manager {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Manager{cfg: cfg, store: &Store{Root: cfg.Root}, queue: make(chan string, 64)}
}

// Store is the meetings directory.
func (m *Manager) Store() *Store { return m.store }

func (m *Manager) available() bool { return m != nil && m.cfg.Helper != nil && m.cfg.Root != "" }

// Run follows the meeting programs until ctx ends.
func (m *Manager) Run(ctx context.Context) {
	if !m.available() {
		return
	}
	m.refreshAuth(ctx)
	m.mu.Lock()
	m.runCtx = ctx
	m.mu.Unlock()
	for _, mt := range m.store.List() {
		switch mt.State {
		case StateRecording:
			m.mu.Lock()
			m.orphans = append(m.orphans, mt)
			m.mu.Unlock()
		case StateProcessing:
			m.enqueue(mt.ID)
		}
	}
	m.resumeManual(ctx)
	m.wg.Add(3)
	go func() { defer m.wg.Done(); m.processLoop(ctx) }()
	// The helper is stopped through its stdin, never killed with ctx: it then closes the
	// segment it is writing, and the next run resumes the meeting.
	go func() { defer m.wg.Done(); <-ctx.Done(); m.StopRecording("shutdown") }()
	go func() { defer m.wg.Done(); m.housekeeping(ctx) }()
	backoff := time.Second
	for ctx.Err() == nil {
		start := m.cfg.Now()
		err := m.cfg.Helper.Watch(ctx, func(p []Proc) { m.observe(ctx, p) })
		if ctx.Err() != nil {
			break
		}
		if errors.Is(err, ErrNoHelper) {
			m.setError(err.Error())
			return
		}
		slog.Warn("meeting: naozhi-audio watch ended", "err", err)
		if m.cfg.Now().Sub(start) > time.Minute {
			backoff = time.Second
		}
		select {
		case <-ctx.Done():
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, time.Minute)
	}
	m.wg.Wait()
}

func (m *Manager) setError(s string) {
	m.mu.Lock()
	m.authErr = s
	m.mu.Unlock()
	m.changed()
}

func (m *Manager) refreshAuth(ctx context.Context) Auth {
	a, err := m.cfg.Helper.Status(ctx)
	errText := ""
	if err != nil {
		errText = err.Error()
	}
	m.setAuth(a, errText)
	return a
}

// setAuth records the grants; their becoming ready closes the "not authorised" notice and
// offers a meeting that was passed over for want of them.
func (m *Manager) setAuth(a Auth, errText string) {
	now := m.cfg.Now()
	m.mu.Lock()
	was := m.auth
	m.auth, m.authAt, m.authErr = a, now, errText
	var offer *App
	if a.Ready() && m.heldForAuth {
		m.heldForAuth = false
		if app := m.det.App(); app != nil && m.rec == nil && m.detected == nil {
			m.det.Undecline()
			offer = app
		}
	}
	m.mu.Unlock()
	if a.Ready() && !was.Ready() {
		m.unnotify("meeting:auth")
	}
	if offer != nil {
		m.offer(*offer, now)
	} else if a != was {
		m.changed()
	}
}

// authPoll is how often, and how long, the grants are re-read after the prompts were shown:
// the helper's answer can come back before macOS has written the user's choice.
const (
	authPollEvery = 3 * time.Second
	authPollFor   = 5 * time.Minute
)

// Authorize shows the system prompts for whatever is still undecided.
func (m *Manager) Authorize(ctx context.Context) (Auth, error) {
	if !m.available() {
		return Auth{}, ErrNoHelper
	}
	a, err := m.cfg.Helper.Request(ctx)
	if err != nil {
		return a, err
	}
	m.setAuth(a, "")
	for end := m.cfg.Now().Add(authPollFor); !a.Ready() && !a.Denied() && m.cfg.Now().Before(end); {
		select {
		case <-ctx.Done():
			return a, nil
		case <-time.After(m.pollEvery()):
		}
		a = m.refreshAuth(ctx)
	}
	return a, nil
}

func (m *Manager) pollEvery() time.Duration {
	return cmp.Or(m.cfg.AuthPollEvery, authPollEvery)
}

// notifyOutcome pushes how a run of the meeting ended. The notice of an
// earlier run (a failure a retry follows, or the done notice of the run a
// retranscribe replaces) is closed first: the inbox keeps one open item per
// source and would otherwise hand back that stale one, pushing nothing.
func (m *Manager) notifyOutcome(id, title, body string) {
	if m.cfg.Notify == nil {
		return
	}
	m.unnotify("meeting:" + id)
	m.cfg.Notify("meeting:"+id, title, body)
}

func (m *Manager) unnotify(key string) {
	if m.cfg.Unnotify != nil {
		m.cfg.Unnotify(key)
	}
}

// Status reports the recorder.
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := Status{Available: m.available(), Auth: m.auth, Processing: m.processing, Error: m.authErr}
	if m.rec != nil {
		r := m.rec.m
		st.Recording = &r
	}
	if m.detected != nil && m.rec == nil {
		d := *m.detected
		st.Detected = &d
	}
	return st
}

// SetChanged sets the status exit (the dashboard's frame), bound once the server exists.
func (m *Manager) SetChanged(fn func(Status)) {
	m.mu.Lock()
	m.cfg.Changed = fn
	m.mu.Unlock()
}

func (m *Manager) changed() {
	m.mu.Lock()
	fn := m.cfg.Changed
	m.mu.Unlock()
	if fn != nil {
		fn(m.Status())
	}
}

func (m *Manager) journal(data map[string]any) {
	if m.cfg.Journal != nil {
		data["type"] = "meeting"
		m.cfg.Journal(data)
	}
}

func (m *Manager) observe(ctx context.Context, procs []Proc) {
	now := m.cfg.Now()
	m.mu.Lock()
	act := m.det.Observe(now, procs)
	app := m.det.App()
	auth, authAt := m.auth, m.authAt
	m.mu.Unlock()
	switch act {
	case ActStart:
		// Something records already (a manual recording, or this program's meeting resumed):
		// nothing to offer, and the meeting is the recording's, so its end ends nothing. A
		// manual recording takes the program in.
		m.mu.Lock()
		r := m.rec
		if r != nil {
			m.det.Decline()
		}
		m.mu.Unlock()
		if r != nil {
			m.mu.Lock()
			in := slices.ContainsFunc(r.tapped, func(b string) bool { a, ok := AppFor(b); return ok && a.Name == app.Name })
			m.mu.Unlock()
			if r.m.Manual && !in {
				select {
				case r.retap <- struct{}{}:
				default:
				}
			}
			return
		}
		// A recording a restart cut across goes on by itself: the user chose to record it.
		if m.resumable(*app, now) {
			m.startRecording(ctx, app, "resume")
			return
		}
		if !auth.Ready() && now.Sub(authAt) > time.Minute {
			auth = m.refreshAuth(ctx)
		}
		if !auth.Ready() {
			m.tellUnauthorised(*app, now)
			m.mu.Lock()
			m.det.Decline()
			m.heldForAuth = true
			m.mu.Unlock()
			return
		}
		m.offer(*app, now)
	case ActStop:
		m.mu.Lock()
		had := m.detected != nil
		m.detected = nil
		m.mu.Unlock()
		m.unnotify("meeting:detected")
		if !m.stopAuto() && had {
			m.changed()
		}
	}
	m.mu.Lock()
	if m.det.App() == nil {
		m.heldForAuth = false
	}
	m.mu.Unlock()
}

// stopAuto ends the recording of the meeting whose program left the microphone; a manual
// recording runs until the user stops it.
func (m *Manager) stopAuto() bool {
	m.mu.Lock()
	r := m.rec
	m.mu.Unlock()
	if r == nil || r.m.Manual {
		return false
	}
	return m.StopRecording("auto")
}

// offer puts the 录音 / 不录 strip up for app's meeting and pushes it once.
func (m *Manager) offer(app App, now time.Time) {
	d := &Detected{App: app.Name, Since: now}
	if m.cfg.Calendar != nil {
		if e, ok := eventAt(m.cfg.Calendar(), now, app); ok {
			d.Title = e.Title
		}
	}
	m.mu.Lock()
	m.detected = d
	m.mu.Unlock()
	m.changed()
	if m.cfg.Notify != nil {
		what := app.Name + " 会议"
		if d.Title != "" {
			what = "「" + d.Title + "」"
		}
		m.cfg.Notify("meeting:detected", "检测到"+what+"，要录音吗？", "在 dashboard 的录音标记里点「录音」开始；不录就不用管。")
	}
}

func (m *Manager) resumable(app App, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, o := range m.orphans {
		if o.App == app.Name && now.Sub(lastActive(o)) < orphanAge {
			return true
		}
	}
	return false
}

// Start records the detected meeting: the user's 录音.
func (m *Manager) Start() (Meeting, error) {
	if !m.available() {
		return Meeting{}, ErrNoHelper
	}
	m.mu.Lock()
	d, rec, ctx, auth := m.detected, m.rec, m.runCtx, m.auth
	app := m.det.App()
	m.mu.Unlock()
	switch {
	case rec != nil:
		return rec.m, ErrRecording
	case d == nil || app == nil || ctx == nil:
		return Meeting{}, ErrNoMeeting
	case !auth.Ready():
		return Meeting{}, ErrNotReady
	}
	return m.startRecording(ctx, app, "user")
}

// StartManual is the user's 手动录音: the microphone, and whatever meeting program or browser
// plays sound (what a meeting's recording takes in), until the user stops it. A meeting the
// detector offers is recorded as part of it.
func (m *Manager) StartManual() (Meeting, error) {
	if !m.available() {
		return Meeting{}, ErrNoHelper
	}
	m.mu.Lock()
	rec, ctx, auth := m.rec, m.runCtx, m.auth
	m.mu.Unlock()
	switch {
	case rec != nil:
		return rec.m, ErrRecording
	case ctx == nil:
		return Meeting{}, errNotRunning
	case !auth.Ready():
		return Meeting{}, ErrNotReady
	}
	return m.startRecording(ctx, nil, "user")
}

// resumeManual goes on with a manual recording the last run of the gateway was making when it
// stopped (an upgrade, a restart): nobody stopped it. One left longer than orphanAge is
// processed as ended by sweepOrphans.
func (m *Manager) resumeManual(ctx context.Context) {
	now := m.cfg.Now()
	m.mu.Lock()
	found := false
	for _, o := range m.orphans {
		if o.Manual && now.Sub(lastActive(o)) < orphanAge {
			found = true
			break
		}
	}
	m.mu.Unlock()
	if found {
		m.startRecording(ctx, nil, "resume")
	}
}

// manualBundles is what a manual recording taps: every meeting program and browser, as their
// meetings are recorded.
func manualBundles() []string {
	var out []string
	for _, a := range Apps {
		out = append(out, a.Bundles...)
	}
	return out
}

// Dismiss is the user's 不录: the detected meeting is left alone until its program leaves the
// microphone.
func (m *Manager) Dismiss() {
	m.mu.Lock()
	m.det.Decline()
	m.heldForAuth = false
	had := m.detected != nil
	m.detected = nil
	m.mu.Unlock()
	m.unnotify("meeting:detected")
	if had {
		m.changed()
	}
}

// tellUnauthorised pushes, once a day, that a meeting was not recorded for want of the grants:
// recording without them would bring the system prompts up in the middle of the meeting.
func (m *Manager) tellUnauthorised(app App, now time.Time) {
	day := now.Format("2006-01-02")
	m.mu.Lock()
	told := m.unauthorisedTold == day
	m.unauthorisedTold = day
	m.mu.Unlock()
	if told || m.cfg.Notify == nil {
		return
	}
	m.cfg.Notify("meeting:auth", "检测到 "+app.Name+" 会议，但还没有录音授权",
		"在 dashboard 的 设置 → 会议录音 里授权「麦克风」和「屏幕与系统录音」。授权后，正在开的这场和以后的会议开始时，录音标记会提示「录音」，点了才录；也可以随时手动录音。")
}

// startRecording records app's meeting, or a manual recording when app is nil. It returns the
// meeting it started, or the one already recording. A caller must not look at m.rec for it
// instead: a recorder that fails at once may be gone from there already, its reason kept in the
// meeting.
func (m *Manager) startRecording(ctx context.Context, app *App, by string) (Meeting, error) {
	now := m.cfg.Now()
	manual := app == nil
	m.mu.Lock()
	if m.rec != nil {
		mt := m.rec.m
		m.mu.Unlock()
		return mt, nil
	}
	// A recording the last run of the gateway left behind continues when the same program is
	// still (or again) in a meeting, or, a manual one, when the user starts again.
	var mt Meeting
	resumed := false
	for i, o := range m.orphans {
		if o.Manual == manual && (manual || o.App == app.Name) && now.Sub(lastActive(o)) < orphanAge {
			mt, resumed = o, true
			m.orphans = append(m.orphans[:i], m.orphans[i+1:]...)
			break
		}
	}
	m.mu.Unlock()
	if !resumed {
		if manual {
			mt = Meeting{Manual: true, Started: now, State: StateRecording,
				Title: fmt.Sprintf("%s %s", ManualTitle, now.Local().Format("15:04"))}
		} else {
			mt = Meeting{App: app.Name, Bundles: app.Bundles, Started: now, State: StateRecording,
				Title: fmt.Sprintf("%s 会议 %s", app.Name, now.Local().Format("15:04"))}
		}
		if m.cfg.Calendar != nil {
			// A manual recording takes the event under way in any program (or none: a meeting
			// in the room).
			var in App
			if app != nil {
				in = *app
			}
			if e, ok := eventAt(m.cfg.Calendar(), now, in); ok {
				mt.Title, mt.Attendees = e.Title, e.Attendees
			}
		}
		var err error
		if mt, err = m.store.Create(mt); err != nil {
			slog.Error("meeting: create", "err", err)
			return Meeting{}, errors.New("录音没能开始")
		}
	} else if x, err := m.store.Update(mt.ID, m.store.recount); err != nil {
		slog.Warn("meeting: recount", "meeting", mt.ID, "err", err)
	} else {
		mt = x
	}
	r := &recording{m: mt, stop: make(chan struct{}), stopped: make(chan struct{}), retap: make(chan struct{}, 1)}
	m.mu.Lock()
	if m.rec != nil {
		// Another start came first while the lock was released: this one is that recording.
		other := m.rec.m
		if resumed {
			m.orphans = append(m.orphans, mt)
		}
		m.mu.Unlock()
		if !resumed {
			if err := os.RemoveAll(m.store.Dir(mt.ID)); err != nil {
				slog.Warn("meeting: discard", "meeting", mt.ID, "err", err)
			}
		}
		return other, nil
	}
	if manual {
		// The meeting the detector follows, offered or not, is this recording's now: its end
		// must not end it, nor be offered again.
		m.det.Decline()
		m.heldForAuth = false
	}
	m.rec = r
	m.detected = nil
	m.mu.Unlock()
	m.unnotify("meeting:detected")
	m.journal(map[string]any{"meeting": mt.ID, "step": "record_start", "summary": "开始录音：" + mt.Title, "app": mt.App, "manual": manual, "by": by, "resumed": resumed})
	m.changed()
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.record(ctx, r)
	}()
	return mt, nil
}

func lastActive(mt Meeting) time.Time {
	if mt.LastSegment.After(mt.Started) {
		return mt.LastSegment
	}
	return mt.Started
}

// record runs naozhi-audio until the recording is stopped, restarting it when the microphone
// changes or the helper dies; each restart continues the segment numbering.
func (m *Manager) record(ctx context.Context, r *recording) {
	defer close(r.stopped)
	dir := filepath.Join(m.store.Dir(r.m.ID), "audio")
	restarts := 0
	var lastErr string
	// noProcess is since when the helper found no audio process of the meeting program.
	var noProcess time.Time
	for {
		next := nextIndex(m.store, r.m.ID)
		before := next
		m.mu.Lock()
		r.partStart = m.cfg.Now()
		m.mu.Unlock()
		bundles, optional := r.m.Bundles, false
		if r.m.Manual {
			bundles, optional = manualBundles(), true
		}
		partStop, endPart, retapped := partStopper(r)
		ev, err := m.cfg.Helper.Record(ctx, dir, bundles, optional, next, partStop, func(ev Event) { m.onEvent(r, ev) })
		endPart()
		select {
		case <-r.stop:
			m.finishRecording(r, "")
			return
		default:
		}
		if ctx.Err() != nil {
			m.mu.Lock()
			r.by = cmp.Or(r.by, "shutdown")
			m.mu.Unlock()
			m.finishRecording(r, "")
			return
		}
		switch {
		case err != nil:
			lastErr = err.Error()
		case ev.ExitCode == ExitInputChanged || retapped():
			lastErr = ""
		case ev.ExitCode == exitNoProcess && r.m.Manual:
			lastErr = errOldHelper.Error()
		case ev.Event == "error":
			lastErr = ev.Error
		default:
			lastErr = fmt.Sprintf("naozhi-audio exited %d", ev.ExitCode)
		}
		// A meeting program without an audio process has left the microphone as far as the helper
		// can tell, maybe only for a moment (it reconnects, or switches devices): whether the
		// meeting is over is the detector's to say.
		waiting := err == nil && ev.ExitCode == exitNoProcess && !r.m.Manual
		first := noProcess.IsZero()
		switch {
		case waiting:
			if first {
				noProcess = m.cfg.Now()
			}
		case nextIndex(m.store, r.m.ID) > before || ev.ExitCode == ExitInputChanged || retapped():
			restarts, noProcess = 0, time.Time{}
		default:
			restarts++
			noProcess = time.Time{}
		}
		// An old helper refusing a manual recording would only refuse it again.
		oldHelper := r.m.Manual && ev.ExitCode == exitNoProcess
		if restarts > maxRestarts || ev.ExitCode == 77 || oldHelper || errors.Is(err, ErrNoHelper) ||
			waiting && m.cfg.Now().Sub(noProcess) > maxNoProcess {
			m.finishRecording(r, lastErr)
			return
		}
		if !waiting || first {
			m.store.Update(r.m.ID, func(mt *Meeting) { mt.Parts++ })
			slog.Info("meeting: recorder restarting", "meeting", r.m.ID, "exit", ev.ExitCode, "err", lastErr)
		}
		select {
		case <-r.stop:
			m.finishRecording(r, "")
			return
		case <-time.After(time.Second):
		}
	}
}

// exitNoProcess is naozhi-audio record's exit code when no process matches the bundles.
const exitNoProcess = 66

// partStopper is the stop channel of one helper part: closed by the recording's stop or by a
// retap. end is called once the part is over; retapped then reports whether a retap ended it.
func partStopper(r *recording) (stop <-chan struct{}, end func(), retapped func() bool) {
	c, done := make(chan struct{}), make(chan struct{})
	var by atomic.Bool
	go func() {
		select {
		case <-r.stop:
		case <-r.retap:
			by.Store(true)
		case <-done:
			return
		}
		close(c)
	}()
	return c, func() { close(done) }, by.Load
}

func nextIndex(s *Store, id string) int {
	n := 0
	for _, track := range []string{"mic", "remote"} {
		for _, p := range s.segments(id, track) {
			var i int
			if _, err := fmt.Sscanf(filepath.Base(p), "%06d.wav", &i); err == nil && i > n {
				n = i
			}
		}
	}
	return n + 1
}

func (m *Manager) onEvent(r *recording, ev Event) {
	if ev.Event == "started" {
		var tapped []string
		for _, p := range ev.Procs {
			tapped = append(tapped, p.Bundle)
		}
		m.mu.Lock()
		r.tapped = tapped
		m.mu.Unlock()
		return
	}
	if ev.Event != "segment" {
		return
	}
	heard := ev.Remote != nil && ev.Remote.Peak > silentPeak
	micOn := ev.Mic != nil && ev.Mic.Peak > silentPeak
	now := m.cfg.Now()
	mt, err := m.store.Update(r.m.ID, func(mt *Meeting) {
		mt.QuietSoFar = !heard && (mt.Segments == 0 || mt.QuietSoFar)
		mt.MicQuietSoFar = !micOn && (mt.Segments == 0 || mt.MicQuietSoFar)
		mt.addGap(now.Add(-time.Duration(ev.Seconds * float64(time.Second))))
		mt.Segments++
		mt.Seconds += ev.Seconds
		mt.LastSegment = now
	})
	if err != nil {
		return
	}
	m.mu.Lock()
	r.m = mt
	m.mu.Unlock()
	m.changed()
}

// PauseMine pauses (or resumes) the user's own track of the recording: what the microphone
// takes meanwhile is silenced before recognition (a muted meeting still reaches the microphone,
// and an aside is not for the transcript). The far end records on.
func (m *Manager) PauseMine(pause bool) (Meeting, error) {
	m.mu.Lock()
	r := m.rec
	var start time.Time
	if r != nil {
		start = r.partStart
		if r.m.LastSegment.After(start) {
			start = r.m.LastSegment
		}
	}
	m.mu.Unlock()
	if r == nil {
		return Meeting{}, errors.New("没有在录音")
	}
	now := m.cfg.Now()
	mt, err := m.store.Update(r.m.ID, func(mt *Meeting) {
		at := mt.Seconds + now.Sub(start).Seconds()
		open := len(mt.MinePaused) > 0 && mt.MinePaused[len(mt.MinePaused)-1].End == 0
		switch {
		case pause && !open:
			mt.MinePaused = append(mt.MinePaused, Span{Start: max(at-0.5, 0)})
		case !pause && open:
			mt.MinePaused[len(mt.MinePaused)-1].End = at + 0.5
		}
	})
	if err != nil {
		return Meeting{}, err
	}
	m.mu.Lock()
	if m.rec == r {
		r.m = mt
	}
	m.mu.Unlock()
	m.journal(map[string]any{"meeting": mt.ID, "step": map[bool]string{true: "mine_paused", false: "mine_resumed"}[pause],
		"summary": map[bool]string{true: "暂停了你的声音：", false: "恢复了你的声音："}[pause] + mt.Title})
	m.changed()
	return mt, nil
}

// StopRecording ends the current recording (by "user", "auto" or "shutdown"). A user's stop
// holds until the program leaves the microphone: the same meeting is not picked up again.
func (m *Manager) StopRecording(by string) bool {
	m.mu.Lock()
	r := m.rec
	if r == nil {
		m.mu.Unlock()
		return false
	}
	if by == "user" {
		m.det.Decline()
	}
	if r.by == "" {
		r.by = by
		close(r.stop)
	}
	m.mu.Unlock()
	<-r.stopped
	return true
}

func (m *Manager) finishRecording(r *recording, errMsg string) {
	now := m.cfg.Now()
	m.mu.Lock()
	by := cmp.Or(r.by, "error")
	if m.rec == r {
		m.rec = nil
	}
	shutdown := by == "shutdown"
	m.mu.Unlock()
	mt, err := m.store.Update(r.m.ID, func(mt *Meeting) {
		if shutdown {
			// Left in StateRecording: the next run resumes or processes it.
			return
		}
		mt.Ended, mt.StopBy = now, by
		none := mt.Segments == 0
		if mt.Manual && by == "user" && !none {
			// One the user stops was to run until then; a meeting's end is only noticed a while
			// after its program left.
			mt.addGap(now)
		}
		mt.Silent, mt.MicSilent = none || mt.QuietSoFar, none || mt.MicQuietSoFar
		mt.QuietSoFar, mt.MicQuietSoFar = false, false
		if errMsg != "" && !none {
			mt.RecordError = "录音中途断了：" + errMsg
		}
		mt.State, mt.Error = StateProcessing, mt.RecordError
		if none {
			mt.State = StateFailed
			mt.Error = cmp.Or(errMsg, "没有录到任何音频")
		}
	})
	if err != nil {
		slog.Error("meeting: finish", "meeting", r.m.ID, "err", err)
	}
	if !shutdown {
		m.journal(map[string]any{"meeting": mt.ID, "step": "record_stop", "summary": "录音结束：" + mt.Title,
			"by": by, "seconds": math.Round(mt.Seconds), "error": errMsg})
		if mt.State == StateProcessing {
			m.enqueue(mt.ID)
		}
	}
	m.changed()
}

// enqueue hands a meeting to processLoop, which runs process once for each time it is queued;
// false when the queue is full.
func (m *Manager) enqueue(id string) bool {
	select {
	case m.queue <- id:
		return true
	default:
		slog.Warn("meeting: processing queue full", "meeting", id)
		return false
	}
}

// requeue enqueues a meeting the caller moved to StateProcessing; with the queue full the
// meeting is failed, so that it can be retried.
func (m *Manager) requeue(id string) error {
	if m.enqueue(id) {
		return nil
	}
	full := errors.New("等待处理的会议太多，请稍后重试")
	if _, err := m.store.Update(id, func(mt *Meeting) { mt.State, mt.Error = StateFailed, full.Error() }); err != nil {
		return errors.Join(full, err)
	}
	return full
}

// Retry processes a failed meeting again. One already being processed is left to that run.
func (m *Manager) Retry(id string) error {
	retried := false
	mt, err := m.store.Update(id, func(mt *Meeting) {
		if mt.State == StateFailed && !mt.AudioDeleted && mt.Segments > 0 {
			mt.State, mt.Error = StateProcessing, mt.RecordError
			retried = true
		}
	})
	if err != nil {
		return err
	}
	if mt.State != StateProcessing {
		return errors.New("只有失败且音频还在的会议可以重试")
	}
	if !retried {
		return nil
	}
	return m.requeue(id)
}

// Retranscribe recognises a finished meeting again in language (one of Languages) and writes a
// new summary; the audio must still be there.
func (m *Manager) Retranscribe(ctx context.Context, id, language string) error {
	if !slices.Contains(Languages, language) {
		return errors.New("不支持的识别语言")
	}
	m.retranscribing.Lock()
	defer m.retranscribing.Unlock()
	mt, err := m.store.Get(id)
	if err != nil {
		return err
	}
	// The stored state, not m.processing, says whether the meeting is being
	// processed: it stays StateProcessing from enqueue until process writes
	// StateDone, after which the loop only sends the done notice before it
	// clears m.processing. The queue is serial, so a retranscribe enqueued in
	// that tail runs after it.
	m.mu.Lock()
	recording := m.rec != nil && m.rec.m.ID == id
	m.mu.Unlock()
	refuse := func(mt Meeting) error {
		if recording || mt.State == StateRecording || mt.State == StateProcessing {
			return errors.New("会议正在录音或处理中")
		}
		if mt.AudioDeleted {
			return errors.New("音频已删除")
		}
		return nil
	}
	if err := refuse(mt); err != nil {
		return err
	}
	adir := filepath.Join(m.store.Dir(id), "audio")
	for _, track := range []string{"mic", "remote"} {
		wav, m4a := filepath.Join(adir, track+".wav"), filepath.Join(adir, track+".m4a")
		if _, err := os.Stat(wav); err == nil || len(m.store.segments(id, track)) > 0 {
			continue
		}
		if _, err := os.Stat(m4a); err != nil {
			return errors.New("没有可识别的音频")
		}
		// The bound joinTracks holds the segments to.
		if err := m.decode(ctx, m4a, wav, mt.Seconds*0.9-1); err != nil {
			return err
		}
	}
	// Decoding takes a while: another call may have queued the meeting meanwhile.
	var refused error
	if _, err := m.store.Update(id, func(x *Meeting) {
		if refused = refuse(*x); refused != nil {
			return
		}
		os.Remove(filepath.Join(m.store.Dir(id), "transcript.json"))
		x.Language, x.State, x.Stage, x.Error = language, StateProcessing, "", x.RecordError
	}); err != nil {
		return err
	}
	if refused != nil {
		return refused
	}
	m.journal(map[string]any{"meeting": id, "step": "retranscribe", "summary": "重新识别：" + mt.Title, "language": language})
	err = m.requeue(id)
	m.changed()
	return err
}

// decode turns an AAC copy back into wav, which must come to at least secs seconds. wav
// appears only once it is whole: a decode cut short (disk full, request gone) and left under
// that name would be recognised, then encoded over the intact AAC copy.
func (m *Manager) decode(ctx context.Context, m4a, wav string, secs float64) error {
	part := strings.TrimSuffix(wav, ".wav") + ".part.wav"
	defer os.Remove(part)
	if err := m.cfg.Helper.Encode(ctx, m4a, part); err != nil {
		return err
	}
	got, err := WAVSeconds(part)
	if err != nil {
		return err
	}
	if got < secs {
		return fmt.Errorf("%s 解码后只有 %.0f 秒，应有 %.0f 秒", filepath.Base(m4a), got, secs)
	}
	return os.Rename(part, wav)
}

// housekeeping processes orphans nobody resumed and deletes expired audio.
func (m *Manager) housekeeping(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	var swept time.Time
	for {
		m.sweepOrphans()
		// It reads every meeting ever kept, for audio that expires in days.
		if now := m.cfg.Now(); now.Sub(swept) >= time.Hour {
			m.sweepAudio()
			swept = now
		}
		m.mu.Lock()
		stale := m.cfg.Now().Sub(m.authAt) > authEvery
		m.mu.Unlock()
		if stale {
			m.refreshAuth(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (m *Manager) sweepOrphans() {
	now := m.cfg.Now()
	m.mu.Lock()
	var due []Meeting
	keep := m.orphans[:0]
	for _, o := range m.orphans {
		if now.Sub(lastActive(o)) >= orphanAge {
			due = append(due, o)
		} else {
			keep = append(keep, o)
		}
	}
	m.orphans = keep
	m.mu.Unlock()
	for _, o := range due {
		mt, err := m.store.Update(o.ID, func(mt *Meeting) {
			mt.Ended, mt.StopBy = lastActive(o), "restart"
			mt.State = StateProcessing
			m.store.recount(mt)
			if mt.Segments == 0 {
				mt.State, mt.Error = StateFailed, "没有录到任何音频"
			}
		})
		if err == nil && mt.State == StateProcessing {
			m.enqueue(mt.ID)
		}
	}
}

func (m *Manager) sweepAudio() {
	now := m.cfg.Now()
	for _, mt := range m.store.List() {
		if mt.State == StateRecording || mt.State == StateProcessing {
			continue
		}
		if mt.KeepAudio || mt.AudioDeleted || mt.AudioExpires.IsZero() || now.Before(mt.AudioExpires) {
			continue
		}
		if err := m.DeleteAudio(mt.ID); err != nil {
			slog.Warn("meeting: delete expired audio", "meeting", mt.ID, "err", err)
		}
	}
}

// DeleteAudio removes a meeting's audio now; transcript and summary stay.
func (m *Manager) DeleteAudio(id string) error {
	if !ValidID(id) {
		return os.ErrNotExist
	}
	m.mu.Lock()
	busy := (m.rec != nil && m.rec.m.ID == id) || m.processing == id
	m.mu.Unlock()
	if busy {
		return errors.New("会议正在录音或处理中")
	}
	// A meeting waiting in the queue is not m.processing yet, only stored as StateProcessing, and
	// may have no transcript but the one its audio is to give. Removed under the store's lock, so
	// that Retranscribe or Retry cannot queue it in between.
	var refused error
	_, err := m.store.Update(id, func(mt *Meeting) {
		if mt.State == StateRecording || mt.State == StateProcessing {
			refused = errors.New("会议正在录音或处理中")
			return
		}
		if refused = os.RemoveAll(filepath.Join(m.store.Dir(id), "audio")); refused == nil {
			mt.AudioDeleted = true
		}
	})
	if refused != nil {
		return refused
	}
	if err == nil {
		m.journal(map[string]any{"meeting": id, "step": "audio_deleted", "summary": "删除了会议音频"})
	}
	return err
}

// KeepAudio sets whether the audio outlives the 30 days.
func (m *Manager) KeepAudio(id string, keep bool) (Meeting, error) {
	if !ValidID(id) {
		return Meeting{}, os.ErrNotExist
	}
	return m.store.Update(id, func(mt *Meeting) { mt.KeepAudio = keep })
}

func (m *Manager) processLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case id := <-m.queue:
			m.mu.Lock()
			m.processing = id
			m.mu.Unlock()
			m.changed()
			err := m.process(ctx, id)
			m.mu.Lock()
			m.processing = ""
			m.mu.Unlock()
			if err != nil && ctx.Err() == nil {
				slog.Warn("meeting: processing failed", "meeting", id, "err", err)
				mt, _ := m.store.Update(id, func(mt *Meeting) {
					mt.State, mt.Error = StateFailed, err.Error()
					if mt.AudioExpires.IsZero() {
						mt.AudioExpires = m.cfg.Now().Add(AudioRetention)
					}
				})
				m.journal(map[string]any{"meeting": id, "step": "failed", "summary": "会议纪要没有做成：" + err.Error()})
				m.notifyOutcome(id, "会议「"+mt.Title+"」的纪要没有做成", err.Error())
			}
			m.changed()
		}
	}
}

func (m *Manager) stage(id, stage string) {
	m.store.Update(id, func(mt *Meeting) { mt.Stage = stage })
	m.changed()
}

// process turns a recorded meeting into transcript.json / .md, summary.md, promises and a push.
// Each step's output is kept, so a retry after a failure starts where it stopped.
func (m *Manager) process(ctx context.Context, id string) error {
	mt, err := m.store.Get(id)
	if err != nil {
		return err
	}
	dir := m.store.Dir(id)
	lines, err := m.transcribe(ctx, mt)
	if err != nil {
		return err
	}
	mt, _ = m.store.Get(id)
	if m.cfg.Summarize == nil {
		return errors.New("没有纪要会话")
	}
	m.stage(id, "summarizing")
	md, todos, err := m.summarize(ctx, mt, lines)
	if err != nil {
		return fmt.Errorf("纪要：%w", err)
	}
	if err := writeFile(filepath.Join(dir, "summary.md"), []byte(md+"\n")); err != nil {
		return err
	}
	now := m.cfg.Now()
	// A re-recognised meeting keeps the promises its earlier summary made, each under the
	// line it was registered under: found by the ID the summary gives (Same), or by the same
	// words. Each is one to-do's only.
	made := registered(mt.Todos)
	earlier := func(t Todo) (Todo, bool) {
		i := slices.IndexFunc(made, func(w Todo) bool { return w.Promise == t.Same })
		if i < 0 {
			i = slices.IndexFunc(made, func(w Todo) bool { return w.Text == t.Text })
		}
		if i < 0 {
			return Todo{}, false
		}
		was := made[i]
		made = slices.Delete(made, i, i+1)
		return was, true
	}
	// The lines as they stand now: one that ended while the summary was written is none.
	open := map[string]bool{}
	for _, f := range m.fronts() {
		open[f.ID] = true
	}
	for i := range todos {
		t := &todos[i]
		// The summary's word for a line is the model's reading of what others said: only a
		// line in progress counts, and only for the user's own to-dos; anything else is as
		// if it had named none.
		if !t.Mine || !open[t.Front] {
			t.Front = ""
		}
		if !t.Mine || m.cfg.Promise == nil {
			t.Same = ""
			continue
		}
		was, ok := earlier(*t)
		t.Same = ""
		if ok {
			t.Promise, t.Front = was.Promise, was.Front
			continue
		}
		pid, err := m.cfg.Promise(fmt.Sprintf("%s（会议「%s」）", t.Text, mt.Title), dueOf(t.Due, now), t.Front)
		if err != nil {
			slog.Warn("meeting: promise", "meeting", id, "err", err)
			continue
		}
		t.Promise = pid
	}
	m.compressAudio(ctx, mt)
	mt, err = m.store.Update(id, func(mt *Meeting) {
		// The ones this summary does not name are the user's still: kept, for the next
		// re-recognition to know they are registered.
		mt.Todos, mt.State, mt.Stage, mt.Error = append(slices.Clone(todos), made...), StateDone, "", mt.RecordError
		mt.AudioExpires = now.Add(AudioRetention)
	})
	if err != nil {
		return err
	}
	mine := 0
	for _, t := range todos {
		if t.Mine {
			mine++
		}
	}
	m.journal(map[string]any{"meeting": id, "step": "summary", "summary": "会议纪要：" + mt.Title, "todos": len(todos), "mine": mine})
	if m.cfg.Notify != nil {
		body := fmt.Sprintf("时长 %s，%d 条待办", Clock(mt.Seconds), len(todos))
		if mine > 0 {
			body += fmt.Sprintf("（你的 %d 条已放进任务）", mine)
		}
		if mt.Silent && !mt.Manual {
			body += "。对方那一轨全是静音：检查「屏幕与系统录音」授权"
		}
		if mt.RecordError != "" {
			body += "。" + mt.RecordError
		}
		if g := mt.gapText(); g != "" {
			body += "。" + g
		}
		m.notifyOutcome(id, "会议「"+mt.Title+"」的纪要好了", body)
	}
	return nil
}

func (m *Manager) transcribe(ctx context.Context, mt Meeting) ([]Line, error) {
	dir := m.store.Dir(mt.ID)
	tpath := filepath.Join(dir, "transcript.json")
	if b, err := os.ReadFile(tpath); err == nil {
		var t struct {
			Lines []Line `json:"lines"`
		}
		if json.Unmarshal(b, &t) == nil {
			return t.Lines, nil
		}
	}
	if m.cfg.Recognizer == nil {
		return nil, errors.New("没有识别引擎")
	}
	if mt.AudioDeleted {
		return nil, errors.New("音频已删除")
	}
	m.stage(mt.ID, "transcribing")
	mic, remote, err := m.joinTracks(mt.ID)
	if err != nil {
		return nil, fmt.Errorf("拼接音频：%w", err)
	}
	hints := Hints{Title: mt.Title, Attendees: mt.Attendees, Language: mt.Language}
	// Only the user's own list: terms pulled from workspace documents made the 11-20 real
	// meeting no better and garbled one phrase ("DMAS 2.0" → "边卖少点零"); they go to the
	// summary's correction step instead (Clues.Terms).
	hints.Terms = Glossary(m.cfg.Root, nil, maxTerms, m.cfg.Now())
	mine, err := m.cfg.Recognizer.Transcribe(ctx, mic, hints)
	if err != nil {
		return nil, fmt.Errorf("识别（你）：%w", err)
	}
	var theirs []Segment
	var turns []Turn
	// Silent only spares a needless run. A language is there when the user asked for the meeting to
	// be recognised again: something is missing, so the far end is listened to whatever was judged.
	if !mt.Silent || mt.Language != "" {
		if theirs, err = m.cfg.Recognizer.Transcribe(ctx, remote, hints); err != nil {
			return nil, fmt.Errorf("识别（对方）：%w", err)
		}
		if m.cfg.Diarizer != nil && len(theirs) > 0 {
			m.stage(mt.ID, "diarizing")
			if turns, err = m.cfg.Diarizer.Diarize(ctx, remote); err != nil {
				// Speakers are a refinement: the far end stays one "对方".
				slog.Warn("meeting: diarize", "meeting", mt.ID, "err", err)
				turns = nil
			}
		}
	}
	lines, speakers := Merge(mine, theirs, turns)
	b, _ := json.MarshalIndent(map[string]any{"engine": m.cfg.Recognizer.Name(), "lines": lines}, "", "  ")
	if err := writeFile(tpath, b); err != nil {
		return nil, err
	}
	mt, _ = m.store.Update(mt.ID, func(x *Meeting) {
		x.Speakers, x.Engine = speakers, m.cfg.Recognizer.Name()
		x.Silent = x.Silent && len(theirs) == 0
	})
	if err := writeFile(filepath.Join(dir, "transcript.md"), []byte(TranscriptMarkdown(mt, lines))); err != nil {
		return nil, err
	}
	m.journal(map[string]any{"meeting": mt.ID, "step": "transcript", "summary": "文字稿：" + mt.Title, "lines": len(lines), "speakers": speakers, "engine": m.cfg.Recognizer.Name()})
	return lines, nil
}

// joinTracks writes audio/mic.wav and audio/remote.wav. A segment one track lacks (the helper
// died between the two closes) becomes silence the length of the other, so the tracks stay
// aligned.
func (m *Manager) joinTracks(id string) (string, string, error) {
	adir := filepath.Join(m.store.Dir(id), "audio")
	mic, remote := filepath.Join(adir, "mic.wav"), filepath.Join(adir, "remote.wav")
	idx := map[string]map[string]string{"mic": {}, "remote": {}}
	var names []string
	seen := map[string]bool{}
	for _, track := range []string{"mic", "remote"} {
		for _, p := range m.store.segments(id, track) {
			b := filepath.Base(p)
			idx[track][b] = p
			if !seen[b] {
				seen[b] = true
				names = append(names, b)
			}
		}
	}
	if len(names) == 0 {
		// Decoded back from the AAC copies for a re-recognition.
		if _, err := os.Stat(mic); err == nil {
			if _, err := os.Stat(remote); err == nil {
				return mic, remote, nil
			}
		}
		return "", "", errors.New("没有音频片段")
	}
	slices.Sort(names)
	for _, track := range []string{"mic", "remote"} {
		other := map[string]string{"mic": "remote", "remote": "mic"}[track]
		var srcs []string
		var pads []float64
		for _, n := range names {
			p, ok := idx[track][n]
			if !ok {
				p = filepath.Join(adir, track, n) // missing: padded below
			}
			srcs = append(srcs, p)
			pad, _ := WAVSeconds(idx[other][n])
			pads = append(pads, pad)
		}
		dst := map[string]string{"mic": mic, "remote": remote}[track]
		secs, err := ConcatWAV(dst, srcs, pads)
		if err != nil {
			return "", "", err
		}
		mt, err := m.store.Get(id)
		if err != nil {
			return "", "", err
		}
		// The segments go once the summary is written, so audio that did not join whole must
		// fail here, with the segments still there.
		if secs < mt.Seconds*0.9-1 {
			return "", "", fmt.Errorf("%s 轨拼接后只有 %.0f 秒，录了 %.0f 秒", track, secs, mt.Seconds)
		}
		if track == "mic" && len(mt.MinePaused) > 0 {
			if err := SilenceWAV(dst, mt.MinePaused); err != nil {
				return "", "", err
			}
		}
	}
	return mic, remote, nil
}

// fronts is the user's lines of work in progress, none when no ledger is wired.
func (m *Manager) fronts() []Front {
	if m.cfg.Fronts == nil {
		return nil
	}
	return m.cfg.Fronts()
}

func (m *Manager) summarize(ctx context.Context, mt Meeting, lines []Line) (string, []Todo, error) {
	if len(lines) == 0 {
		return fmt.Sprintf("# %s\n\n没有识别出语音。", mt.Title), nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, summaryTimeout)
	defer cancel()
	var clues Clues
	if m.cfg.Clues != nil {
		clues = m.cfg.Clues()
		clues.Terms = Glossary(m.cfg.Root, matchWorkspaces(clues.Workspaces, mt), maxTerms, m.cfg.Now())
	}
	reply, err := m.cfg.Summarize(ctx, SummaryKeyPrefix+mt.ID, m.store.Dir(mt.ID), summaryPrompt(mt, transcriptText(lines), clues, m.fronts(), m.cfg.Now()))
	if err != nil {
		return "", nil, err
	}
	md, todos := parseSummary(reply)
	if !strings.HasPrefix(md, "# ") {
		md = "# " + mt.Title + " · 纪要\n\n" + md
	}
	return md, todos, nil
}

// compressAudio replaces the WAV segments with one AAC file per track (about a seventh of the
// size) for the 30 days the audio is kept. On failure the WAVs stay, and so does an earlier
// AAC copy.
func (m *Manager) compressAudio(ctx context.Context, mt Meeting) {
	adir := filepath.Join(m.store.Dir(mt.ID), "audio")
	for _, track := range []string{"mic", "remote"} {
		wav := filepath.Join(adir, track+".wav")
		if _, err := os.Stat(wav); err != nil {
			continue
		}
		if err := m.encode(ctx, wav, filepath.Join(adir, track+".m4a")); err != nil {
			slog.Warn("meeting: encode", "meeting", mt.ID, "track", track, "err", err)
			return
		}
	}
	for _, track := range []string{"mic", "remote"} {
		os.RemoveAll(filepath.Join(adir, track))
		os.Remove(filepath.Join(adir, track+".wav"))
	}
}

// encode writes the AAC copy of wav to m4a once the copy is known to be whole. The helper also
// exits 0 when the disk filled up as it closed the file, which then does not open, so the copy
// is decoded back before it counts.
func (m *Manager) encode(ctx context.Context, wav, m4a string) error {
	secs, err := WAVSeconds(wav)
	if err != nil {
		return err
	}
	base := strings.TrimSuffix(m4a, ".m4a")
	part, check := base+".part.m4a", base+".check.wav"
	defer os.Remove(part)
	defer os.Remove(check)
	if err := m.cfg.Helper.Encode(ctx, wav, part); err != nil {
		return err
	}
	if err := m.decode(ctx, part, check, secs-1); err != nil {
		return err
	}
	return os.Rename(part, m4a)
}

// Stop waits for the background work Run started; Run's ctx must be cancelled first.
func (m *Manager) Stop() {
	if m == nil {
		return
	}
	m.StopRecording("shutdown")
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
}
