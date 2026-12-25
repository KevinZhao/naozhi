package discovery

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/naozhi/naozhi/internal/cli/clievent"
)

// Lines Claude Code writes as the user's though the user wrote none of them.
var injectedUserLines = map[string]string{
	"skill body":         `{"type":"user","isMeta":true,"message":{"role":"user","content":[{"type":"text","text":"Base directory for this skill: /x/skills/demo\n\n# Demo"}]},"sourceToolUseID":"toolu_1","uuid":"11111111-1111-4111-8111-111111111111","timestamp":"2026-12-01T10:00:00.000Z"}`,
	"image note":         `{"type":"user","isMeta":true,"message":{"role":"user","content":"[Image: original 4000x2000, displayed at 2000x1000. Multiply coordinates by 2.00 to map to original image.]"},"uuid":"22222222-2222-4222-8222-222222222222","timestamp":"2026-12-01T10:00:01.000Z"}`,
	"compaction summary": `{"type":"user","isCompactSummary":true,"isVisibleInTranscriptOnly":true,"message":{"role":"user","content":"This session is being continued from a previous conversation that ran out of context."},"uuid":"33333333-3333-4333-8333-333333333333","timestamp":"2026-12-01T10:00:02.000Z"}`,
}

// TestInjectedUserLines_NotTheUsers: such a line is no user entry of the
// history and no prompt a session is named by.
func TestInjectedUserLines_NotTheUsers(t *testing.T) {
	t.Parallel()
	for name, line := range injectedUserLines {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got, ok := parseHistoryLine([]byte(line), 0, true); ok || len(got) != 0 {
				t.Errorf("parseHistoryLine = %+v, %v; want nothing", got, ok)
			}
			first := filepath.Join(t.TempDir(), "first.jsonl")
			if err := os.WriteFile(first, []byte(line+"\n"+userJSONLLine("user", "the question")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if got, err := extractFirstPrompt(first); got != "the question" || err != nil {
				t.Errorf("extractFirstPrompt = %q, %v; want the question", got, err)
			}
			last := userJSONLLine("user", "the question") + "\n" + line + "\n"
			path := filepath.Join(t.TempDir(), "last.jsonl")
			if err := os.WriteFile(path, []byte(last), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := extractLastPromptUncached(path, int64(len(last))); got != "the question" {
				t.Errorf("last prompt = %q; want the question", got)
			}
		})
	}
}

// TestInjectedUserLine_KeepsToolImages: a screenshot a tool returned on such a
// line is the tool's, and stays.
func TestInjectedUserLine_KeepsToolImages(t *testing.T) {
	setThumbnailFn(t, stubThumb)
	msg, _ := json.Marshal(map[string]any{"role": "user", "content": []map[string]any{
		{"type": "tool_result", "tool_use_id": "tu1", "content": imageBlockContent("shot", b64("png"))},
		{"type": "text", "text": "[Image: source: /x/shot.png]"},
	}})
	line := `{"type":"user","isMeta":true,"timestamp":"2026-12-01T10:00:00Z","uuid":"44444444-4444-4444-8444-444444444444","message":` + string(msg) + `}`
	got, ok := parseHistoryLine([]byte(line), 0, true)
	if !ok || len(got) != 1 || got[0].Type != clievent.KindToolResult || got[0].ToolUseID != "tu1" {
		t.Errorf("parseHistoryLine = %+v, %v; want the tool_result alone", got, ok)
	}
}
