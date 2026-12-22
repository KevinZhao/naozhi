package session

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/cli"
	"github.com/naozhi/naozhi/internal/cli/clievent"
)

// TestSaveIfDirty_PersistsAndClearsFlag pins the R20260531070014-PERF-9 (#1535)
// contract: saveIfDirty must snapshot the session map under the shared read
// lock (rather than the exclusive write lock) and still produce a correct
// on-disk store plus clear the storeDirty flag when no concurrent mutation
// raced the save.
func TestSaveIfDirty_PersistsAndClearsFlag(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "sessions.json")

	r := &Router{
		ss:        newSessionTable(),
		maxProcs:  3,
		ttl:       30 * time.Minute,
		pruneTTL:  72 * time.Hour,
		storePath: storePath,
	}
	putT(r, "feishu:direct:user1:general", newSessionWithID("feishu:direct:user1:general", "sess-abc"))
	r.ss.Update(func(tx sessTx) {
		tx.SetDirty(true)
	})
	r.ss.BumpGen()

	r.saveIfDirty()

	loaded := loadStore(storePath)
	if loaded == nil {
		t.Fatal("saveIfDirty should have written the store")
	}
	if got := loaded["feishu:direct:user1:general"]; got == nil || got.SessionID != "sess-abc" {
		t.Fatalf("session not persisted correctly: %v", loaded)
	}

	var dirty bool
	r.ss.View(func(v sessView) {
		dirty = v.Dirty()
	})
	if dirty {
		t.Error("storeDirty should be cleared after a successful saveIfDirty with no concurrent mutation")
	}
}

// TestSaveIfDirty_NoopWhenClean verifies the early-exit path: with all dirty
// flags false the call must not touch disk.
func TestSaveIfDirty_NoopWhenClean(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "sessions.json")

	r := &Router{
		ss:        newSessionTable(),
		maxProcs:  3,
		ttl:       30 * time.Minute,
		pruneTTL:  72 * time.Hour,
		storePath: storePath,
	}
	putT(r, "feishu:direct:user1:general", newSessionWithID("feishu:direct:user1:general", "sess-abc"))

	r.saveIfDirty()

	if loaded := loadStore(storePath); loaded != nil {
		t.Errorf("saveIfDirty must not write when nothing is dirty; got %v", loaded)
	}
}

// TestSaveIfDirty_KnownIDsThrottleCommit verifies the known-IDs save path
// commits savedAt and persists the IDs when the throttle window is open.
func TestSaveIfDirty_KnownIDsThrottleCommit(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "sessions.json")

	r := &Router{
		ss:        newSessionTable(),
		maxProcs:  3,
		ttl:       30 * time.Minute,
		pruneTTL:  72 * time.Hour,
		storePath: storePath,
	}
	// Track dirties the store; savedAt is zero so the throttle gate is open.
	r.kid.Track("sess-1")
	r.kid.Track("sess-2")
	before := time.Now()

	r.saveIfDirty()

	savedAt := r.kid.SavedAt()
	dirty := r.kid.Dirty()
	if savedAt.IsZero() || savedAt.Before(before) {
		t.Errorf("knownIDsSavedAt must be stamped by a due known-IDs save; got %v", savedAt)
	}
	if dirty {
		t.Error("knownIDsDirty should be cleared after a successful save")
	}

	loaded := loadKnownIDs(storePath)
	if len(loaded) != 2 || !loaded["sess-1"] || !loaded["sess-2"] {
		t.Errorf("known IDs not persisted: %v", loaded)
	}
}

// TestSaveIfDirty_KnownIDsSaveFailure_ResetsThrottle pins R20260603-CODE-4:
// when saveKnownIDsBytes fails, knownIDsSavedAt must be reset to the zero value so
// the throttle gate re-opens on the very next tick instead of blocking for a
// full knownIDsSaveInterval.
func TestSaveIfDirty_KnownIDsSaveFailure_ResetsThrottle(t *testing.T) {
	// Force saveKnownIDsBytes to fail by placing a regular file where the
	// session-ids.json target must live. WriteFileAtomic calls os.CreateTemp
	// in the same directory as the target; if that directory is itself a
	// file the write fails with ENOTDIR, simulating a disk/permission error
	// without needing OS-level privilege manipulation.
	dir := t.TempDir()
	// session-ids.json is written next to storePath in the same dir.
	// Make the "same dir" a file so WriteFileAtomic cannot create a tmp file.
	conflict := filepath.Join(dir, "blocked")
	if err := os.WriteFile(conflict, []byte("x"), 0600); err != nil {
		t.Fatalf("setup: %v", err)
	}
	// storePath inside "blocked" (which is a file, not a dir) so Dir(storePath) == "blocked".
	badStorePath := filepath.Join(conflict, "sessions.json")

	r := &Router{
		ss:        newSessionTable(),
		maxProcs:  3,
		ttl:       30 * time.Minute,
		pruneTTL:  72 * time.Hour,
		storePath: badStorePath,
	}
	// Track dirties the store with the throttle gate open.
	r.kid.Track("sess-x")

	r.saveIfDirty()

	savedAt := r.kid.SavedAt()

	// After a failed save the timestamp must be zero so the next tick
	// finds time.Since(zero) >> knownIDsSaveInterval and retries.
	if !savedAt.IsZero() {
		t.Errorf("R20260603-CODE-4: knownIDsSavedAt must be reset to zero on save failure; got %v", savedAt)
	}
}

// TestCleanup_KnownIDsSaveFailure_ResetsThrottle pins R20260603-CODE-4 for the
// Cleanup path: same contract as saveIfDirty — timestamp must reset to zero on
// failure so the next Cleanup tick can retry immediately.
func TestCleanup_KnownIDsSaveFailure_ResetsThrottle(t *testing.T) {
	dir := t.TempDir()
	conflict := filepath.Join(dir, "blocked2")
	if err := os.WriteFile(conflict, []byte("x"), 0600); err != nil {
		t.Fatalf("setup: %v", err)
	}
	badStorePath := filepath.Join(conflict, "sessions.json")

	r := &Router{
		ss:        newSessionTable(),
		maxProcs:  3,
		ttl:       30 * time.Minute,
		pruneTTL:  72 * time.Hour,
		storePath: badStorePath,
	}
	// Track dirties the store with the throttle gate open.
	r.kid.Track("sess-y")

	// Cleanup claims the known-IDs save; the bad storePath makes the write fail.
	r.Cleanup()

	savedAt := r.kid.SavedAt()

	if !savedAt.IsZero() {
		t.Errorf("R20260603-CODE-4 Cleanup path: knownIDsSavedAt must be reset to zero on save failure; got %v", savedAt)
	}
}

// spawnUnidentifiedT spawns key on a router with a store and runs the save
// tick that lands before the CLI has reported its session ID.
func spawnUnidentifiedT(t *testing.T, key string) (*Router, *ManagedSession, *TestProcess) {
	t.Helper()
	r := NewRouter(RouterConfig{
		StorePath: filepath.Join(t.TempDir(), "sessions.json"),
		Wrapper:   cli.NewWrapperLazy("/nonexistent/cli", &cli.ClaudeProtocol{}, "claude"),
	})
	t.Cleanup(r.Shutdown)
	proc := NewTestProcess()
	r.spawn.hook = func(context.Context, cli.SpawnOptions) (processIface, error) { return proc, nil }
	s, _, err := r.GetOrCreate(context.Background(), key, AgentOpts{})
	if err != nil {
		t.Fatal(err)
	}
	r.saveIfDirty()
	if e := loadStore(r.storePath)[key]; e != nil {
		t.Fatalf("a session with no ID was stored: %+v", e)
	}
	return r, s, proc
}

// identified is a TestProcess whose CLI has reported its session ID.
type identified struct {
	*TestProcess
	sid string
}

func (p identified) SessionID() string { return p.sid }

// The CLI reports its ID (system/init) after a save tick and its first turn
// is still running: the next tick stores the session.
func TestSaveIfDirty_IDReportedMidFirstTurnIsStored(t *testing.T) {
	const key, sid = "feishu:direct:probe:general", "11111111-2222-4333-8444-555555555555"
	r, s, proc := spawnUnidentifiedT(t, key)
	s.storeProcess(identified{proc, sid})
	r.saveIfDirty()
	if e := loadStore(r.storePath)[key]; e == nil || e.SessionID != sid {
		t.Fatalf("stored entry = %+v, want one with session ID %s", e, sid)
	}
	var dirty bool
	r.ss.View(func(v sessView) { dirty = v.Dirty() })
	if dirty {
		t.Error("the store stays dirty once every live session is stored")
	}
}

// A session whose ID arrives after a save tick is in the store at the next
// one. The process here never runs the result hook, so the captured ID alone
// has to mark the store.
func TestSaveIfDirty_CapturedSessionIDIsStored(t *testing.T) {
	const key, sid = "feishu:direct:probe:general", "11111111-2222-4333-8444-555555555555"
	for _, renamed := range []bool{false, true} {
		t.Run(map[bool]string{false: "spawned", true: "renamed"}[renamed], func(t *testing.T) {
			r, s, proc := spawnUnidentifiedT(t, key)
			want := key
			if renamed {
				want = "feishu:direct:probe:renamed"
				if !r.RenameSession(key, want) {
					t.Fatal("rename refused")
				}
				s = r.ss.Load(want)
				r.saveIfDirty()
			}
			proc.SendFunc = func(context.Context, string, []clievent.Attachment, clievent.EventCallback) (*clievent.SendResult, error) {
				return &clievent.SendResult{Text: "ok", SessionID: sid}, nil
			}
			if _, err := s.Send(context.Background(), "hi", nil, nil); err != nil {
				t.Fatal(err)
			}
			r.saveIfDirty()
			if e := loadStore(r.storePath)[want]; e == nil || e.SessionID != sid {
				t.Errorf("stored entry = %+v, want one with session ID %s", e, sid)
			}
		})
	}
}

// Every turn's end reaches the store at the next save tick, long after the
// session's ID was captured.
func TestSaveIfDirty_TurnEndIsStored(t *testing.T) {
	const key = "feishu:direct:probe:general"
	r, s, _ := spawnUnidentifiedT(t, key)
	s.setSessionID("11111111-2222-4333-8444-555555555555")
	r.ss.Update(markChanged)
	r.saveIfDirty()
	for _, res := range []clievent.SendResult{{Text: "ok"}, {IsError: true}, {Aborted: true}} {
		s.lastActive.Store(time.Now().Add(-time.Hour).UnixNano())
		r.EndTurnForTest(s, res)
		r.saveIfDirty()
		e := loadStore(r.storePath)[key]
		if e == nil {
			t.Fatalf("after %+v: no stored entry", res)
		}
		if want := s.lastActive.Load(); e.LastActive != want {
			t.Errorf("after %+v: stored last_active = %d, want %d", res, e.LastActive, want)
		}
	}
	// With no turn since, the tick leaves the store alone.
	if err := os.Remove(r.storePath); err != nil {
		t.Fatal(err)
	}
	r.saveIfDirty()
	if _, err := os.Stat(r.storePath); !os.IsNotExist(err) {
		t.Errorf("an idle save tick rewrote the store (stat err = %v)", err)
	}
}
