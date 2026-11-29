package merged

import (
	"strings"
	"testing"

	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/history"
	"github.com/naozhi/naozhi/internal/textutil"
)

// A message to the Planner is one bubble across the tiers. The live tier
// logs it with its snapshot's body left out (cli.loggedText), so the user's
// words after it are inside the entry's cap; the transcript has it whole.
// An entry logged before the live tier left the body out is the message's
// head as sent, and pairs as it did.
func TestMerged_PlannerMessageDedupsAcrossTiers(t *testing.T) {
	const at = int64(1_700_000_000_000)
	snap := textutil.SnapshotOpen + `2026-11-04 09:30 CST">` + "\n" +
		strings.Repeat("- [p-0001] 某个承诺（到期 11-05 10:00）\n", 150) + textutil.SnapshotClose
	ref := `<naozhi-session-ref>{"key":"dashboard:pj:0000:general"}</naozhi-session-ref>` + "\n"
	for name, text := range map[string]string{
		"short words":   snap + "\n\n现在都在干什么？",
		"long words":    snap + "\n\n" + strings.Repeat("界", clievent.EventDetailMaxRunes+500),
		"handed over":   ref + snap + "\n\n帮我盯着这个",
		"merged":        "[以下是用户在你处理上一条消息期间追加发送的内容]\n\n[10:01] " + snap + "\n\n第一条\n\n[10:02] " + snap + "\n\n第二条\n",
		"no snapshot":   "<naozhi-receipt>\n派出去了\n</naozhi-receipt>",
		"wake, no body": "<naozhi-scout findings=\"1\">\n…\n</naozhi-scout>\n\n" + `<naozhi-snapshot unchanged since="10:00" at="2026-11-04 10:05 CST"/>`,
	} {
		fb := history.NewDerivedEntry(at+400, clievent.KindUser, text)
		fb.UUID = "transcript-uuid"
		for tier, detail := range map[string]string{
			"body left out": textutil.TruncateRunes(textutil.ElideSnapshots(text), clievent.EventDetailMaxRunes),
			"as sent":       textutil.TruncateRunes(text, clievent.EventDetailMaxRunes),
		} {
			local := clievent.EventEntry{Type: clievent.KindUser, Time: at, UUID: "live-uuid", Detail: detail}
			got := mergeDedup([]clievent.EventEntry{local}, []clievent.EventEntry{fb}, 0)
			if len(got) != 1 || got[0].UUID != "live-uuid" {
				t.Errorf("%s, logged %s: %d entries, want the live one alone", name, tier, len(got))
			}
		}
	}

	// Other words after the same snapshot are another message.
	local := clievent.EventEntry{Type: clievent.KindUser, Time: at, UUID: "live-uuid", Detail: textutil.ElideSnapshots(snap + "\n\n第一条")}
	fb := history.NewDerivedEntry(at+400, clievent.KindUser, snap+"\n\n第二条")
	fb.UUID = "transcript-uuid"
	if got := mergeDedup([]clievent.EventEntry{local}, []clievent.EventEntry{fb}, 0); len(got) != 2 {
		t.Errorf("two messages after one snapshot: %d entries, want 2", len(got))
	}
}
