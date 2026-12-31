package selfupdate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// runHarness drives Checker.Run against a fake wall clock. Run's poll timer
// still runs on real (monotonic) time, shortened to a few milliseconds, which
// is exactly the split a sleeping Mac produces: the wall clock jumps while the
// monotonic clock stood still.
type runHarness struct {
	t *testing.T

	mu       sync.Mutex
	now      time.Time
	nowCalls int
	checks   int
	// mark is nowCalls when the last lookup ran; Run reads the clock twice
	// more (schedule the next check, compute the next wait) once it is done
	// with that check, which is how waitChecks knows the schedule is set.
	mark int
	fail bool
	// tag is the release the lookup answers, the running version if empty.
	tag string
	// during is the saved schedule as each lookup found it: what a process
	// killed mid-check leaves behind.
	during [][]byte

	// stop ends Run and waits for it, as a process exit would.
	stop func()
}

var harnessStart = time.Date(2026, 11, 12, 23, 8, 0, 0, time.UTC)

func newRunHarness(t *testing.T, cfg CheckerConfig) (*runHarness, *Checker) {
	t.Helper()
	return newRunHarnessAt(t, cfg, harnessStart)
}

func newRunHarnessAt(t *testing.T, cfg CheckerConfig, start time.Time) (*runHarness, *Checker) {
	t.Helper()
	h := &runHarness{t: t, now: start}
	withStubbedLatest(t, func(context.Context) (*Release, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.checks++
		h.mark = h.nowCalls
		if cfg.StatePath != "" {
			data, _ := os.ReadFile(cfg.StatePath)
			h.during = append(h.during, data)
		}
		if h.fail {
			return nil, errors.New("lookup github.com: no such host")
		}
		if h.tag != "" {
			return &Release{Tag: h.tag}, nil
		}
		return &Release{Tag: cfg.CurrentVersion}, nil
	})
	c := NewChecker(cfg)
	c.now = h.clock
	c.pollEvery = 2 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	var once sync.Once
	h.stop = func() {
		once.Do(func() {
			cancel()
			<-done
		})
	}
	t.Cleanup(h.stop)
	// Run reads the clock to set the first check and again to wait for it;
	// advancing before that would move the first check along with the clock.
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.mu.Lock()
		started := h.nowCalls >= 2
		h.mu.Unlock()
		if started {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Run never read the clock")
		}
		time.Sleep(time.Millisecond)
	}
	return h, c
}

func (h *runHarness) clock() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.nowCalls++
	return h.now
}

func (h *runHarness) advance(d time.Duration) {
	h.mu.Lock()
	h.now = h.now.Add(d)
	h.mu.Unlock()
}

func (h *runHarness) setFail(fail bool) {
	h.mu.Lock()
	h.fail = fail
	h.mu.Unlock()
}

func (h *runHarness) setTag(tag string) {
	h.mu.Lock()
	h.tag = tag
	h.mu.Unlock()
}

// waitChecks waits until n lookups ran and Run has scheduled the next one.
func (h *runHarness) waitChecks(n int, why string) {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		ok := h.checks >= n && h.nowCalls >= h.mark+2
		got := h.checks
		h.mu.Unlock()
		if ok {
			if got > n {
				h.t.Fatalf("%s: %d checks, want %d", why, got, n)
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	h.mu.Lock()
	got := h.checks
	h.mu.Unlock()
	h.t.Fatalf("%s: %d checks after 5s, want %d", why, got, n)
}

// expectChecks asserts the count stays at n over many poll periods.
func (h *runHarness) expectChecks(n int, why string) {
	h.t.Helper()
	time.Sleep(60 * time.Millisecond) // ~30 poll periods
	h.mu.Lock()
	got := h.checks
	h.mu.Unlock()
	if got != n {
		h.t.Fatalf("%s: %d checks, want %d", why, got, n)
	}
}

// A wall-clock jump past the interval — the machine slept through it — must
// bring the check forward at once, not after another interval of awake time.
func TestRun_ChecksOnceWallClockPassesInterval(t *testing.T) {
	h, _ := newRunHarness(t, CheckerConfig{CurrentVersion: "v1.0.0", Mode: ModeNotify, Interval: 6 * time.Hour})

	h.expectChecks(0, "before the interval")
	h.advance(6*time.Hour - time.Minute)
	h.expectChecks(0, "a minute short of the interval")
	h.advance(14 * time.Hour) // asleep overnight
	h.waitChecks(1, "after the wall clock passed the interval")
}

// A failed lookup is retried after 5, 15, 30 minutes… rather than a whole
// interval; the first success puts the schedule back on the interval.
func TestRun_FailedCheckRetriesWithBackoffThenReturnsToInterval(t *testing.T) {
	h, _ := newRunHarness(t, CheckerConfig{CurrentVersion: "v1.0.0", Mode: ModeNotify, Interval: 6 * time.Hour})
	h.setFail(true)

	h.advance(6 * time.Hour)
	h.waitChecks(1, "first check")

	h.advance(4 * time.Minute)
	h.expectChecks(1, "4 minutes after the first failure")
	h.advance(time.Minute)
	h.waitChecks(2, "5 minutes after the first failure")

	h.advance(15 * time.Minute)
	h.waitChecks(3, "15 minutes after the second failure")

	h.setFail(false)
	h.advance(29 * time.Minute)
	h.expectChecks(3, "29 minutes after the third failure")
	h.advance(time.Minute)
	h.waitChecks(4, "30 minutes after the third failure")

	h.advance(time.Hour)
	h.expectChecks(4, "an hour after a success: the backoff must be reset")
	h.advance(5*time.Hour - time.Minute)
	h.expectChecks(4, "a minute short of the interval after a success")
	h.advance(time.Minute)
	h.waitChecks(5, "an interval after the success")
}

// CheckOnStart still checks shortly after start, by the same wall clock.
func TestRun_CheckOnStart(t *testing.T) {
	h, _ := newRunHarness(t, CheckerConfig{CurrentVersion: "v1.0.0", Mode: ModeNotify, Interval: 6 * time.Hour, CheckOnStart: true})
	h.expectChecks(0, "before the start delay")
	h.advance(checkOnStartDelay)
	h.waitChecks(1, "after the start delay")
	h.advance(checkOnStartDelay)
	h.expectChecks(1, "the next check waits the interval")
}

func TestRetryDelay(t *testing.T) {
	cases := []struct {
		failures int
		interval time.Duration
		want     time.Duration
	}{
		{1, 6 * time.Hour, 5 * time.Minute},
		{2, 6 * time.Hour, 15 * time.Minute},
		{3, 6 * time.Hour, 30 * time.Minute},
		{4, 6 * time.Hour, time.Hour},
		{5, 6 * time.Hour, 2 * time.Hour},
		{6, 6 * time.Hour, 4 * time.Hour},
		{7, 6 * time.Hour, 6 * time.Hour},
		{1000, 6 * time.Hour, 6 * time.Hour},
		{5, time.Hour, time.Hour},
		{2, 10 * time.Minute, 10 * time.Minute},
		{0, 6 * time.Hour, 5 * time.Minute},
	}
	for _, tc := range cases {
		if got := retryDelay(tc.failures, tc.interval); got != tc.want {
			t.Errorf("retryDelay(%d, %s) = %s, want %s", tc.failures, tc.interval, got, tc.want)
		}
	}
}

// The schedule's comparisons must not fall back to the monotonic reading,
// which on macOS does not count the time asleep.
func TestWallNowHasNoMonotonicReading(t *testing.T) {
	if s := wallNow().String(); strings.Contains(s, "m=") {
		t.Fatalf("wallNow() = %s carries a monotonic reading", s)
	}
	if NewChecker(CheckerConfig{Interval: time.Hour}).now == nil {
		t.Fatal("NewChecker must set the clock")
	}
}

// A wall clock set backwards (a manual change, an NTP step) must not push the
// next check further out than one interval.
func TestRun_ClockSetBackwardsKeepsTheIntervalBound(t *testing.T) {
	h, _ := newRunHarness(t, CheckerConfig{CurrentVersion: "v1.0.0", Mode: ModeNotify, Interval: 6 * time.Hour})
	h.advance(-48 * time.Hour)
	h.expectChecks(0, "right after the clock went back")
	h.advance(6 * time.Hour)
	h.waitChecks(1, "an interval after the clock went back")
}

// A restart resumes the saved schedule: an instance restarted more often than
// the interval used to start it over every time and never checked.
func TestRun_RestartResumesTheSavedSchedule(t *testing.T) {
	path := filepath.Join(t.TempDir(), "update-check.json")
	cfg := CheckerConfig{CurrentVersion: "v1.0.0", Mode: ModeNotify, Interval: 6 * time.Hour, StatePath: path}

	h1, _ := newRunHarness(t, cfg)
	h1.advance(5 * time.Hour)
	h1.expectChecks(0, "5 hours in")
	h1.stop()

	h2, _ := newRunHarnessAt(t, cfg, harnessStart.Add(5*time.Hour))
	h2.advance(time.Hour - time.Minute)
	h2.expectChecks(0, "a minute short of the saved check")
	h2.advance(time.Minute)
	h2.waitChecks(1, "at the check saved before the restart")
	h2.stop()

	// The check moved the saved schedule on by an interval.
	h3, _ := newRunHarnessAt(t, cfg, harnessStart.Add(6*time.Hour+time.Minute))
	h3.advance(5 * time.Hour)
	h3.expectChecks(0, "5 hours after the check, restarted")
	h3.advance(time.Hour)
	h3.waitChecks(1, "an interval after the check")
}

// A check that fell due while the process was down runs after the start
// delay, not at once, and a saved retry keeps its backoff.
func TestRun_RestartWithOverdueSavedCheck(t *testing.T) {
	path := filepath.Join(t.TempDir(), "update-check.json")
	cfg := CheckerConfig{CurrentVersion: "v1.0.0", Mode: ModeNotify, Interval: 6 * time.Hour, StatePath: path}

	h1, _ := newRunHarness(t, cfg)
	h1.setFail(true)
	h1.advance(6 * time.Hour)
	h1.waitChecks(1, "first check")
	h1.advance(5 * time.Minute)
	h1.waitChecks(2, "first retry")
	h1.stop()

	h2, _ := newRunHarnessAt(t, cfg, harnessStart.Add(6*time.Hour+5*time.Minute+48*time.Hour))
	h2.setFail(true)
	h2.expectChecks(0, "right after the restart")
	h2.advance(checkOnStartDelay)
	h2.waitChecks(1, "the overdue check after the start delay")
	// Third consecutive failure: 30 minutes, not the first retry's 5.
	h2.advance(15 * time.Minute)
	h2.expectChecks(1, "15 minutes after the third failure")
	h2.advance(15 * time.Minute)
	h2.waitChecks(2, "30 minutes after the third failure")
}

// A missing or corrupt file falls back to a fresh interval.
func TestRun_UnreadableSavedScheduleStartsOver(t *testing.T) {
	path := filepath.Join(t.TempDir(), "update-check.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	h, _ := newRunHarness(t, CheckerConfig{CurrentVersion: "v1.0.0", Mode: ModeNotify, Interval: 6 * time.Hour, StatePath: path})
	h.advance(6*time.Hour - time.Minute)
	h.expectChecks(0, "a minute short of the interval")
	h.advance(time.Minute)
	h.waitChecks(1, "an interval after start")
}

// readSchedule decodes a saved schedule the test captured.
func readSchedule(t *testing.T, data []byte) savedSchedule {
	t.Helper()
	var s savedSchedule
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatalf("saved schedule %q: %v", data, err)
	}
	return s
}

// A process killed while a retry is running keeps the retry's backoff: the
// next start must not wait a whole interval for the check that failed.
func TestRun_KilledDuringARetryKeepsTheBackoff(t *testing.T) {
	path := filepath.Join(t.TempDir(), "update-check.json")
	cfg := CheckerConfig{CurrentVersion: "v1.0.0", Mode: ModeNotify, Interval: 6 * time.Hour, StatePath: path}

	h1, _ := newRunHarness(t, cfg)
	h1.setFail(true)
	h1.advance(6 * time.Hour)
	h1.waitChecks(1, "first check")
	h1.advance(5 * time.Minute)
	h1.waitChecks(2, "first retry")
	h1.stop()

	retryAt := harnessStart.Add(6*time.Hour + 5*time.Minute)
	h1.mu.Lock()
	mid := h1.during[1]
	h1.mu.Unlock()
	if got, want := readSchedule(t, mid), (savedSchedule{NextCheck: retryAt.Add(15 * time.Minute), Failures: 2}); !got.NextCheck.Equal(want.NextCheck) || got.Failures != want.Failures {
		t.Fatalf("saved during the retry = %+v, want %+v", got, want)
	}
	// The kill: the retry never finished, so the file is as the lookup found it.
	if err := os.WriteFile(path, mid, 0o600); err != nil {
		t.Fatal(err)
	}

	h2, _ := newRunHarnessAt(t, cfg, retryAt.Add(time.Minute))
	h2.advance(13 * time.Minute)
	h2.expectChecks(0, "a minute short of the second retry")
	h2.advance(time.Minute)
	h2.waitChecks(1, "the second retry, 15 minutes after the first")
}

// The install that restarts this process claims the whole interval first,
// so the new binary does not check again as soon as it is up.
func TestRun_AutoInstallClaimsTheInterval(t *testing.T) {
	path := filepath.Join(t.TempDir(), "update-check.json")
	var mu sync.Mutex
	var atNotice [][]byte
	cfg := CheckerConfig{
		CurrentVersion: "v1.0.0", Mode: ModeAuto, Interval: 6 * time.Hour, StatePath: path,
		// The release carries no download URL, so the install stops at the
		// download and its notice shows what a restart in its place would find.
		Notify: func(string) {
			data, _ := os.ReadFile(path)
			mu.Lock()
			atNotice = append(atNotice, data)
			mu.Unlock()
		},
	}

	h1, _ := newRunHarness(t, cfg)
	h1.setTag("v9.9.9")
	h1.advance(6 * time.Hour)
	h1.waitChecks(1, "the check that finds v9.9.9")
	h1.stop()

	checkAt := harnessStart.Add(6 * time.Hour)
	mu.Lock()
	if len(atNotice) == 0 {
		mu.Unlock()
		t.Fatal("the install sent no notice")
	}
	mid := atNotice[0]
	mu.Unlock()
	if got := readSchedule(t, mid); !got.NextCheck.Equal(checkAt.Add(6*time.Hour)) || got.Failures != 0 {
		t.Fatalf("saved during the install = %+v, want next %v, no failures", got, checkAt.Add(6*time.Hour))
	}
	if err := os.WriteFile(path, mid, 0o600); err != nil {
		t.Fatal(err)
	}

	h2, _ := newRunHarnessAt(t, cfg, checkAt.Add(time.Minute))
	h2.advance(5*time.Hour + 58*time.Minute)
	h2.expectChecks(0, "a minute short of the interval after the install")
	h2.advance(time.Minute)
	h2.waitChecks(1, "an interval after the check that installed")
}

// A user who went back to the previous binary stays on it: the release they
// left is not installed again by itself, the next higher one is.
func TestRun_RolledBackReleaseIsNotReinstalled(t *testing.T) {
	for _, tt := range []struct {
		name    string
		mode    Mode
		onStart bool
	}{
		{"auto", ModeAuto, false},
		{"download", ModeDownload, false},
		{"check on start", ModeAuto, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var mu sync.Mutex
			var notices []string
			cfg := CheckerConfig{
				CurrentVersion: "v1.1.0", Mode: tt.mode, Interval: 6 * time.Hour, CheckOnStart: tt.onStart,
				StatePath: filepath.Join(t.TempDir(), "update-check.json"),
				// The stub release has no download URL, so an attempted install
				// ends in its failure notice.
				Notify: func(text string) {
					mu.Lock()
					defer mu.Unlock()
					notices = append(notices, text)
				},
			}
			attempts := func() int {
				mu.Lock()
				defer mu.Unlock()
				return len(notices)
			}
			newer, _ := newRunHarness(t, cfg)
			newer.stop()

			cfg.CurrentVersion = "v1.0.9"
			h, _ := newRunHarness(t, cfg)
			h.setTag("v1.1.0")
			h.advance(6 * time.Hour)
			h.waitChecks(1, "the check after the rollback")
			if n := attempts(); n != 0 {
				t.Fatalf("installed the release rolled back from: %q", notices)
			}
			h.stop()

			// Another restart still knows, and a higher release installs.
			h, _ = newRunHarnessAt(t, cfg, harnessStart.Add(7*time.Hour))
			h.setTag("v1.1.0")
			h.advance(6 * time.Hour)
			h.waitChecks(1, "the check after another restart")
			if n := attempts(); n != 0 {
				t.Fatalf("installed the release rolled back from after a restart: %q", notices)
			}
			h.setTag("v1.1.1")
			h.advance(6 * time.Hour)
			h.waitChecks(2, "the check that finds a higher release")
			if n := attempts(); n != 1 {
				t.Fatalf("%d installs of the higher release attempted, want 1", n)
			}
		})
	}
}

// A binary that never starts cannot record itself: the install does, keeping
// the schedule beside it.
func TestNoteInstalled_SavedBeforeTheRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "update-check.json")
	cfg := CheckerConfig{CurrentVersion: "v1.0.0", Mode: ModeAuto, Interval: 6 * time.Hour, StatePath: path}
	h, c := newRunHarness(t, cfg)
	c.installMu.Lock()
	c.noteInstalled("v1.1.0")
	c.installMu.Unlock()
	h.stop()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := readSchedule(t, data); got.Newest != "v1.1.0" || !got.NextCheck.Equal(harnessStart.Add(6*time.Hour)) {
		t.Fatalf("saved = %+v, want newest v1.1.0 and the schedule kept", got)
	}
}

// Only release tags count: a local build's version or a file without the
// field leaves the release to install as before.
func TestRolledBackFrom(t *testing.T) {
	for _, tt := range []struct {
		name, saved, ran, current, tag string
		want                           bool
	}{
		{"no record", "", "v1.0.0", "v1.0.0", "v1.1.0", false},
		{"rolled back", "v1.1.0", "v1.0.0", "v1.0.0", "v1.1.0", true},
		{"rolled back past one", "v1.2.0", "v1.0.0", "v1.0.0", "v1.1.0", true},
		{"higher release", "v1.1.0", "v1.0.0", "v1.0.0", "v1.10.0", false},
		{"garbage record", "banana", "v1.0.0", "v1.0.0", "v1.1.0", false},
		{"local build ran in between", "v1.0.0", "v1.1.0-3-gabc1234-dirty", "v1.0.0", "v1.1.0", false},
		{"commit hash ran in between", "", "abc1234", "v1.0.0", "v1.1.0", false},
		{"dev build keeps the record", "v1.1.0", "dev", "v1.0.0", "v1.1.0", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := NewChecker(CheckerConfig{CurrentVersion: tt.current, Interval: time.Hour})
			c.noteNewest(tt.saved)
			c.noteNewest(tt.ran)
			if got := c.rolledBackFrom(tt.tag); got != tt.want {
				t.Errorf("rolledBackFrom(%q) = %v, want %v (newest %q)", tt.tag, got, tt.want, c.saved.Newest)
			}
		})
	}
}
