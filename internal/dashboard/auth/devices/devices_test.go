package devices

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fixture struct {
	t    *testing.T
	path string
	now  time.Time
	mu   sync.Mutex
}

func newFixture(t *testing.T) *fixture {
	return &fixture{t: t, path: filepath.Join(t.TempDir(), "state", "devices.json"), now: time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)}
}

func (f *fixture) clock() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.now }
func (f *fixture) pass(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
}
func (f *fixture) open(token string) *Store {
	return Open(Config{Path: f.path, Secret: []byte("k"), Token: token, Now: f.clock})
}
func (f *fixture) issue(s *Store, remember bool) (cookie, id string) {
	f.t.Helper()
	cookie, _, err := s.Issue("test", remember, true, "")
	if err != nil {
		f.t.Fatal(err)
	}
	d, ok := s.Check(cookie)
	if !ok {
		f.t.Fatal("a fresh cookie does not check")
	}
	return cookie, d.ID
}

func ok(s *Store, cookie string) bool { _, ok := s.Check(cookie); return ok }

func TestSessionOutlivesARestart(t *testing.T) {
	f := newFixture(t)
	cookie, id := f.issue(f.open("tok"), true)
	data, err := os.ReadFile(f.path)
	if err != nil || strings.Contains(string(data), cookie) {
		t.Fatalf("file: %v; it must not hold the cookie", err)
	}
	if fi, _ := os.Stat(f.path); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", fi.Mode().Perm())
	}
	f.pass(29 * 24 * time.Hour)
	d, live := f.open("tok").Check(cookie)
	if !live || d.ID != id || !d.Remember || !d.Secure || len(d.Owner) != 32 {
		t.Errorf("after a restart: %+v %v", d, live)
	}
	if ok(f.open("other"), cookie) {
		t.Error("a new dashboard token keeps the old sessions")
	}
}

func TestExpiry(t *testing.T) {
	for _, c := range []struct {
		name     string
		remember bool
		step     time.Duration
		want     time.Duration // the last use that still works, by steps
	}{
		{"brief, unused", false, time.Hour, 0},
		{"brief, in use", false, 30 * time.Minute, BriefMax - 30*time.Minute},
		{"remembered, unused", true, 30 * 24 * time.Hour, 0},
		{"remembered, in use", true, 20 * 24 * time.Hour, 160 * 24 * time.Hour},
	} {
		f := newFixture(t)
		s := f.open("tok")
		cookie, _ := f.issue(s, c.remember)
		var last, at time.Duration
		for at < 200*24*time.Hour {
			f.pass(c.step)
			at += c.step
			if !ok(s, cookie) {
				break
			}
			last = at
		}
		if last != c.want {
			t.Errorf("%s: last worked at %v, want %v", c.name, last, c.want)
		}
	}
}

// The sweep ends what nobody asks for any more, and says so once.
func TestSweepAnnouncesExpiry(t *testing.T) {
	f := newFixture(t)
	s := f.open("tok")
	var gone []string
	s.OnGone(func(id, owner string) { gone = append(gone, id+owner) })
	_, brief := f.issue(s, false)
	kept, _ := f.issue(s, true)
	briefOwner := s.recordOwner(brief)
	f.pass(BriefIdle)
	s.sweep()
	s.sweep()
	if len(gone) != 1 || gone[0] != brief+briefOwner {
		t.Errorf("announced %v, want %s once", gone, brief+briefOwner)
	}
	if s.Live(brief) || s.LiveOwner(briefOwner) || !ok(s, kept) {
		t.Error("the sweep ended the wrong session")
	}
	if got := f.open("tok").List(); len(got) != 1 {
		t.Errorf("on disk: %+v, want one", got)
	}
}

func (s *Store) recordOwner(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.byIDLocked(id).owner()
}

func TestCapDropsTheLongestUnused(t *testing.T) {
	f := newFixture(t)
	s := f.open("tok")
	var gone int
	s.OnGone(func(string, string) { gone++ })
	first, _ := f.issue(s, true)
	f.pass(time.Second)
	second, _ := f.issue(s, true)
	for range maxDevices - 2 {
		f.pass(time.Second)
		f.issue(s, true)
	}
	f.pass(time.Second)
	ok(s, first)
	f.issue(s, true)
	if !ok(s, first) || ok(s, second) || gone != 1 || len(s.List()) != maxDevices {
		t.Errorf("first %v second %v gone %d of %d", ok(s, first), ok(s, second), gone, len(s.List()))
	}
}

// holdWrite makes the next save stop between its snapshot and the rename.
func holdWrite(t *testing.T) (held, release chan struct{}) {
	t.Helper()
	held, release = make(chan struct{}), make(chan struct{})
	real := write
	var once sync.Once
	write = func(path string, data []byte) error {
		once.Do(func() { close(held); <-release })
		return real(path, data)
	}
	t.Cleanup(func() { write = real })
	return held, release
}

// A save in flight took its snapshot while the device was signed in; it must
// not be the last one on disk.
func TestSignOutBeatsASaveInFlight(t *testing.T) {
	f := newFixture(t)
	s := f.open("tok")
	cookie, id := f.issue(s, true)
	held, release := holdWrite(t)
	f.pass(2 * time.Hour)
	ok(s, cookie) // due to be written
	var wg sync.WaitGroup
	wg.Go(s.sweep)
	<-held
	ended := make(chan struct{})
	s.OnGone(func(string, string) { close(ended) })
	wg.Go(func() {
		if _, err := s.Revoke(id); err != nil {
			t.Error(err)
		}
	})
	select {
	case <-ended: // the disk is still held
	case <-time.After(5 * time.Second):
		t.Error("the sign-out waits for the disk before it takes effect")
	}
	close(release)
	wg.Wait()
	if ok(s, cookie) || ok(f.open("tok"), cookie) {
		t.Error("the signed-out device is back")
	}
}

func TestSignOutNotSaved_HoldsAndIsRetried(t *testing.T) {
	f := newFixture(t)
	s := f.open("tok")
	cookie, id := f.issue(s, true)
	real := write
	t.Cleanup(func() { write = real })
	write = func(string, []byte) error { return errors.New("disk full") }
	if found, err := s.Revoke(id); !found || err == nil {
		t.Fatalf("Revoke = %v, %v; want found and an error", found, err)
	}
	if ok(s, cookie) {
		t.Error("the session outlives a failed save")
	}
	write = real
	s.sweep()
	if ok(f.open("tok"), cookie) {
		t.Error("the sweep did not retry the save")
	}
}

func TestUnusableFileSignsEveryoneOut(t *testing.T) {
	for name, spoil := range map[string]func(path string) error{
		"mode":    func(p string) error { return os.Chmod(p, 0o644) },
		"corrupt": func(p string) error { return os.WriteFile(p, []byte("{"), 0o600) },
		"symlink": func(p string) error {
			if err := os.Rename(p, p+".real"); err != nil {
				return err
			}
			return os.Symlink(p+".real", p)
		},
	} {
		f := newFixture(t)
		cookie, _ := f.issue(f.open("tok"), true)
		if err := spoil(f.path); err != nil {
			t.Fatal(err)
		}
		s := f.open("tok")
		if ok(s, cookie) {
			t.Errorf("%s: the session is still good", name)
		}
		if again, _ := f.issue(s, true); !ok(f.open("tok"), again) {
			t.Errorf("%s: a new sign-in is not kept", name)
		}
	}
}

func TestRenew(t *testing.T) {
	f := newFixture(t)
	s := f.open("tok")
	_, id := f.issue(s, true)
	f.pass(35 * time.Hour)
	if _, due := s.Renew(id); due {
		t.Error("due before a twentieth of the idle time")
	}
	f.pass(time.Hour)
	if _, due := s.Renew(id); !due {
		t.Error("not due after a twentieth of the idle time")
	}
	if _, due := s.Renew(id); due {
		t.Error("due twice")
	}
	s.Revoke(id)
	f.pass(48 * time.Hour)
	if _, due := s.Renew(id); due {
		t.Error("a signed-out session is renewed")
	}
}

func TestNilStoreKnowsNobody(t *testing.T) {
	var s *Store
	if ok(s, "x") || s.Live("x") || len(s.List()) != 0 {
		t.Error("a nil store knows a session")
	}
	if _, _, err := s.Issue("x", true, true, ""); err == nil {
		t.Error("a nil store signed a device in")
	}
}

func TestConcurrentUse(t *testing.T) {
	f := newFixture(t)
	s := f.open("tok")
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() { defer close(ran); s.Run(ctx) }()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 5 {
				cookie, _, err := s.Issue("test", true, true, "")
				if err != nil {
					t.Error(err)
				}
				d, _ := s.Check(cookie)
				s.List()
				s.Renew(d.ID)
				if _, err := s.Revoke(d.ID); err != nil {
					t.Error(err)
				}
				s.sweep()
			}
		})
	}
	wg.Wait()
	cancel()
	<-ran
}

func TestName(t *testing.T) {
	for ua, want := range map[string]string{
		"Mozilla/5.0 (iPhone; CPU iPhone OS 18_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148":                          "iPhone",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 18_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/140.0 Mobile/15E148 Safari/604.1": "iPhone · Chrome",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.5 Safari/605.1.15":                  "Mac · Safari",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36 Edg/140.0":              "Windows · Edge",
		"Mozilla/5.0 (Linux; Android 16) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Mobile Safari/537.36":                           "Android · Chrome",
		"curl/8": "其他设备",
	} {
		if got := Name(ua); got != want {
			t.Errorf("Name(%q) = %q, want %q", ua, got, want)
		}
	}
}

// Changing the token and changing it back does not sign the old devices in
// again.
func TestTokenChangeEndsTheSessionsOnDisk(t *testing.T) {
	f := newFixture(t)
	cookie, _ := f.issue(f.open("a"), true)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	f.open("b").Run(ctx)
	if ok(f.open("a"), cookie) {
		t.Error("the session is good again under the old token")
	}
}

func TestDefaultClockCountsSleep(t *testing.T) {
	if now := Open(Config{}).now(); now != now.Round(0) {
		t.Error("the clock carries a monotonic reading")
	}
}
