package notify

import (
	"slices"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/datadir"
	"github.com/naozhi/naozhi/internal/monitor/health"
)

// The Midway session becomes a notice MidwayWarn before it expires, says
// so once it has, and closes itself once mwinit renews it; no session, no
// notice.
func TestMidwayNotice(t *testing.T) {
	n, _, _ := newTest(t, local(9, 0), datadir.Layout{})
	var exp time.Time
	n.cfg.Midway = func() time.Time { return exp }
	open := func() []Item {
		n.Check()
		o, _ := n.List(0)
		return o
	}
	for _, tc := range []struct {
		name  string
		exp   time.Time
		title string // "" for none open
	}{
		{"no session", time.Time{}, ""},
		{"later", local(9, 0).Add(MidwayWarn + time.Minute), ""},
		{"within the warning", local(9, 0).Add(MidwayWarn), "Midway 凭证 09:30 到期"},
		{"expired", local(8, 59), "Midway 凭证已过期"},
		{"renewed", local(9, 0).Add(20 * time.Hour), ""},
	} {
		exp = tc.exp
		got := open()
		switch {
		case tc.title == "" && len(got) != 0:
			t.Errorf("%s: open = %+v, want none", tc.name, got)
		case tc.title != "" && (len(got) != 1 || got[0].Source != midwaySource || got[0].Title != tc.title || got[0].Kind != KindNotice || !got[0].AutoClose):
			t.Errorf("%s: open = %+v, want %q", tc.name, got, tc.title)
		}
	}
	if _, closed := n.List(10); len(closed) != 1 || closed[0].ClosedBy != ClosedByAuto {
		t.Errorf("closed = %+v, want the notice closed by itself", closed)
	}
}

// A Midway session that expires in the night is pushed once, in the morning,
// as it then stands; one renewed by then, even as late as the check that
// would push it, is not.
func TestMidwayHeldOverNight(t *testing.T) {
	for _, tc := range []struct {
		name  string
		renew time.Time // zero for never
		want  []string
	}{
		{"not renewed", time.Time{}, []string{"Midway 凭证已过期"}},
		{"renewed before the morning", local(7, 30), nil},
		{"renewed at the morning's check", local(8, 0), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, clock, b := newTest(t, local(4, 0), datadir.Layout{})
			n.cfg.Midway = func() time.Time {
				if now := clock.Now(); !tc.renew.IsZero() && !now.Before(tc.renew) {
					return now.Add(20 * time.Hour)
				}
				return local(4, 20)
			}
			n.Check()
			if open, _ := n.List(0); len(open) != 1 || len(b.titles()) != 0 {
				t.Fatalf("at 04:00: open %+v, pushed %q; want it open and held", open, b.titles())
			}
			// Asleep until 07:30: the first check that may push is also the
			// first to see it expired.
			if !tc.renew.IsZero() {
				clock.advance(3*time.Hour + 30*time.Minute)
				n.Check()
				clock.advance(30 * time.Minute)
			} else {
				clock.advance(4 * time.Hour)
			}
			n.Check()
			n.Check()
			if got := b.titles(); !slices.Equal(got, tc.want) {
				t.Errorf("at 08:00 pushed %q, want %q", got, tc.want)
			}
		})
	}
}

// A session's failure that is not retried for the user says what they do
// about it; a cron job's says to run it again by hand, 「继续」 meaning
// nothing to it, and nothing at all for a class that says nothing (never
// "失败 · 其他"). A cron run to be caught up says that first.
func TestFailHint(t *testing.T) {
	for _, c := range []struct {
		kind  health.Kind
		class health.ErrorClass
		want  string
	}{
		{health.KindSession, health.ErrRateLimit, "限流；托管不自动重试；过几分钟发「继续」"},
		{health.KindSession, health.ErrCredentialExpired, "凭证过期；需要你处理凭证后发「继续」"},
		{health.KindSession, health.ErrAuth, "凭证 / 权限拒绝；需要你处理凭证后发「继续」"},
		{health.KindSession, health.ErrRefusal, "模型拒答；换个说法或换模型再发"},
		{health.KindSession, health.ErrRegion, "地区限制；检查网络出口 / VPN 后发「继续」"},
		{health.KindCron, health.ErrRateLimit, "限流；处理好后在自动化里点「运行」补跑"},
		{health.KindCron, health.ErrNone, ""},
		{health.KindCron, health.ErrOther, ""},
		{health.KindCron, health.ErrCredentialExpired, "凭证过期；恢复后会自动补跑一次，没补上再在自动化里点「运行」"},
	} {
		n := New(Config{System: func(string, string) error { return nil },
			CatchUp: func(string) bool { return c.class == health.ErrCredentialExpired }})
		n.HandleHealth(health.Event{Transition: &health.Transition{From: health.Idle,
			Unit: health.Unit{ID: "u", Kind: c.kind, State: health.Failed, ErrClass: c.class}}})
		if open, _ := n.List(0); len(open) != 1 || open[0].Why != c.want {
			t.Errorf("%s %s: open = %+v, want why %q", c.kind, c.class, open, c.want)
		}
	}
}

// A systemic fault says what to do about its class, when there is a thing to
// name.
func TestSystemicFaultHint(t *testing.T) {
	for class, want := range map[health.ErrorClass]string{
		health.ErrCredentialExpired: "2 个单元出现同一类错误：a、b；运行 mwinit 续期",
		health.ErrRegion:            "2 个单元出现同一类错误：a、b；检查网络出口 / VPN",
		health.ErrNetwork:           "2 个单元出现同一类错误：a、b；检查网络",
		health.ErrAuth:              "2 个单元出现同一类错误：a、b",
	} {
		n := New(Config{System: func(string, string) error { return nil }})
		n.HandleHealth(health.Event{Fault: &health.Fault{Class: class, Units: []string{"a", "b"}}})
		if open, _ := n.List(0); len(open) != 1 || open[0].Why != want {
			t.Errorf("%s: open = %+v, want why %q", class, open, want)
		}
	}
}

func TestParsePause(t *testing.T) {
	now := local(10, 0)
	for _, c := range []struct {
		in   string
		want time.Time
		err  bool
	}{
		{"today", EndOfToday(now), false},
		{"1h", now.Add(time.Hour), false},
		{"168h", now.Add(MaxPause), false},
		{"169h", time.Time{}, true},
		{"", time.Time{}, true},
		{"-1h", time.Time{}, true},
	} {
		got, err := ParsePause(c.in, now)
		if (err != nil) != c.err || !got.Equal(c.want) {
			t.Errorf("ParsePause(%q) = %v, %v", c.in, got, err)
		}
	}
}
