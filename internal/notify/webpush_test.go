package notify

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/datadir"
	"github.com/naozhi/naozhi/internal/webpush"
)

func webPushed(n *Notifier) *[]webpush.Message {
	var got []webpush.Message
	n.SetWebPush(func(m webpush.Message) { got = append(got, m) })
	return &got
}

func TestWebPush_GoesOutWithTheOtherExits(t *testing.T) {
	clock := &fakeClock{now: local(10, 0)}
	n := New(Config{Clock: clock, System: func(string, string) error { return nil }})
	got := webPushed(n)

	n.Add(Item{Kind: KindNotice, Level: LevelTimely, Title: "完成", Why: "后台任务跑完了", Source: "a"})
	n.Add(Item{Kind: KindQuestion, Level: LevelTimely, Title: strings.Repeat("长", 200), Why: "line\none " + strings.Repeat("长", 500), Unit: "feishu:direct:u:general", Source: "b"})
	if len(*got) != 2 {
		t.Fatalf("%d pushes, want 2", len(*got))
	}
	notice, question := (*got)[0], (*got)[1]
	if notice.Badge != 0 || notice.High || !strings.HasPrefix(notice.URL, "/dashboard#planner&item=in_") {
		t.Errorf("notice %+v", notice)
	}
	if question.Badge != 1 || !question.High || !strings.HasPrefix(question.URL, "/dashboard#session=feishu:direct:u:general&item=in_") {
		t.Errorf("question: badge %d high %v url %s", question.Badge, question.High, question.URL)
	}
	if tl, bl := len([]rune(question.Title)), len([]rune(question.Body)); tl > titleRunes+3 || bl > bodyRunes+3 || strings.Contains(question.Body, "\n") {
		t.Errorf("not cut to size: title %d, body %d runes", tl, bl)
	}

	n.Pause(clock.Now().Add(time.Hour))
	n.Add(Item{Kind: KindQuestion, Level: LevelUrgent, Title: "x", Source: "c"})
	n.Pause(time.Time{})
	clock.now = local(23, 0)
	n.Add(Item{Kind: KindQuestion, Level: LevelTimely, Title: "x", Source: "d"})
	if len(*got) != 2 {
		t.Errorf("held pushes went out: %+v", (*got)[2:])
	}
}

// The badge follows the inbox through a restart and a close.
func TestWebPush_Badge(t *testing.T) {
	lay := datadir.FromRoot(t.TempDir())
	if err := datadir.EnsureDir(lay.PlannerRoot()); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Clock: &fakeClock{now: local(10, 0)}, Layout: lay, System: func(string, string) error { return nil }, DiskFree: func() (float64, error) { return 1, nil }}
	n := New(cfg)
	a, _ := n.Add(Item{Kind: KindQuestion, Level: LevelTimely, Title: "a", Source: "a"})
	n.Add(Item{Kind: KindError, Level: LevelTimely, Title: "b", Source: "b"})

	re := New(cfg)
	got := webPushed(re)
	re.Announce(Push{Kind: KindNotice, Title: "早报"})
	if err := re.Dismiss(a.ID); err != nil {
		t.Fatal(err)
	}
	re.Announce(Push{Kind: KindNotice, Title: "早报"})
	var badges []int
	for _, m := range *got {
		badges = append(badges, m.Badge)
	}
	if !slices.Equal(badges, []int{2, 1}) || re.Counts().Badge != 1 {
		t.Errorf("badges %v, counts %+v", badges, re.Counts())
	}
}

// WatchPeer pushes because the pipeline is stuck, maybe holding the lock.
func TestWebPush_WhileTheInboxIsLocked(t *testing.T) {
	n := New(Config{System: func(string, string) error { return nil }})
	sent := make(chan struct{})
	n.SetWebPush(func(webpush.Message) { close(sent) })
	n.mu.Lock()
	defer n.mu.Unlock()
	go n.deliver(Push{ID: "alarm", Kind: KindError, Level: LevelUrgent, Title: "推送管线停了"})
	select {
	case <-sent:
	case <-time.After(5 * time.Second):
		t.Error("deliver waits for the inbox lock")
	}
}

// TestIsolatedPushesStayOnDashboard: an instance started on a copy of the
// real state finds the run marker the live one holds; its notice must reach
// neither the user's desktop nor their subscribed browsers.
func TestIsolatedPushesStayOnDashboard(t *testing.T) {
	for _, isolated := range []bool{false, true} {
		sys, web := make(chan string, 4), make(chan string, 4)
		n := New(Config{Clock: &fakeClock{now: local(10, 0)}, Isolated: isolated,
			System: func(title, _ string) error { sys <- title; return nil }})
		n.SetWebPush(func(m webpush.Message) { web <- m.Title })
		br := &fakeBrowser{}
		n.SetBrowser(br)
		n.Add(Item{Kind: KindNotice, Level: LevelTimely, Source: CrashSource + "x", Title: "crashed"})

		if len(br.pushes) != 1 {
			t.Errorf("isolated=%v: dashboard pushes = %d, want 1", isolated, len(br.pushes))
		}
		if isolated {
			if n.cfg.System != nil || len(web) != 0 {
				t.Errorf("isolated instance pushed outside its dashboard: system bound %v, web pushes %d", n.cfg.System != nil, len(web))
			}
			continue
		}
		<-sys
		if len(web) != 1 {
			t.Errorf("web pushes = %d, want 1", len(web))
		}
	}
}
