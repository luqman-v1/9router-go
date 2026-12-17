package chat

import (
	json "9router/proxy/internal/fastjson"
	"net/http"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/providers"
)

// claudeResetClampSkewMs is the slack the max-window assertion allows. The
// clamp is computed against the implementation's own clock reading, which is a
// few milliseconds after the test's, and the two reads straddling a millisecond
// boundary used to fail the assertion for no behavioural reason (flaky under
// -race, where every read is slower).
const claudeResetClampSkewMs = 50

// RED-first suite for the remaining upstream delta of decolua/9router 85e9243f
// ("fix(claude): align OAuth fingerprint and request shaping with the CLI").
// Every symbol referenced here is undefined on a pristine origin/main, so the
// package does not compile there; the behavioural cases fail too.

func TestXXHash64(t *testing.T) {
	cases := []struct {
		name string
		in   string
		seed uint64
		want uint64
	}{
		{"empty", "", 0, 0xEF46DB3751D8E999},
		{"three bytes", "abc", 0, 0x44BC2CF5AD770999},
		{"five bytes", "hello", 0, 0x26C7827D889F6DA3},
		{"forty bytes exercises the four-accumulator branch", "the quick brown fox jumps over lazy", 0, 0xA229DD77938E153C},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := xxHash64Bytes([]byte(tc.in), tc.seed); got != tc.want {
				t.Errorf("xxHash64Bytes(%q, %#x) = %#x, want %#x", tc.in, tc.seed, got, tc.want)
			}
		})
	}
}

func TestComputeClaudeBuildHash(t *testing.T) {
	cases := []struct {
		name    string
		text    string
		version string
		want    string
	}{
		{"samples positions 4, 7, 20 of the first user text", "hello world", "2.1.337", "576"},
		{"a short text substitutes 0x30 for missing positions", "", "2.1.337", "089"},
		{"still substitutes past the end", "hi", "2.1.337", "089"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := computeClaudeBuildHash(tc.text, tc.version); got != tc.want {
				t.Errorf("computeClaudeBuildHash(%q, %q) = %q, want %q", tc.text, tc.version, got, tc.want)
			}
		})
	}
}

func TestExtractFirstUserMessageText(t *testing.T) {
	body := []byte(`{"messages":[
		{"role":"assistant","content":"skip me"},
		{"role":"user","content":[{"type":"text","text":"<system-reminder>x</system-reminder>"},{"type":"text","text":"the real first question"}]}]}`)
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got := extractFirstUserMessageText(req); got != "the real first question" {
		t.Errorf("extractFirstUserMessageText = %q, want the first non-reminder user text", got)
	}

	var stringContent map[string]any
	if err := json.Unmarshal([]byte(`{"messages":[{"role":"user","content":"plain"}]}`), &stringContent); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got := extractFirstUserMessageText(stringContent); got != "plain" {
		t.Errorf("string content: got %q, want %q", got, "plain")
	}

	var none map[string]any
	if err := json.Unmarshal([]byte(`{"messages":[]}`), &none); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got := extractFirstUserMessageText(none); got != "" {
		t.Errorf("no user turn: got %q, want empty", got)
	}
}

func TestComputeClaudeCCH(t *testing.T) {
	// The view is computed with map members sorted (deterministic marshal),
	// which is the serialization the final body is signed over.
	body := map[string]any{
		"max_tokens": 4096,
		"messages":   []any{map[string]any{"content": "hello", "role": "user"}},
		"model":      "claude-opus-5-5",
		"system": []any{map[string]any{
			"text": "x-anthropic-billing-header: cc_version=2.1.337.576; cc_entrypoint=cli; cch=00000;",
			"type": "text",
		}},
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	want := "2b920"
	if got := computeClaudeCCH(raw); got != want {
		t.Errorf("computeClaudeCCH = %q, want %q\nview: %s", got, want, raw)
	}

	// The model string is emptied and max_tokens removed before hashing, so a
	// different model or a different token budget over the same conversation
	// yields the same cch.
	body["model"] = "claude-sonnet-4-5"
	delete(body, "max_tokens")
	raw2, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if got := computeClaudeCCH(raw2); got != want {
		t.Errorf("cch must be model/max_tokens invariant: got %q, want %q", got, want)
	}
}

func TestSignClaudeBillingReplacesPlaceholder(t *testing.T) {
	var req map[string]any
	if err := json.Unmarshal([]byte(`{"model":"claude-opus-5-5","max_tokens":1024,
		"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.337.576; cc_entrypoint=cli; cch=00000;"}],
		"messages":[{"role":"user","content":"hi"}]}`), &req); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	signClaudeBilling(req)
	text := billingTextOf(t, req)
	if !strings.Contains(text, "cch=45d07;") {
		t.Errorf("signed billing = %q, want the computed cch=45d07", text)
	}
	if !strings.HasPrefix(text, "x-anthropic-billing-header: cc_version=2.1.337.576; cc_entrypoint=cli; ") {
		t.Errorf("billing prologue rewritten: %q", text)
	}

	// A body with no billing text is untouched.
	var none map[string]any
	if err := json.Unmarshal([]byte(`{"system":[]}`), &none); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	signClaudeBilling(none)
	if len(none["system"].([]any)) != 0 {
		t.Errorf("signClaudeBilling invented a system block: %v", none["system"])
	}
}

func TestIsOfficialAnthropicBase(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"", true},
		{"https://api.anthropic.com", true},
		{"https://api.anthropic.com:443", true},
		{"http://api.anthropic.com", false},
		{"https://api.anthropic.com:8443", false},
		{"https://proxy.example.com/anthropic", false},
		{"https://api.anthrop.com.evil.com", false},
		{"not a url", false},
	}
	for _, tc := range cases {
		if got := isOfficialAnthropicBase(tc.in); got != tc.want {
			t.Errorf("isOfficialAnthropicBase(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestDetectClaudeCodeRequest(t *testing.T) {
	native := http.Header{}
	native.Set("User-Agent", "claude-cli/2.1.337 (external, cli)")
	native.Set("X-App", "cli")
	native.Set("Anthropic-Beta", "claude-code-20250219,oauth-2025-04-20")

	var withUserID map[string]any
	if err := json.Unmarshal([]byte(`{"metadata":{"user_id":"{\"device_id\":\"d\",\"account_uuid\":\"a\",\"session_id\":\"s\"}"}}`), &withUserID); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	d := detectClaudeCodeRequest(native, withUserID)
	if !d.Confirmed || !d.Native || !d.HasClaudeCodeBeta || d.Entrypoint != "cli" {
		t.Errorf("native Claude Code request not confirmed: %+v", d)
	}

	// A non-native entrypoint never confirms, whatever else it carries.
	sdk := http.Header{}
	sdk.Set("User-Agent", "claude-cli/2.1.337 (external, some-ide)")
	sdk.Set("X-App", "cli")
	sdk.Set("Anthropic-Beta", "claude-code-20250219")
	if got := detectClaudeCodeRequest(sdk, withUserID); got.Confirmed {
		t.Errorf("non-native entrypoint confirmed: %+v", got)
	}

	// A plain OpenAI client is never Claude Code.
	plain := http.Header{}
	plain.Set("User-Agent", "openai-python/1.0")
	if got := detectClaudeCodeRequest(plain, nil); got.Confirmed {
		t.Errorf("plain client confirmed: %+v", got)
	}
}

func TestSelectClaudeBeta(t *testing.T) {
	plain := func() map[string]any {
		var m map[string]any
		if err := json.Unmarshal([]byte(`{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hi"}]}`), &m); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		return m
	}

	t.Run("oauth heavy agent profile", func(t *testing.T) {
		var heavy map[string]any
		if err := json.Unmarshal([]byte(`{"model":"claude-opus-5-5","messages":[{"role":"user","content":"hi"}]}`), &heavy); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		got := selectClaudeBeta("claude-opus-5-5", heavy, claudeBetaOptions{OAuth: true, FirstParty: true})
		for _, flag := range []string{
			"claude-code-20250219", "oauth-2025-04-20", "interleaved-thinking-2025-05-14",
			"thinking-token-count-2026-05-13", "context-management-2025-06-27",
			"mid-conversation-tool-changes-2026-07-01", "inline-tools-2026-09-15",
			"advisor-tool-2026-03-01", "advanced-tool-use-2025-11-20", "effort-2025-11-24",
			"extended-cache-ttl-2025-04-11",
		} {
			if !betaHasFlag(got, flag) {
				t.Errorf("heavy-agent profile missing %s: %s", flag, got)
			}
		}
		if betaHasFlag(got, "fast-mode-2026-02-01") {
			t.Errorf("fast-mode is body-conditional, not a default: %s", got)
		}
	})

	t.Run("first party keeps the oauth beta right after claude-code", func(t *testing.T) {
		got := selectClaudeBeta("claude-sonnet-4-5", plain(), claudeBetaOptions{OAuth: true, FirstParty: true})
		want := "claude-code-20250219,oauth-2025-04-20,interleaved-thinking-2025-05-14,thinking-token-count-2026-05-13,context-management-2025-06-27,mid-conversation-tool-changes-2026-07-01,inline-tools-2026-09-15,advisor-tool-2026-03-01,advanced-tool-use-2025-11-20,effort-2025-11-24,extended-cache-ttl-2025-04-11"
		if got != want {
			t.Errorf("sonnet oauth profile = %q, want %q", got, want)
		}
	})

	t.Run("mid conversation system turn adds the beta", func(t *testing.T) {
		var body map[string]any
		if err := json.Unmarshal([]byte(`{"model":"claude-sonnet-4-5","system":"be brief",
			"messages":[{"role":"user","content":"hi"},{"role":"system","content":"reminder"}]}`), &body); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		got := selectClaudeBeta("claude-sonnet-4-5", body, claudeBetaOptions{FirstParty: true})
		if !betaHasFlag(got, "mid-conversation-system-2026-04-07") {
			t.Errorf("mid-conversation body missing the beta: %s", got)
		}
	})

	t.Run("1m suffix opt-in", func(t *testing.T) {
		got := selectClaudeBeta("claude-sonnet-4-5[1m]", plain(), claudeBetaOptions{})
		if !betaHasFlag(got, "context-1m-2025-08-07") {
			t.Errorf("1m model missing the beta: %s", got)
		}
	})

	t.Run("body flags reach the profile", func(t *testing.T) {
		var body map[string]any
		if err := json.Unmarshal([]byte(`{"model":"claude-sonnet-4-5","speed":"fast","thinking":{"type":"enabled","display":"updates"}}`), &body); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		got := selectClaudeBeta("claude-sonnet-4-5", body, claudeBetaOptions{})
		for _, flag := range []string{"fast-mode-2026-02-01", "thinking-display-updates-2026-08-18"} {
			if !betaHasFlag(got, flag) {
				t.Errorf("body %q missing the beta %s: %s", flag, flag, got)
			}
		}
	})

	t.Run("a confirmed native client keeps its own list; a contradicted redact-thinking moves to the tail", func(t *testing.T) {
		var body map[string]any
		if err := json.Unmarshal([]byte(`{"model":"claude-sonnet-4-5","thinking":{"type":"enabled","display":"updates"}}`), &body); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		client := "claude-code-20250219,oauth-2025-04-20,redact-thinking-2026-02-12,some-future-beta"
		got := selectClaudeBeta("claude-sonnet-4-5", body, claudeBetaOptions{OAuth: true, ClientBeta: client, FirstParty: true})
		for _, flag := range []string{"claude-code-20250219", "oauth-2025-04-20", "some-future-beta"} {
			if !betaHasFlag(got, flag) {
				t.Errorf("caller's flag %s dropped: %s", flag, got)
			}
		}
		// The profile flags are assembled before the caller's own list is
		// appended, so a contradicted redact-thinking lands at the tail
		// rather than ahead of the profile (upstream selectClaudeBeta).
		if strings.Index(got, "redact-thinking-2026-02-12") < strings.Index(got, "effort-2025-11-24") {
			t.Errorf("redact-thinking ahead of the profile flags: %s", got)
		}
	})
}

func TestSanitizeClaudeRequestParams(t *testing.T) {
	t.Run("top_p goes next to temperature and while thinking is low", func(t *testing.T) {
		var body map[string]any
		if err := json.Unmarshal([]byte(`{"model":"claude-sonnet-4-5","temperature":0.4,"top_p":0.9,"thinking":{"type":"enabled"}}`), &body); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		sanitizeClaudeRequestParams(body, "claude")
		if _, ok := body["top_p"]; ok {
			t.Errorf("top_p must be dropped next to temperature: %v", body["top_p"])
		}
		if _, ok := body["thinking"]; !ok {
			t.Error("thinking dropped for no reason")
		}
	})

	t.Run("a healthy top_p survives", func(t *testing.T) {
		var body map[string]any
		if err := json.Unmarshal([]byte(`{"model":"claude-sonnet-4-5","top_p":0.99,"thinking":{"type":"enabled"}}`), &body); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		sanitizeClaudeRequestParams(body, "claude")
		if body["top_p"] != 0.99 {
			t.Errorf("top_p 0.99 with thinking must survive: %v", body["top_p"])
		}
	})

	t.Run("forced tool choice while thinking is on downgrades a model that cannot turn thinking off to auto", func(t *testing.T) {
		var body map[string]any
		if err := json.Unmarshal([]byte(`{"model":"claude-opus-5-5","tool_choice":{"type":"tool","name":"Bash"},"thinking":{"type":"adaptive"}}`), &body); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		sanitizeClaudeRequestParams(body, "claude")
		tc, _ := body["tool_choice"].(map[string]any)
		if tc == nil || tc["type"] != "auto" {
			t.Errorf("tool_choice = %v, want auto", body["tool_choice"])
		}
		if _, ok := body["thinking"]; !ok {
			t.Error("thinking must stay on a model that cannot switch it off")
		}
	})

	t.Run("forced tool choice while thinking is on drops thinking on a model that can switch it off", func(t *testing.T) {
		var body map[string]any
		if err := json.Unmarshal([]byte(`{"model":"claude-sonnet-4-5","tool_choice":{"type":"tool","name":"Bash"},"thinking":{"type":"enabled"}}`), &body); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		sanitizeClaudeRequestParams(body, "claude")
		if _, ok := body["thinking"]; ok {
			t.Errorf("thinking must be dropped for this turn: %v", body["thinking"])
		}
		tc, _ := body["tool_choice"].(map[string]any)
		if tc == nil || tc["type"] != "tool" {
			t.Errorf("tool_choice = %v, want the pin kept", body["tool_choice"])
		}
	})

	t.Run("top_k is always dropped", func(t *testing.T) {
		var body map[string]any
		if err := json.Unmarshal([]byte(`{"model":"claude-sonnet-4-5","top_k":40}`), &body); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		sanitizeClaudeRequestParams(body, "claude")
		if _, ok := body["top_k"]; ok {
			t.Errorf("top_k must be dropped: %v", body["top_k"])
		}
	})
}

func TestIsUnifiedRateLimitRejection(t *testing.T) {
	h := func(kv ...string) http.Header {
		out := http.Header{}
		for i := 0; i+1 < len(kv); i += 2 {
			out.Set(kv[i], kv[i+1])
		}
		return out
	}
	allowed := h("anthropic-ratelimit-unified-status", "allowed")
	if isUnifiedRateLimitRejection(allowed) {
		t.Error("an allowed unified status is not a rejection")
	}
	if !isUnifiedRateLimitRejection(h("anthropic-ratelimit-unified-status", "rejected")) {
		t.Error("a rejected unified status is a rejection")
	}
	if !isUnifiedRateLimitRejection(h("anthropic-ratelimit-unified-5h-status", "rejected")) {
		t.Error("a rejected 5h window is a rejection")
	}
	// An overage-only rejection leaves the shared windows allowed: the
	// credential is healthy for ordinary traffic.
	overage := h(
		"anthropic-ratelimit-unified-status", "rejected",
		"anthropic-ratelimit-unified-5h-status", "allowed_warning",
		"anthropic-ratelimit-unified-7d-status", "allowed",
		"anthropic-ratelimit-unified-overage-status", "rejected",
	)
	if isUnifiedRateLimitRejection(overage) {
		t.Error("an overage-only rejection must not cool a healthy window down")
	}
}

func TestParseClaudeResetMs(t *testing.T) {
	// An RFC3339 reset inside the window is read exactly; a fixed instant
	// would race the 7d+1h clamp as the clock moves.
	future := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	rejected := http.Header{}
	rejected.Set("anthropic-ratelimit-unified-status", "rejected")
	rejected.Set("anthropic-ratelimit-unified-7d-status", "rejected")
	rejected.Set("anthropic-ratelimit-unified-7d-reset", future.Format(time.RFC3339))
	got, ok := parseClaudeResetMs(rejected)
	want := future.UnixMilli()
	if !ok || got != want {
		t.Errorf("parseClaudeResetMs(RFC3339) = %d, %v; want %d, true", got, ok, want)
	}

	relative := http.Header{}
	relative.Set("anthropic-ratelimit-unified-status", "rejected")
	relative.Set("anthropic-ratelimit-unified-5h-status", "rejected")
	relative.Set("anthropic-ratelimit-unified-5h-reset", "120")
	reset, ok := parseClaudeResetMs(relative)
	if !ok {
		t.Fatal("relative reset seconds not parsed")
	}
	nowMs := time.Now().UnixMilli()
	if reset < nowMs+60*1000 || reset > nowMs+180*1000 {
		t.Errorf("relative reset far from 120s: %d (now %d)", reset, nowMs)
	}

	// The window is capped at 7d + 1h even when the reset names 2100.
	absurd := http.Header{}
	absurd.Set("anthropic-ratelimit-unified-status", "rejected")
	absurd.Set("anthropic-ratelimit-unified-reset", "4102444800") // unix seconds, year 2100
	_, ok = parseClaudeResetMs(absurd)
	capped, ok2 := parseClaudeResetMs(absurd)
	if !ok || !ok2 {
		t.Fatal("unix-seconds reset not parsed")
	}
	if capped > nowMs+int64(maxClaudeRateLimitWindowMs)+claudeResetClampSkewMs || capped <= nowMs {
		t.Errorf("reset not clamped to the max window: %d (now %d)", capped, nowMs)
	}
}

func TestClassifyClaudeError(t *testing.T) {
	t.Run("a transport reset is request scoped", func(t *testing.T) {
		v := classifyClaudeError(http.StatusBadGateway, `{"error":{"message":"socket hang up"}}`, nil)
		if v == nil || !v.RequestScoped || v.ErrorScope != "transport" {
			t.Errorf("502 transport = %+v, want request-scoped transport", v)
		}
	})
	t.Run("a unified quota rejection is account scoped with a reset", func(t *testing.T) {
		h := http.Header{}
		h.Set("anthropic-ratelimit-unified-status", "rejected")
		h.Set("anthropic-ratelimit-unified-7d-status", "rejected")
		h.Set("anthropic-ratelimit-unified-7d-reset", time.Now().Add(2*time.Hour).UTC().Truncate(time.Second).Format(time.RFC3339))
		v := classifyClaudeError(http.StatusTooManyRequests, `{"error":{"type":"rate_limit_error"}}`, h)
		if v == nil || v.RequestScoped || v.ErrorScope != "quota" || v.ResetsAtMs <= time.Now().UnixMilli() {
			t.Errorf("429 unified = %+v, want account-scoped quota with the exact reset", v)
		}
		if v.CooldownMs < 1000 {
			t.Errorf("cooldown %d must be at least 1s", v.CooldownMs)
		}
	})
	t.Run("a model-level fast-request rejection is request scoped", func(t *testing.T) {
		v := classifyClaudeError(http.StatusTooManyRequests, `{"error":{"message":"fast request rejected for this model"}}`, nil)
		if v == nil || !v.RequestScoped {
			t.Errorf("model 429 = %+v, want request-scoped", v)
		}
	})
	t.Run("anything else falls through to the generic rules", func(t *testing.T) {
		if v := classifyClaudeError(http.StatusInternalServerError, "boom", nil); v != nil {
			t.Errorf("500 = %+v, want nil", v)
		}
		if v := classifyClaudeError(http.StatusBadRequest, "bad request", nil); v != nil {
			t.Errorf("400 = %+v, want nil", v)
		}
	})
}

func TestApplyClaudeFingerprintHeaders(t *testing.T) {
	client := http.Header{}
	client.Set("User-Agent", "claude-cli/2.1.337 (external, cli)")
	client.Set("X-App", "cli")
	client.Set("Anthropic-Beta", "claude-code-20250219")
	client.Set("X-Client-Request-Id", "req-123")
	client.Set("X-Claude-Code-Agent-Id", "agent-9")

	var body map[string]any
	if err := json.Unmarshal([]byte(`{"model":"claude-opus-5-5","metadata":{"user_id":"claude:abc"}}`), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	dst := map[string]string{}
	applyClaudeFingerprintHeaders(dst, client, body)
	if dst["X-Stainless-Arch"] == "" || dst["X-Stainless-Os"] == "" {
		t.Errorf("stainless platform pair missing: %v", dst)
	}
	if dst["x-client-request-id"] != "req-123" {
		t.Errorf("x-client-request-id = %q, want the client's own id forwarded", dst["x-client-request-id"])
	}
	if dst["x-claude-code-agent-id"] != "agent-9" {
		t.Errorf("x-claude-code-agent-id = %q, want the client's own id forwarded", dst["x-claude-code-agent-id"])
	}

	// A non-Claude-Code client must not have device identity forwarded.
	plain := http.Header{}
	plain.Set("User-Agent", "curl/8.0")
	dst2 := map[string]string{}
	applyClaudeFingerprintHeaders(dst2, plain, nil)
	if dst2["x-client-request-id"] != "" {
		t.Errorf("device identity leaked to a plain client: %v", dst2)
	}
	if dst2["X-Stainless-Arch"] == "" {
		t.Error("the stainless platform pair is sent on every claude request")
	}
}

func TestBuildClaudeBillingText(t *testing.T) {
	var req map[string]any
	if err := json.Unmarshal([]byte(`{"model":"claude-opus-5-5","messages":[{"role":"user","content":"hello world"}]}`), &req); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	got := buildClaudeBillingText(req, "2.1.337")
	want := "x-anthropic-billing-header: cc_version=2.1.337.576; cc_entrypoint=cli; cch=00000;"
	if got != want {
		t.Errorf("buildClaudeBillingText = %q, want %q", got, want)
	}
}

func TestClaudeEntrypointConstant(t *testing.T) {
	// The registry UA and the billing entrypoint must name the same entrypoint
	// as the CLI (upstream CLAUDE_CODE_ENTRYPOINT).
	if claudeEntrypoint != "cli" {
		t.Errorf("claudeEntrypoint = %q, want cli", claudeEntrypoint)
	}
	cfg, ok := providers.KnownProviders["claude"]
	if !ok {
		t.Fatal("claude provider missing from the registry")
	}
	ua := cfg.StaticHeaders["User-Agent"]
	if !strings.HasSuffix(ua, "(external, cli)") {
		t.Errorf("registry UA = %q, want the cli entrypoint", ua)
	}
	if !strings.HasPrefix(ua, "claude-cli/2.1.337") {
		t.Errorf("registry UA = %q, want claude-cli/2.1.337", ua)
	}
	beta := cfg.StaticHeaders["Anthropic-Beta"]
	wantBeta := "claude-code-20250219,interleaved-thinking-2025-05-14,context-management-2025-06-27,per-turn-control-2026-07-01,mid-conversation-tool-changes-2026-07-01,inline-tools-2026-09-15,advisor-tool-2026-03-01,thinking-token-count-2026-05-13,advanced-tool-use-2025-11-20,effort-2025-11-24"
	if beta != wantBeta {
		t.Errorf("registry Anthropic-Beta = %q,\nwant %q", beta, wantBeta)
	}
	if cfg.StaticHeaders["X-Stainless-Helper-Method"] != "" {
		t.Error("X-Stainless-Helper-Method must be gone (CLI no longer sends it)")
	}
	if cfg.StaticHeaders["X-Stainless-Runtime-Version"] != "v26.12.1" {
		t.Errorf("X-Stainless-Runtime-Version = %q, want v26.12.1", cfg.StaticHeaders["X-Stainless-Runtime-Version"])
	}
	if cfg.StaticHeaders["X-Stainless-Package-Version"] != "0.128.0" {
		t.Errorf("X-Stainless-Package-Version = %q, want 0.128.0", cfg.StaticHeaders["X-Stainless-Package-Version"])
	}
}

func TestDefaultClaudeCLIVersion(t *testing.T) {
	if defaultClaudeCLIVersion != "2.1.337" {
		t.Errorf("defaultClaudeCLIVersion = %q, want 2.1.337", defaultClaudeCLIVersion)
	}
}

// --- test helpers ---

func betaHasFlag(header, flag string) bool {
	for _, f := range strings.Split(header, ",") {
		if strings.TrimSpace(f) == flag {
			return true
		}
	}
	return false
}

func billingTextOf(t *testing.T, req map[string]any) string {
	t.Helper()
	sys, ok := req["system"].([]any)
	if !ok || len(sys) == 0 {
		t.Fatalf("no system blocks: %v", req["system"])
	}
	for _, block := range sys {
		if m, ok := block.(map[string]any); ok {
			if text, ok := m["text"].(string); ok && strings.HasPrefix(text, "x-anthropic-billing-header:") {
				return text
			}
		}
	}
	t.Fatalf("no billing block in %v", sys)
	return ""
}
