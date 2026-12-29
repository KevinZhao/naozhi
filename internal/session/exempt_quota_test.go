package session

import (
	"strconv"
	"testing"
)

// TestCountExemptCombined pins R20260603-PERF-1 (#1673): the single-pass
// combined counter must agree with the standalone per-kind sweep, including
// the kind=="" case where perKind is 0 but the global total still counts
// every exempt session (only cron stubs exist here, so the global total equals
// the cron count).
func TestCountExemptCombined(t *testing.T) {
	t.Parallel()
	r := newTestRouter(3)

	for i := 0; i < 5; i++ {
		r.RegisterCronStubWithChain("cron:job-"+strconv.Itoa(i), "/w", "p", nil)
	}

	r.ss.View(func(v sessView) {

		// kind set: perKind must equal the standalone per-kind sweep.
		perKind, total := countExemptCombined(v, "cron")
		if want := countExemptByKind(v, "cron"); perKind != want {
			t.Errorf("countExemptCombined(cron) perKind = %d, want %d", perKind, want)
		}
		if want := countExemptByKind(v, "cron"); total != want {
			t.Errorf("countExemptCombined(cron) total = %d, want %d", total, want)
		}

		// kind=="" : perKind is always 0, total still counts all exempt sessions.
		perKind0, total0 := countExemptCombined(v, "")
		if perKind0 != 0 {
			t.Errorf("countExemptCombined(\"\") perKind = %d, want 0", perKind0)
		}
		if want := countExemptByKind(v, "cron"); total0 != want {
			t.Errorf("countExemptCombined(\"\") total = %d, want %d", total0, want)
		}
	})
}

// TestExemptInfo pins R20260603-PERF-8 (#1654): the merged single-scan
// helper must agree with the public isExemptKey / exemptKind wrappers on
// every case, returning both the exempt bool and the kind label from one
// pass over keyNamespaces.
func TestExemptInfo(t *testing.T) {
	t.Parallel()
	cases := []struct {
		key        string
		wantExempt bool
		wantKind   string
	}{
		{"cron:abc123", true, "cron"},
		{"project:my-proj:planner", true, "project"},
		{"sys:auto-titler", true, "sys"},
		{"planner:main", true, "planner"},
		{"planner:bg", true, "planner"},
		{"scout:run1", true, "scout"},
		{"meeting:m1", true, "meeting"},
		{"patrol:run1", true, "patrol"},
		{"task:abc", false, ""},
		{"scratch:feishu:direct:alice:general", false, ""},
		{"feishu:direct:alice:general", false, ""},
		{"", false, ""},
	}
	for _, c := range cases {
		c := c
		t.Run(c.key, func(t *testing.T) {
			t.Parallel()
			gotExempt, gotKind := exemptInfo(c.key)
			if gotExempt != c.wantExempt || gotKind != c.wantKind {
				t.Errorf("exemptInfo(%q) = (%v, %q), want (%v, %q)",
					c.key, gotExempt, gotKind, c.wantExempt, c.wantKind)
			}
			// Wrappers must stay consistent with the merged scan.
			if got := isExemptKey(c.key); got != c.wantExempt {
				t.Errorf("isExemptKey(%q) = %v, want %v", c.key, got, c.wantExempt)
			}
			if got := exemptKind(c.key); got != c.wantKind {
				t.Errorf("exemptKind(%q) = %q, want %q", c.key, got, c.wantKind)
			}
		})
	}
}

// TestExemptCapFor pins the sub-quota lookup. Adding a new exempt
// namespace should also extend exemptCapFor; missing wiring falls
// back to the global maxExemptSessions ceiling so an unconfigured
// namespace still has a defined limit.
func TestExemptCapFor(t *testing.T) {
	t.Parallel()
	if got := exemptCapFor("cron"); got != maxCronExempt {
		t.Errorf("exemptCapFor(cron) = %d, want %d", got, maxCronExempt)
	}
	if got := exemptCapFor("project"); got != maxProjectExempt {
		t.Errorf("exemptCapFor(project) = %d, want %d", got, maxProjectExempt)
	}
	if got := exemptCapFor("sys"); got != maxSysExempt {
		t.Errorf("exemptCapFor(sys) = %d, want %d", got, maxSysExempt)
	}
	// The Planner is two sessions, the front's and the back's.
	if got := exemptCapFor("planner"); got != 2 {
		t.Errorf("exemptCapFor(planner) = %d, want 2: planner:main and planner:bg", got)
	}
	if got := exemptCapFor("patrol"); got != 1 {
		t.Errorf("exemptCapFor(patrol) = %d, want 1: one deep check at a time", got)
	}
	if got := exemptKind("patrol:20261125T110412-9c1e"); got != "patrol" {
		t.Errorf("exemptKind(patrol:…) = %q, want patrol", got)
	}
	if got := exemptCapFor("unknown"); got != maxExemptSessions {
		t.Errorf("exemptCapFor(unknown) = %d, want %d (global fallback)", got, maxExemptSessions)
	}
	// Every exempt namespace needs its own kind and sub-quota; an empty or
	// unmapped kind silently falls back to maxExemptSessions (R242-ARCH-2).
	seen := make(map[string]string)
	for _, ns := range keyNamespaces {
		if !ns.exempt {
			continue
		}
		if prior, dup := seen[ns.kind]; ns.kind == "" || dup {
			t.Errorf("exempt namespace %q has empty or duplicate kind %q (also %q)", ns.prefix, ns.kind, prior)
		}
		seen[ns.kind] = ns.prefix
		if exemptCapFor(ns.kind) == maxExemptSessions {
			t.Errorf("exempt namespace %q (kind %q) has no sub-quota in exemptCapFor", ns.prefix, ns.kind)
		}
	}
}

// TestExemptSubQuotasFitGlobalCeiling guards the design invariant
// "sum of sub-quotas ≤ maxExemptSessions" so the global ceiling stays
// the relief valve, never the primary trigger. R242-ARCH-2.
func TestExemptSubQuotasFitGlobalCeiling(t *testing.T) {
	t.Parallel()
	sum := maxCronExempt + maxProjectExempt + maxSysExempt + maxPlannerExempt + maxScoutExempt + maxMeetingExempt + maxPatrolExempt
	if sum > maxExemptSessions {
		t.Fatalf("sum of sub-quotas %d exceeds maxExemptSessions %d", sum, maxExemptSessions)
	}
}

// Both of the Planner's sessions fit its sub-quota, and nothing else of the
// namespace does: planner:bg starts beside planner:main (a restart reattaches
// both at once), a third does not.
func TestPlannerNamespaceHoldsTwo(t *testing.T) {
	exempt := AgentOpts{Exempt: true}
	r := newTakeoverTestRouter(3)
	injectExempt(r, "planner:main", newIdleProc())
	checkReserveAgainstSpawn(t, r, "planner:bg", exempt, nil, true)

	r = newTakeoverTestRouter(3)
	injectExempt(r, "planner:main", newIdleProc())
	injectExempt(r, "planner:bg", newIdleProc())
	checkReserveAgainstSpawn(t, r, "planner:extra", exempt, ErrMaxExemptSessions, true)
	// A session of its own keeps its slot through a restart.
	checkReserveAgainstSpawn(t, r, "planner:bg", exempt, nil, true)
}

// A pre-meeting brief comes due at the minute a scheduled scout run starts:
// both fit the sub-quota, a third session does not.
func TestScoutNamespaceHoldsTwo(t *testing.T) {
	exempt := AgentOpts{Exempt: true}
	r := newTakeoverTestRouter(3)
	injectExempt(r, "scout:run", newIdleProc())
	checkReserveAgainstSpawn(t, r, "scout:brief", exempt, nil, true)

	r = newTakeoverTestRouter(3)
	injectExempt(r, "scout:run", newIdleProc())
	injectExempt(r, "scout:brief", newIdleProc())
	checkReserveAgainstSpawn(t, r, "scout:extra", exempt, ErrMaxExemptSessions, true)
}
