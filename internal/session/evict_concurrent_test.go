package session

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// slowClose is how long the CLIs these tests evict take to exit.
const slowClose = 200 * time.Millisecond

// Spawns that find the router full at the same time evict a session each,
// not all the same one.
func TestReserveSpawn_ConcurrentEvictionsPickDifferentSessions(t *testing.T) {
	r := newTestRouter(3)
	var closes [3]atomic.Int32
	for i, key := range []string{"feishu:direct:a:general", "feishu:direct:b:general", "feishu:direct:c:general"} {
		s := injectSession(r, key, newHookCloseProc(func() { closes[i].Add(1); time.Sleep(slowClose) }))
		s.lastActive.Store(int64(i + 1))
	}
	setActiveT(r, 3)

	var wg sync.WaitGroup
	var errs [3]error
	for i, key := range []string{"feishu:direct:x:general", "feishu:direct:y:general", "feishu:direct:z:general"} {
		wg.Go(func() {
			r.ss.Update(func(tx sessTx) { errs[i] = r.reserveSpawn(tx, &spawnReservation{}, key, "", AgentOpts{}) })
		})
	}
	wg.Wait()

	for i := range 3 {
		if errs[i] != nil {
			t.Errorf("spawn %d refused: %v", i, errs[i])
		}
		if n := closes[i].Load(); n != 1 {
			t.Errorf("idle session %d closed %d times, want 1", i, n)
		}
	}
	r.ss.View(func(v sessView) {
		if v.Active() != 0 || v.Ext().PendingSpawns() != 3 {
			t.Errorf("active=%d pending=%d, want 0 and 3", v.Active(), v.Ext().PendingSpawns())
		}
	})
}

// A message for a session being evicted waits for its CLI to exit and then
// resumes it, instead of being handed the CLI on its way out. Both it and the
// spawn that evicted it get a slot: neither waits on the other.
func TestEvictOldest_ParksMessagesForTheEvicted(t *testing.T) {
	r, _, _, opts := switchRouter(t)
	r.maxProcs = 2
	const victimKey, otherKey, newKey = "dashboard:direct:victim:general", "dashboard:direct:other:general", "dashboard:direct:new:general"
	old, closing, release := gatedCloseProc(t)
	victim := injectSession(r, victimKey, old)
	victim.setSessionID("cc-sid-1")
	victim.lastActive.Store(1)
	other := injectSession(r, otherKey, newIdleProc())
	other.lastActive.Store(2)
	setActiveT(r, 2)

	fresh := spawnAsync(r, newKey)
	<-closing
	msg := spawnAsync(r, victimKey)
	select {
	case res := <-msg:
		t.Fatalf("a message got session %p (evicted %p, err %v) while its CLI was closing", res.s, victim, res.err)
	case <-time.After(100 * time.Millisecond):
	}
	release()

	a, b := waitResult(t, fresh), waitResult(t, msg)
	if a.err != nil || b.err != nil {
		t.Fatalf("new session: %v; message for the evicted one: %v", a.err, b.err)
	}
	if b.s == victim || !b.s.isAlive() {
		t.Errorf("the message got %p (evicted %p), want a new live session", b.s, victim)
	}
	resumed := 0
	for _, o := range opts() {
		if o.Key == victimKey && o.ResumeID == "cc-sid-1" {
			resumed++
		}
	}
	if resumed != 1 {
		t.Errorf("the evicted session was resumed %d times, want 1", resumed)
	}
	if got := r.ss.Active(); got != 2 {
		t.Errorf("active = %d, want 2", got)
	}
}

// With every other session busy the spawn is refused, and the busy ones and
// the one already closing are left alone.
func TestEvictOldest_NothingLeftToEvict(t *testing.T) {
	r := newTestRouter(2)
	busy := newRunningProc()
	injectSession(r, "feishu:direct:busy:general", busy)
	closingSess := injectSession(r, "feishu:direct:closing:general", newIdleProc())
	setActiveT(r, 2)
	var err error
	r.ss.Update(func(tx sessTx) {
		if _, wait := beginCloseForRespawn(tx, closingSess.key, closingSess, "tuning_respawn"); wait != nil {
			t.Fatal("precondition: the key was already claimed")
		}
		err = r.reserveSpawn(tx, &spawnReservation{}, "feishu:direct:new:general", "", AgentOpts{})
	})
	if !errors.Is(err, ErrMaxProcs) {
		t.Fatalf("err = %v, want ErrMaxProcs", err)
	}
	if !busy.Alive() || !closingSess.isAlive() {
		t.Error("a session that could not be evicted was closed")
	}
}

// The slot an eviction frees can go to another spawn before the one that
// evicted has the lock back; that one then evicts again rather than report a
// router full of idle sessions as busy.
func TestReserveSpawn_EvictsAgainWhenTheSlotIsTaken(t *testing.T) {
	r := newTestRouter(2)
	first := newHookCloseProc(func() {
		r.ss.Update(func(tx sessTx) { tx.Ext().spawns.AcquireSpawnSlot() })
	})
	injectSession(r, "feishu:direct:a:general", first).lastActive.Store(1)
	second := newIdleProc()
	injectSession(r, "feishu:direct:b:general", second).lastActive.Store(2)
	setActiveT(r, 2)
	var err error
	r.ss.Update(func(tx sessTx) {
		err = r.reserveSpawn(tx, &spawnReservation{}, "feishu:direct:new:general", "", AgentOpts{})
	})
	if err != nil {
		t.Fatalf("refused with an idle session left: %v", err)
	}
	if first.Alive() || second.Alive() {
		t.Error("want both idle sessions evicted")
	}
}
