package session

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/cli"
)

// respawnPicks are the switches that close a live CLI and keep its session.
var respawnPicks = []struct {
	name  string
	apply func(ctx context.Context, r *Router, key string) (string, error)
	check func(s *ManagedSession, o cli.SpawnOptions) bool
}{
	{"effort", func(ctx context.Context, r *Router, key string) (string, error) {
		return r.SetSessionTuning(ctx, key, nil, strp("high"))
	}, func(_ *ManagedSession, o cli.SpawnOptions) bool { return o.Effort == "high" }},
	{"model reset", func(ctx context.Context, r *Router, key string) (string, error) {
		return r.SetSessionTuning(ctx, key, strp(""), nil)
	}, func(_ *ManagedSession, o cli.SpawnOptions) bool { return o.Model == "" }},
	{"access profile", func(ctx context.Context, r *Router, key string) (string, error) {
		return r.SwitchAccessProfile(ctx, key, "plain", nil)
	}, func(s *ManagedSession, _ cli.SpawnOptions) bool { return s.AccessProfile() == "plain" }},
}

type pickResult struct {
	via string
	err error
}

func pickAsync(ctx context.Context, r *Router, key string, apply func(context.Context, *Router, string) (string, error)) <-chan pickResult {
	out := make(chan pickResult, 1)
	go func() {
		via, err := apply(ctx, r, key)
		out <- pickResult{via, err}
	}()
	return out
}

func waitPick(t *testing.T, ch <-chan pickResult) pickResult {
	t.Helper()
	select {
	case res := <-ch:
		return res
	case <-time.After(5 * time.Second):
		t.Fatal("the switch did not return")
		return pickResult{}
	}
}

// gatedCloseProc is a live process whose Close signals closing and waits for
// release, which the test's end calls too.
func gatedCloseProc(t *testing.T) (proc *hookCloseProc, closing chan struct{}, release func()) {
	t.Helper()
	closing = make(chan struct{})
	gate := make(chan struct{})
	release = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	return newHookCloseProc(func() { close(closing); <-gate }), closing, release
}

// Messages that arrive while a switch closes the old CLI, which still reads
// alive, wait for the close and share one CLI started with the new pick.
func TestRespawnClose_ParksMessages(t *testing.T) {
	for _, tc := range respawnPicks {
		t.Run(tc.name, func(t *testing.T) {
			r, _, _, opts := switchRouter(t)
			const key = "dashboard:direct:respawn:general"
			old, closing, release := gatedCloseProc(t)
			s := injectSession(r, key, old)
			s.setSessionID("cc-sid-1")
			s.SetTuningModel("opus")

			pick := pickAsync(context.Background(), r, key, tc.apply)
			<-closing
			first, second := spawnAsync(r, key), spawnAsync(r, key)
			select {
			case res := <-first:
				t.Fatalf("a message got session %p (old %p, err %v) while its CLI was closing", res.s, s, res.err)
			case <-time.After(100 * time.Millisecond):
			}
			release()

			if res := waitPick(t, pick); res.err != nil || res.via != TuningAppliedRespawn {
				t.Fatalf("switch = %q, %v; want respawn", res.via, res.err)
			}
			a, b := waitResult(t, first), waitResult(t, second)
			if a.err != nil || b.err != nil {
				t.Fatalf("messages after the close: %v, %v", a.err, b.err)
			}
			if a.s == s || a.s != b.s || !a.s.isAlive() {
				t.Errorf("messages got %p and %p (old %p), want one new live session", a.s, b.s, s)
			}
			so := opts()
			if len(so) != 1 || so[0].ResumeID != "cc-sid-1" || !tc.check(a.s, so[0]) {
				t.Errorf("spawns = %+v, want one resume under the new pick", so)
			}
			if got := r.ss.Active(); got != 1 {
				t.Errorf("active = %d, want 1", got)
			}
		})
	}
}

// lingeringProc still reads alive after Close, as a CLI the close timed out
// on and killed does for a moment.
type lingeringProc struct{ *fakeProcess }

func (lingeringProc) Close() {}

// However the close goes, the key's spawn marker ends with it, and the next
// message starts a CLI of its own.
func TestRespawnClose_AlwaysFreesTheKey(t *testing.T) {
	const key = "dashboard:direct:respawn:general"
	effort := respawnPicks[0].apply
	next := func(t *testing.T, r *Router, old processIface) {
		t.Helper()
		if _, held := spawnInFlight(r, key); held {
			t.Fatal("the key's spawn marker outlived the close")
		}
		res := waitResult(t, spawnAsync(r, key))
		if res.err != nil || res.s.loadProcess() == old {
			t.Fatalf("next message: err %v, on the old CLI %v", res.err, res.s != nil)
		}
	}

	t.Run("exits by itself", func(t *testing.T) {
		r, _, _, _ := switchRouter(t)
		var old *hookCloseProc
		old = newHookCloseProc(func() { old.Kill() })
		injectSession(r, key, old)
		if _, err := effort(context.Background(), r, key); err != nil {
			t.Fatal(err)
		}
		next(t, r, old)
	})
	t.Run("close times out", func(t *testing.T) {
		r, _, _, _ := switchRouter(t)
		old := lingeringProc{newIdleProc()}
		injectSession(r, key, old)
		if _, err := effort(context.Background(), r, key); err != nil {
			t.Fatal(err)
		}
		next(t, r, old)
	})
	t.Run("close panics", func(t *testing.T) {
		r, _, _, _ := switchRouter(t)
		old := newHookCloseProc(func() { panic("boom") })
		injectSession(r, key, old)
		func() {
			defer func() { _ = recover() }()
			_, _ = effort(context.Background(), r, key)
		}()
		next(t, r, old)
	})
	for name, gone := range map[string]func(r *Router){
		"reset meanwhile":   func(r *Router) { r.Reset(key) },
		"removed meanwhile": func(r *Router) { r.Remove(key) },
	} {
		t.Run(name, func(t *testing.T) {
			r, _, _, opts := switchRouter(t)
			old, closing, release := gatedCloseProc(t)
			injectSession(r, key, old).setSessionID("cc-sid-1")
			pick := pickAsync(context.Background(), r, key, effort)
			<-closing
			parked := spawnAsync(r, key)
			done := make(chan struct{})
			go func() { defer close(done); gone(r) }()
			for r.ss.Load(key) != nil {
				time.Sleep(time.Millisecond)
			}
			release()
			waitPick(t, pick)
			<-done
			if res := waitResult(t, parked); res.err != nil || res.s.loadProcess() == old {
				t.Fatalf("parked message: err %v", res.err)
			}
			if so := opts(); len(so) != 1 || so[0].ResumeID != "" {
				t.Errorf("spawns = %+v, want one fresh conversation", so)
			}
			next(t, r, old)
			if got := r.ss.Active(); got != 1 {
				t.Errorf("active = %d, want 1", got)
			}
		})
	}
}

// A second pick while the first one's close runs is recorded at once, closes
// nothing, and reaches the message that waits.
func TestRespawnClose_SecondPickMeanwhile(t *testing.T) {
	r, _, _, opts := switchRouter(t)
	const key = "dashboard:direct:respawn:general"
	old, closing, release := gatedCloseProc(t)
	injectSession(r, key, old)
	pick := pickAsync(context.Background(), r, key, respawnPicks[0].apply)
	<-closing
	parked := spawnAsync(r, key)

	second := waitPick(t, pickAsync(context.Background(), r, key, func(ctx context.Context, r *Router, key string) (string, error) {
		return r.SetSessionTuning(ctx, key, nil, strp("max"))
	}))
	if second.err != nil || second.via != TuningAppliedDeferred {
		t.Errorf("second pick = %q, %v; want deferred", second.via, second.err)
	}
	release()
	waitPick(t, pick)
	if res := waitResult(t, parked); res.err != nil {
		t.Fatal(res.err)
	}
	if so := opts(); len(so) != 1 || so[0].Effort != "max" {
		t.Errorf("spawns = %+v, want one at max", so)
	}
}

// A switch that finds a spawn in flight for a live session (a takeover's
// lease, a spawn past its install) waits it out: its close would otherwise run
// without a marker of its own. A caller that gives up first records nothing.
func TestRespawnClose_WaitsForASpawnInFlight(t *testing.T) {
	r, _, _, _ := switchRouter(t)
	const key = "dashboard:direct:respawn:general"
	var closes atomic.Int32
	s := injectSession(r, key, newHookCloseProc(func() { closes.Add(1) }))
	lease, err := r.ReserveTakeover(key, AgentOpts{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []int{0, 2} {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		_, err := respawnPicks[tc].apply(ctx, r, key)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("%s during the lease: err = %v", respawnPicks[tc].name, err)
		}
	}
	if closes.Load() != 0 || s.TuningEffort() != "" || s.AccessProfile() != "" {
		t.Errorf("closes=%d effort=%q profile=%q, want nothing done", closes.Load(), s.TuningEffort(), s.AccessProfile())
	}
	pick := pickAsync(context.Background(), r, key, respawnPicks[0].apply)
	lease.Release()
	if res := waitPick(t, pick); res.err != nil || res.via != TuningAppliedRespawn {
		t.Errorf("after the lease: %q, %v; want respawn", res.via, res.err)
	}
	if closes.Load() != 1 || s.TuningEffort() != "high" {
		t.Errorf("closes=%d effort=%q", closes.Load(), s.TuningEffort())
	}
}
