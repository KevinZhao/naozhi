package discovery

import (
	"os"
	"sync"
	"time"
)

// firstPromptMemoCap is the entry count above which a finished scan drops the
// memoised prompts it did not look up. It exceeds what one dashboard scan
// returns, so a session that is live for a while keeps its entry.
const firstPromptMemoCap = 500

// firstPromptMemo remembers extractFirstPrompt results per transcript path. A
// transcript is append-only, so its first prompt holds while the path names the
// same file and that file has not shrunk. "" holds only while size and mtime
// are unchanged too, because the first prompt may still be written.
type firstPromptMemo struct {
	mu      sync.Mutex
	entries map[string]*firstPromptEntry
}

type firstPromptEntry struct {
	info   os.FileInfo // latest stat the prompt was confirmed against
	prompt string
	used   time.Time
}

// firstPrompts is shared by every RecentSessionsCtx call in the process.
var firstPrompts = firstPromptMemo{entries: make(map[string]*firstPromptEntry)}

// get returns the first prompt of the transcript at path, reading the file only
// when the memo does not cover its current state. A failed read is not stored.
func (m *firstPromptMemo) get(path string) string {
	// Stat before the read: a turn appended in between leaves an entry whose
	// size no longer matches, never a "" that hides the new prompt.
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	if prompt, ok := m.lookup(path, info); ok {
		return prompt
	}
	prompt, err := extractFirstPrompt(path)
	if err != nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries[path] = &firstPromptEntry{info: info, prompt: prompt, used: time.Now()}
	return prompt
}

func (m *firstPromptMemo) lookup(path string, info os.FileInfo) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.entries[path]
	if !ok || !os.SameFile(e.info, info) || info.Size() < e.info.Size() {
		return "", false
	}
	if e.prompt == "" && (info.Size() != e.info.Size() || !info.ModTime().Equal(e.info.ModTime())) {
		return "", false
	}
	e.info, e.used = info, time.Now()
	return e.prompt, true
}

// trim drops the entries last used before since once the memo exceeds
// firstPromptMemoCap.
func (m *firstPromptMemo) trim(since time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.entries) <= firstPromptMemoCap {
		return
	}
	for path, e := range m.entries {
		if e.used.Before(since) {
			delete(m.entries, path)
		}
	}
}
