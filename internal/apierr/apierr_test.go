package apierr_test

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/naozhi/naozhi/internal/apierr"
)

func TestLocalize(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		input       string
		wantPrefix  string // if non-empty, expected prefix after localization
		passThrough bool   // true: output must equal input unchanged
	}{
		{
			name:       "rate_limit envelope",
			input:      "API Error: rate_limit_exceeded: Retry after 60s",
			wantPrefix: "⏱️ Claude API 调用过于频繁",
		},
		{
			name:       "overloaded envelope",
			input:      "API Error: overloaded_error: Overloaded",
			wantPrefix: "🌊 Claude 服务当前负载较高",
		},
		{
			name:       "invalid api key envelope",
			input:      "API Error: invalid_api_key",
			wantPrefix: "🔑 Claude API 密钥无效",
		},
		{
			name:       "credit balance envelope",
			input:      "API Error: Your credit balance is too low",
			wantPrefix: "💳 Claude API 额度已用尽",
		},
		{
			name:       "context length envelope",
			input:      "API Error: prompt is too long: 200000 tokens > 200000",
			wantPrefix: "📏 对话上下文已超出模型上限",
		},
		{
			name:       "timeout envelope",
			input:      "API Error: request timed out",
			wantPrefix: "⏱️ 连接 Claude API 超时",
		},
		{
			name:       "permission envelope with Anthropic code",
			input:      "API Error: permission_error: forbidden",
			wantPrefix: "🚫 Claude 拒绝了本次请求",
		},
		{
			name:       "the CLI's own timeout sentence",
			input:      "Request timed out. If the API is slow to answer, or a proxy or gateway holds responses, set API_TIMEOUT_MS above the limit in force (600000 by default).",
			wantPrefix: "⏱️ 连接 Claude API 超时",
		},
		{
			name:       "expired credential says what to do",
			input:      "API Error: Could not load AWS credentials · Could not load credentials from any providers. Check or refresh your AWS credentials and try again.",
			wantPrefix: "🔑 凭证已过期，请运行 mwinit",
		},
		{
			name:        "git tool output with 'forbidden' is NOT mis-localized",
			input:       "Error: git push: remote rejected — forbidden by branch protection",
			passThrough: true,
		},
		// GO-1 regression: tool stderr starting with "Error:" must NOT be
		// treated as an API-error envelope, even when the body contains
		// keywords like timeout/connection/network/authentication.
		{
			name:        "ssh connection timeout stderr passes through",
			input:       "Error: ssh: connect to host github.com port 22: Connection timed out",
			passThrough: true,
		},
		{
			name:        "git network error stderr passes through",
			input:       "Error: git clone: network error: connection reset",
			passThrough: true,
		},
		{
			name:        "git authentication failure stderr passes through",
			input:       "Error: authentication failed for 'https://github.com/user/repo'",
			passThrough: true,
		},
		{
			name:        "non-envelope prose containing rate limit passes through",
			input:       "Sure — here is how rate limits work in HTTP…",
			passThrough: true,
		},
		{
			name:        "empty string passes through",
			input:       "",
			passThrough: true,
		},
		{
			name:        "regular assistant reply passes through",
			input:       "Here is the analysis you requested.",
			passThrough: true,
		},
		// GO-1: a bare "Error:" prefix is no longer treated as an API
		// envelope. Anthropic rate-limit envelopes always carry the
		// canonical "API Error" prefix, which is still localized below.
		{
			name:        "error colon prefix with rate_limit passes through",
			input:       "Error: rate_limit_exceeded",
			passThrough: true,
		},
		{
			name:       "anthropic api error prefix rate_limit localized",
			input:      "Anthropic API Error: rate_limit_exceeded",
			wantPrefix: "⏱️ Claude API 调用过于频繁",
		},
		{
			name:        "long non-envelope reply passes through (prefix heuristic)",
			input:       strings.Repeat("This is a long normal reply. ", 500),
			passThrough: true,
		},
		// API-error envelope (exit 0) that cron success path would send to IM
		// if not localized — regression guard for ARCH-1.
		{
			name:       "cron success path API error envelope localized",
			input:      "API Error: overloaded_error: The API is temporarily overloaded (request_id: req_abc123, host: api-internal.anthropic.com)",
			wantPrefix: "🌊 Claude 服务当前负载较高",
		},
		// R20260601-GO-2: "authentication" narrowed to "authentication_error".
		// A proxy error merely containing the word "authentication" must NOT
		// be mis-localized as an API-key failure. It is still an "API Error:"
		// envelope, so it falls through to the generic default message (per
		// the SEC-2 hardening that no longer forwards the raw envelope) — the
		// key assertion is that it is NOT the 🔑 key-failure copy.
		{
			name:       "proxy authentication message is NOT mis-localized as key failure (R20260601-GO-2)",
			input:      "API Error: authentication required by proxy",
			wantPrefix: "⚠️ Claude API 返回了一个未识别的错误",
		},
		{
			name:       "authentication_error code is still localized (R20260601-GO-2)",
			input:      "API Error: authentication_error: invalid x-api-key",
			wantPrefix: "🔑 Claude API 密钥无效",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := apierr.Localize(tc.input)
			if tc.passThrough {
				if got != tc.input {
					t.Errorf("input should pass through unchanged\ninput = %q\ngot   = %q", tc.input, got)
				}
				return
			}
			if !strings.HasPrefix(got, tc.wantPrefix) {
				t.Errorf("expected prefix %q, got %q", tc.wantPrefix, got)
			}
			// Privacy contract: the raw error MUST NOT be appended to the
			// friendly reply. Operators retain it via slog.Warn only.
			if strings.Contains(got, "原始错误") {
				t.Errorf("localized output must not embed raw error text:\n%q", got)
			}
		})
	}
}

// capturingHandler is a minimal slog.Handler that collects all logged
// key-value pairs so tests can assert on log content without involving
// real log output.
// capturingHandler is shared via slog.SetDefault, so concurrent t.Parallel()
// tests (TestLocalize subtests + TestLocalizeDoesNotLogRawSecret) may log
// through it simultaneously. Guard the attrs slice with a mutex.
type capturingHandler struct {
	mu    sync.Mutex
	attrs []slog.Attr
}

func (h *capturingHandler) Enabled(_ context.Context, _ slog.Level) bool { return true }
func (h *capturingHandler) WithGroup(_ string) slog.Handler              { return h }
func (h *capturingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := &capturingHandler{attrs: append(h.attrs[:len(h.attrs):len(h.attrs)], attrs...)}
	return n
}
func (h *capturingHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	r.Attrs(func(a slog.Attr) bool {
		h.attrs = append(h.attrs, a)
		return true
	})
	return nil
}

// snapshot returns a copy of the captured attrs under lock for safe iteration.
func (h *capturingHandler) snapshot() []slog.Attr {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]slog.Attr(nil), h.attrs...)
}

// TestLocalizeDoesNotLogRawSecret verifies that slog.Warn inside Localize
// never records the raw envelope text, which may contain sk-ant- API keys,
// request_ids, or internal hostnames (R20260601-SEC-1).
func TestLocalizeDoesNotLogRawSecret(t *testing.T) {
	t.Parallel()

	// Install a capturing handler for the duration of this test.
	handler := &capturingHandler{}
	orig := slog.Default()
	slog.SetDefault(slog.New(handler))
	t.Cleanup(func() { slog.SetDefault(orig) })

	secret := "sk-ant-api03-supersecretkey12345"
	envelope := "API Error: invalid_api_key - " + secret + " (request_id: req_abc123, host: api-internal.anthropic.com)"

	got := apierr.Localize(envelope)

	// Return value must be the friendly message, not the raw envelope.
	if !strings.HasPrefix(got, "🔑") {
		t.Fatalf("expected friendly message, got %q", got)
	}

	// None of the logged attribute values must contain the secret or raw envelope.
	for _, attr := range handler.snapshot() {
		v := attr.Value.String()
		if strings.Contains(v, secret) {
			t.Errorf("slog attribute %q contains secret key: %q", attr.Key, v)
		}
		if strings.Contains(v, "request_id") {
			t.Errorf("slog attribute %q contains request_id: %q", attr.Key, v)
		}
		if strings.Contains(v, "api-internal") {
			t.Errorf("slog attribute %q contains internal hostname: %q", attr.Key, v)
		}
	}
}

// TestLocalizeError: text already known to be an error is localized without
// the "API Error" prefix for the unambiguous categories; timeout/network words
// and unrecognised text pass through with ok=false.
func TestLocalizeError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		input      string
		wantPrefix string // "" = must pass through unchanged with ok=false
	}{
		{"prompt too long", "Prompt is too long", "📏 对话上下文已超出模型上限"},
		{"credit balance", "Credit balance is too low", "💳 Claude API 额度已用尽"},
		{"overloaded", "Overloaded", "🌊 Claude 服务当前负载较高"},
		{"rate limit", "Rate limit reached for requests", "⏱️ Claude API 调用过于频繁"},
		{"envelope keeps unrecognised fallback", "API Error: 500 teapot", "⚠️ Claude API 返回了一个未识别的错误"},
		{"envelope timeout", "API Error: Request timed out", "⏱️ 连接 Claude API 超时"},
		{"bare timeout passes", "Bash tool timed out after 120s", ""},
		{"bare connection passes", "MCP server connection refused", ""},
		{"unrecognised passes", "Execution error", ""},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := apierr.LocalizeError(tt.input)
			if tt.wantPrefix == "" {
				if ok || got != tt.input {
					t.Errorf("LocalizeError(%q) = %q, %v; want input unchanged, false", tt.input, got, ok)
				}
				return
			}
			if !ok || !strings.HasPrefix(got, tt.wantPrefix) {
				t.Errorf("LocalizeError(%q) = %q, %v; want prefix %q, true", tt.input, got, ok, tt.wantPrefix)
			}
		})
	}
}

// TestClassifyError: the category agrees with LocalizeError on the same
// inputs, ok=false exactly where LocalizeError passes the text through.
func TestClassifyError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		input  string
		want   apierr.Kind
		wantOK bool
	}{
		{"Prompt is too long", apierr.KindContextLength, true},
		{"Credit balance is too low", apierr.KindQuota, true},
		{"Overloaded", apierr.KindOverloaded, true},
		{"Rate limit reached for requests", apierr.KindRateLimit, true},
		{"API Error: authentication_error: invalid x-api-key", apierr.KindAuth, true},
		{"API Error: permission_error: forbidden", apierr.KindPermission, true},
		{"API Error: 500 teapot", apierr.KindUnrecognized, true},
		{"API Error: Request timed out", apierr.KindTimeout, true},
		{"API Error: connection reset", apierr.KindNetwork, true},
		// What the Claude CLI words itself.
		{"API Error: Could not load AWS credentials · Could not load credentials from any providers. Check or refresh your AWS credentials and try again.", apierr.KindCredentialExpired, true},
		{"API Error: 400 Access to Anthropic models is not allowed from unsupported countries, regions, or territories. Please refer to https://www.anthropic.com/supported-countries for more information.", apierr.KindRegion, true},
		{"API Error: Opus 5.5's safeguards flagged this session (https://www.anthropic.com/legal/aup). You may be seeing this for the first time.", apierr.KindRefusal, true},
		{"API Error: Can't reach the API server — check your internet or DNS (ENOTFOUND)", apierr.KindNetwork, true},
		{"API Error: The response stopped arriving. The response above may be incomplete.", apierr.KindNetwork, true},
		{"API Error: Your computer went to sleep mid-response. The response above may be incomplete.", apierr.KindNetwork, true},
		{"Request timed out. If the API is slow to answer, or a proxy or gateway holds responses, set API_TIMEOUT_MS above the limit in force (600000 by default).", apierr.KindTimeout, true},
		// The same words in ordinary text are no API error.
		{"The log says could not load AWS credentials", apierr.KindUnrecognized, false},
		{"Anthropic refuses unsupported countries", apierr.KindUnrecognized, false},
		{"Its safeguards flagged the message", apierr.KindUnrecognized, false},
		{"npm: getaddrinfo ENOTFOUND registry", apierr.KindUnrecognized, false},
		{"The packets stopped arriving", apierr.KindUnrecognized, false},
		{"It printed: Request timed out. If the API is slow to answer, wait", apierr.KindUnrecognized, false},
		{"git push: forbidden", apierr.KindUnrecognized, false},
		// An answer may open with the words; the error's own punctuation
		// follows them.
		{"API Error (claude-opus-5-5): 400 unsupported countries", apierr.KindRegion, true},
		{"API Error 529 overloaded", apierr.KindOverloaded, true},
		{"API Error 的分类已改好：unsupported countries 归地区", apierr.KindUnrecognized, false},
		{"API Error (ENOTFOUND) 归网络", apierr.KindUnrecognized, false},
		{"API errors such as ENOTFOUND are retried", apierr.KindUnrecognized, false},
		{"Bash tool timed out after 120s", apierr.KindUnrecognized, false},
		{"MCP server connection refused", apierr.KindUnrecognized, false},
		{"Execution error", apierr.KindUnrecognized, false},
		{"  ", apierr.KindUnrecognized, false},
	}
	for _, tt := range tests {
		got, ok := apierr.ClassifyError(tt.input)
		if got != tt.want || ok != tt.wantOK {
			t.Errorf("ClassifyError(%q) = %v, %v; want %v, %v", tt.input, got, ok, tt.want, tt.wantOK)
		}
		if _, lok := apierr.LocalizeError(tt.input); lok != ok {
			t.Errorf("ClassifyError(%q) ok=%v but LocalizeError ok=%v", tt.input, ok, lok)
		}
	}
}

// TestKindClass: a Kind the health ledger names has its name; the others are
// "other", never empty.
func TestKindClass(t *testing.T) {
	t.Parallel()
	for k, want := range map[apierr.Kind]string{
		apierr.KindCredentialExpired: "credential_expired",
		apierr.KindTimeout:           "network",
		apierr.KindPermission:        "auth",
		apierr.KindOverloaded:        "other",
		apierr.KindUnrecognized:      "other",
	} {
		if got := k.Class(); got != want {
			t.Errorf("Kind %d Class() = %q, want %q", k, got, want)
		}
	}
}
