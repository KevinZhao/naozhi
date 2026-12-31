package feishu

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"

	"github.com/naozhi/naozhi/internal/osutil"
)

// botinfo.go — the bot's own identity: fetching it, refreshing it under a
// cooldown, and deciding whether an inbound message mentioned us. Extracted from
// feishu.go (J10 of #2548).

// fetchBotInfo populates botOpenID via GET /open-apis/bot/v3/info. Note the
// `bot` field is at top level, NOT under `data` (older API predating the
// standard envelope).
func (f *Feishu) fetchBotInfo(ctx context.Context) error {
	token, err := f.getAccessToken(ctx)
	if err != nil {
		return fmt.Errorf("get access token: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, "GET", f.baseURL+"/open-apis/bot/v3/info", nil)
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := feishuHTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("send request: %w", err)
	}
	defer resp.Body.Close()

	var result struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Bot  struct {
			OpenID  string `json:"open_id"`
			AppName string `json:"app_name"`
		} `json:"bot"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxAPIRespBodyBytes)).Decode(&result); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	if result.Code != 0 {
		return f.maybeInvalidateOnTokenError(&APIError{Code: result.Code, Msg: result.Msg, Op: "bot_info"})
	}
	if result.Bot.OpenID == "" {
		return fmt.Errorf("bot_info: empty open_id in response")
	}

	f.botInfoMu.Lock()
	f.botOpenID = result.Bot.OpenID
	f.botInfoMu.Unlock()
	// Upstream body could carry C1/bidi/newline bytes under a TLS MITM.
	slog.Info("feishu bot identity",
		"open_id", osutil.SanitizeForLog(result.Bot.OpenID, 64),
		"app_name", osutil.SanitizeForLog(result.Bot.AppName, 128))
	return nil
}

// isBotMentioned reports whether any mention targets this bot; when botOpenID
// is unknown any mention counts, so a degraded Start does not drop responses.
func (f *Feishu) isBotMentioned(count int, openIDAt func(i int) string) bool {
	f.botInfoMu.RLock()
	botID := f.botOpenID
	f.botInfoMu.RUnlock()
	if botID == "" {
		// Degraded: kick a rate-limited re-fetch so the open_id self-heals and
		// the next group mention matches strictly (#1009).
		if count > 0 {
			f.maybeRefreshBotInfo()
		}
		return count > 0
	}
	for i := 0; i < count; i++ {
		if openIDAt(i) == botID {
			return true
		}
	}
	return false
}

// mentionTexts maps each mention's key, its placeholder in the content, to
// what it reads as: "@name" for someone else, nothing for the bot. With
// botOpenID unknown the bot cannot be told apart, so all read as nothing.
func (f *Feishu) mentionTexts(mentions []*larkim.MentionEvent) map[string]string {
	f.botInfoMu.RLock()
	botID := f.botOpenID
	f.botInfoMu.RUnlock()
	texts := make(map[string]string, len(mentions))
	for _, m := range mentions {
		if m == nil || m.Key == nil || *m.Key == "" {
			continue
		}
		text := ""
		if botID != "" && m.Id != nil && larkcore.StringValue(m.Id.OpenId) != botID {
			if name := larkcore.StringValue(m.Name); name != "" {
				text = "@" + name
			}
		}
		texts[*m.Key] = text
	}
	return texts
}

// replaceMentions puts each mention's text in place of its key.
func replaceMentions(text string, texts map[string]string) string {
	// Longest first: "@_user_1" is a prefix of "@_user_10".
	keys := slices.SortedFunc(maps.Keys(texts), func(a, b string) int { return len(b) - len(a) })
	pairs := make([]string, 0, len(keys)*2)
	for _, k := range keys {
		pairs = append(pairs, k, texts[k])
	}
	return strings.TrimSpace(strings.NewReplacer(pairs...).Replace(text))
}

// commandAfterMentions drops the names a message opens with when a slash
// command follows them, which is only read at the very start.
func commandAfterMentions(text string, texts map[string]string) string {
	rest := text
	for {
		name := "" // the longest: one name can begin another
		for _, t := range texts {
			if len(t) > len(name) && strings.HasPrefix(rest, t) {
				name = t
			}
		}
		if name == "" {
			break
		}
		rest = strings.TrimSpace(rest[len(name):])
	}
	if strings.HasPrefix(rest, "/") {
		return rest
	}
	return text
}

// botInfoRefreshCooldown rate-limits the self-heal re-fetch: short enough to
// recover from a transient Start failure, long enough that a revoked app does
// not cost a per-message API call.
const botInfoRefreshCooldown = time.Minute

// maybeRefreshBotInfo kicks a rate-limited, singleflight-merged background
// re-fetch of the bot's open_id while isBotMentioned is degraded. Non-blocking;
// tracked on f.dispatch so Stop() waits for it.
func (f *Feishu) maybeRefreshBotInfo() {
	// nil only for directly-constructed test fixtures; no lifecycle to anchor to.
	if f.stopCtx == nil {
		return
	}
	now := time.Now().UnixNano()
	last := atomic.LoadInt64(&f.lastBotInfoFetchNs)
	// delta < 0 = NTP step backwards: re-anchor rather than wedge the cooldown.
	if delta := now - last; delta >= 0 && delta < int64(botInfoRefreshCooldown) {
		return
	}
	if !atomic.CompareAndSwapInt64(&f.lastBotInfoFetchNs, last, now) {
		return
	}
	// Stop() cancels stopCtx then waits on dispatch; an Add after the counter
	// drained would panic, so re-check cancellation after the CAS and before Go.
	if f.stopCtx.Err() != nil {
		return
	}
	f.dispatch.Go("feishu bot info refresh", func() {
		// Constant key: one bot identity per adapter.
		_, _, _ = f.botInfoSF.Do("bot_info", func() (any, error) {
			ctx, cancel := context.WithTimeout(f.stopCtx, 5*time.Second)
			defer cancel()
			if err := f.fetchBotInfo(ctx); err != nil {
				slog.Warn("feishu lazy bot info re-fetch failed — group mention filtering stays in 'any @' fallback",
					"err", err)
				return nil, err
			}
			slog.Info("feishu bot open_id self-healed via lazy re-fetch — group mentions now matched strictly")
			return nil, nil
		})
	})
}
