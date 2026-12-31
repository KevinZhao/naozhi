package discovery

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/naozhi/naozhi/internal/claudefs"
	"github.com/naozhi/naozhi/internal/cli/clievent"
)

const queuedTS = `"uuid":"aaf266c9-af6e-4188-9e13-451bd145d56d","timestamp":"2026-11-03T16:49:10.771Z"}`

// TestHistory_QueuedPrompt: what the user sends while a turn runs is in the
// transcript only as a queued_command attachment. Every reader shows it, under
// the uuid it was sent with, and it is the session's last (or first) prompt.
func TestHistory_QueuedPrompt(t *testing.T) {
	t.Parallel()
	claudeDir := makeClaudeDir(t)
	cwd, sessionID := "/tmp/queued", "00000000-0000-0000-0000-000000004002"
	_, path := makeSessionJSONL(t, claudeDir, claudefs.ProjectSlug(cwd), sessionID, nil)
	queued := `{"type":"attachment","attachment":{"type":"queued_command","commandMode":"prompt","prompt":"and the docs","source_uuid":"8bd2fc7b-a013-49d9-8152-22b5a1bdcc9b"},` + queuedTS
	lines := []string{
		`{"type":"user","message":{"role":"user","content":"run the tests"},"uuid":"u1","timestamp":"2026-11-03T16:48:00Z"}`,
		`{"type":"assistant","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"on it"}]},"uuid":"a1","timestamp":"2026-11-03T16:49:00Z"}`,
		queued,
		`{"type":"assistant","message":{"id":"m2","role":"assistant","content":[{"type":"text","text":"done both"}]},"uuid":"a2","timestamp":"2026-11-03T16:50:00Z"}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	whole, err := LoadHistory(claudeDir, sessionID, cwd)
	if err != nil {
		t.Fatal(err)
	}
	tail, err := LoadHistoryTailBeforeCtx(context.Background(), claudeDir, sessionID, cwd, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string][]clievent.EventEntry{"whole": whole, "tail": tail} {
		texts := make([]string, 0, len(got))
		for _, e := range got {
			texts = append(texts, e.Type+":"+e.Detail)
		}
		if want := []string{"user:run the tests", "text:on it", "user:and the docs", "text:done both"}; !slices.Equal(texts, want) {
			t.Errorf("%s = %q, want %q", name, texts, want)
			continue
		}
		if got[2].UUID != "8bd2fc7ba01349d9815222b5a1bdcc9b" {
			t.Errorf("%s: UUID = %q, want the source_uuid", name, got[2].UUID)
		}
	}
	if got := scanUserPrompt(strings.NewReader(strings.Join(lines, "\n") + "\n")); got != "and the docs" {
		t.Errorf("last prompt = %q", got)
	}
}

// TestParseHistoryLine_QueuedShapes: a prompt with an image is a block array;
// what the CLI queued itself is not the user's.
func TestParseHistoryLine_QueuedShapes(t *testing.T) {
	setThumbnailFn(t, func([]byte, int) string { return "data:image/jpeg;base64,AA==" })
	line := func(attachment string) string {
		return `{"type":"attachment","attachment":{"type":"queued_command","source_uuid":"8bd2fc7b-a013-49d9-8152-22b5a1bdcc9b",` + attachment + `},` + queuedTS
	}
	got, ok := parseHistoryLine([]byte(line(`"commandMode":"prompt","prompt":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AA=="}},{"type":"text","text":"like this"}]`)), 0, true)
	if !ok || len(got) != 1 || got[0].Type != clievent.KindUser || got[0].Detail != "like this" || len(got[0].Images) != 1 {
		t.Errorf("block prompt = %+v, %v", got, ok)
	}
	typed := []byte(line(`"commandMode":"prompt","prompt":"typed","origin":{"kind":"human"}`))
	if got, ok := parseHistoryLine(typed, 0, true); !ok || len(got) != 1 || got[0].Detail != "typed" || userPromptText(typed) != "typed" {
		t.Errorf("typed in a terminal = %+v, %v", got, ok)
	}
	for name, l := range map[string]string{
		"task notification": line(`"commandMode":"task-notification","prompt":"<task-notification>x</task-notification>","origin":{"kind":"task-notification"}`),
		"its text alone":    line(`"commandMode":"prompt","prompt":"<task-notification>x</task-notification>"`),
		"meta":              line(`"commandMode":"prompt","prompt":"note","isMeta":true`),
		"other origin":      line(`"commandMode":"prompt","prompt":"note","origin":{"kind":"channel"}`),
		"empty":             line(`"commandMode":"prompt","prompt":""`),
	} {
		if got, ok := parseHistoryLine([]byte(l), 0, true); ok || len(got) != 0 {
			t.Errorf("%s = %+v, want nothing", name, got)
		}
		if got := userPromptText([]byte(l)); got != "" {
			t.Errorf("%s: prompt %q, want none", name, got)
		}
	}
}
