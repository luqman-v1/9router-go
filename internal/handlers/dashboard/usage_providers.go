package dashboard

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"io"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/proxy"
)

const usageHTTPTimeout = 15 * time.Second

// usageResult is a normalized provider usage response.
type usageResult struct {
	plan    string
	quotas  map[string]any
	message string
	extra   map[string]any
	// bare mirrors upstream handlers (e.g. qoder) that return {message}
	// with NO quotas key on error. Most handlers include quotas:{}.
	bare bool
}

func (r usageResult) toResponse() map[string]any {
	// Mirror upstream: the dashboard hides the quota table whenever a message
	// is set, so only attach a message when there are no quota rows.
	if len(r.quotas) > 0 {
		out := map[string]any{"plan": r.plan, "quotas": r.quotas}
		for k, v := range r.extra {
			out[k] = v
		}
		return out
	}
	if r.message != "" {
		out := map[string]any{"message": r.message}
		if !r.bare {
			out["quotas"] = map[string]any{}
		}
		if r.plan != "" {
			out["plan"] = r.plan
		}
		if len(r.quotas) > 0 {
			out["quotas"] = r.quotas
		}
		for k, v := range r.extra {
			out[k] = v
		}
		return out
	}
	out := map[string]any{"plan": r.plan, "quotas": map[string]any{}}
	for k, v := range r.extra {
		out[k] = v
	}
	return out
}

// fetchProviderUsage dispatches a live quota fetch for providers with a
// ported usage handler. Returns ok=false for unhandled providers (caller
// falls back to locks/antigravity paths).
func fetchProviderUsage(ctx context.Context, provider string, data map[string]any) (usageResult, bool) {
	accessToken, apiKey, psd := usageCreds(data)
	switch provider {
	case "cloudflare-ai":
		// Workers AI has no quota API: read today's neurons from GraphQL Analytics.
		return fetchCloudflareAiUsage(ctx, apiKey, psd), true
	case "deepseek":
		return fetchDeepseekUsage(ctx, apiKey), true
	case "deeprelay":
		return fetchDeepRelayUsage(ctx, apiKey), true
	case "groq":
		return fetchGroqUsage(ctx, apiKey), true
	case "commandcode", "commandcode-go", "commandcode-goat", "cmc-go", "cmc-goat":
		return fetchCommandCodeUsage(ctx, apiKey), true
	case "ollama":
		return fetchOllamaUsage(ctx, apiKey), true
	case "qoder":
		return fetchQoderUsage(ctx, firstNonEmptyStr(accessToken, apiKey)), true
	case "qoder-cn", "qoder-team":
		return fetchQoderUsageAt(ctx, firstNonEmptyStr(accessToken, apiKey), "https://openapi.qoder.com.cn/api/v2/quota/usage"), true
	case "codebuddy-intl":
		return fetchCodeBuddyIntlUsage(ctx, accessToken, apiKey), true
	// These upstreams publish no quota endpoint for third-party clients
	// (upstream decolua/9router 91c02d64, open-sse/services/usage.js). The
	// dashboard shows the message instead of a dead quota table.
	case "chatgpt":
		return usageResult{
			message: "OpenAI exposes no quota API for Sign in with ChatGPT. Check plan usage at https://chatgpt.com/settings/usage.",
			bare:    true,
		}, true
	case "workbuddy":
		return usageResult{
			message: "WorkBuddy publishes no usage endpoint for third-party clients.",
			bare:    true,
		}, true
	case "kiro":
		return fetchKiroUsage(ctx, kiroUsageToken(accessToken, apiKey, psd), psd), true
	case "grok-cli":
		return fetchGrokCliUsage(ctx, accessToken, psd), true
	case "cursor":
		return fetchCursorUsage(ctx, firstNonEmptyStr(accessToken, apiKey), psd), true
	case "codex":
		return fetchCodexUsageFor(ctx, firstNonEmptyStr(accessToken, apiKey), psdStr(psd, "chatgptAccountId")), true
	case "claude":
		return fetchClaudeUsage(ctx, firstNonEmptyStr(accessToken, apiKey)), true
	case "gemini-web":
		return fetchGeminiWebUsage(ctx, apiKey), true
	case "google-ai-plan":
		return fetchGoogleAiPlanUsage(ctx, accessToken), true
	case "opencode-zen":
		// OAuth (Console) connections carry the bearer on accessToken; API
		// keys still win (upstream decolua/9router 3fd1242 usage.js).
		return fetchOpenCodeZenUsage(ctx, firstNonEmptyStr(apiKey, accessToken), connectionBaseURL(data)), true
	case "free-pi":
		// GET {origin}/me/stats — the same endpoint the CLI's free_pi_usage
		// tool reads. free-pi reports credits, not dollars, so the handler maps
		// credits and tokens and leaves cost out rather than inventing a figure.
		return fetchFreePiUsage(ctx, firstNonEmptyStr(accessToken, apiKey), connectionBaseURL(data)), true
	case "freebuff":
		return fetchFreebuffUsage(ctx, firstNonEmptyStr(accessToken, apiKey, psdStr(psd, "authToken")), connectionBaseURL(data)), true
	case "opendesign":
		return fetchOpenDesignUsage(ctx, data), true
	case "minimax-code", "minimax-code-global":
		return fetchMiniMaxCodeUsage(ctx, provider, accessToken, psdStr(psd, "realUserID")), true
	case "zcode":
		return fetchZcodeUsage(ctx, firstNonEmptyStr(accessToken, apiKey), psdStr(psd, "deviceId")), true
	case "glm", "glm-cn":
		return fetchGLMUsage(ctx, provider, firstNonEmptyStr(apiKey, accessToken)), true
	case "clinepass", "cline-pass", "cp":
		// The same usage-limits route answers for a ClinePass API key (plain
		// Bearer) and a Cline OAuth WorkOS JWT (workos: + identity headers).
		return fetchClinePassUsage(ctx, accessToken, apiKey), true
	case "synthetic":
		return fetchSyntheticUsage(ctx, apiKey), true
	case "zed":
		return fetchZedUsage(ctx, firstNonEmptyStr(accessToken, apiKey), psd), true
	case "autoclaw":
		_, credDeviceID, credAppKey := autoclawSplitCredential(apiKey)
		deviceID := firstNonEmptyStr(psdStr(psd, "deviceId", "device_id"), credDeviceID)
		return fetchAutoclawUsage(ctx, accessToken, deviceID, firstNonEmptyStr(credAppKey, autoclawAppKey)), true
	default:
		return usageResult{}, false
	}
}

// usageCreds pulls the credential triple every usage fetcher starts from: the
// access token, the API key, and the provider-specific data map.
func usageCreds(data map[string]any) (accessToken, apiKey string, psd map[string]any) {
	if data == nil {
		return "", "", nil
	}
	accessToken, _ = data["accessToken"].(string)
	apiKey, _ = data["apiKey"].(string)
	if psd, ok := data["providerSpecificData"].(map[string]any); ok {
		return accessToken, apiKey, psd
	}
	return accessToken, apiKey, map[string]any{}
}

func psdStr(psd map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := psd[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// connectionBaseURL reports the endpoint a connection actually dials. The chat
// path reads it from ConnectionData.BaseURL, which is hydrated from either the
// top-level baseUrl or providerSpecificData.baseUrl depending on how the
// connection was written.
func connectionBaseURL(data map[string]any) string {
	if data == nil {
		return ""
	}
	if v := usageStr(data["baseUrl"]); v != "" {
		return v
	}
	if psd, ok := data["providerSpecificData"].(map[string]any); ok {
		return usageStr(psd["baseUrl"])
	}
	return ""
}

func usageGet(ctx context.Context, rawURL string, headers map[string]string) (int, http.Header, []byte, error) {
	return usageDo(ctx, http.MethodGet, rawURL, headers, nil)
}

func usagePost(ctx context.Context, rawURL string, payload map[string]any, headers map[string]string) (int, map[string]any, error) {
	var body []byte
	if payload != nil {
		body, _ = json.Marshal(payload)
	}
	status, _, out, err := usageDo(ctx, http.MethodPost, rawURL, headers, body)
	if err != nil {
		return 0, nil, err
	}
	return status, usageJSON(out), nil
}

// usageHTTPClient is the shared sender for every dashboard usage fetch.
//
// It wraps the environment transport in proxy.FallbackTransport for the same
// reason the chat path does (internal/proxy/fallback_transport.go): a sandbox
// or corporate HTTP(S)_PROXY refuses the CONNECT tunnel to several provider
// hosts with 403 Forbidden, and Go renders that refusal as a transport error
// (`Get "https://…": Forbidden`) rather than a status code. Bare
// http.DefaultClient has no direct-connection fallback, so those fetchers failed
// on hosts that chat traffic reaches fine. Sharing one client fixes them all at
// the sender instead of one provider at a time.
var usageHTTPClient = &http.Client{Transport: proxy.NewFallbackTransport(http.DefaultTransport)}

// usageUserAgent is sent when a fetcher does not set its own, so a request does
// not announce Go's default "Go-http-client/1.1" to WAF-fronted hosts. Fetchers
// that already set one (grok-cli, antigravity) keep theirs.
const usageUserAgent = "9router-go"

func usageDo(ctx context.Context, method, rawURL string, headers map[string]string, body []byte) (int, http.Header, []byte, error) {
	return usageDoWithClient(ctx, usageHTTPClient, method, rawURL, headers, body)
}

// usageDoWithClient is usageDo over a caller-scoped client, so a connection
// bound to a proxy pool is read through that pool instead of the shared
// direct client.
func usageDoWithClient(ctx context.Context, client *http.Client, method, rawURL string, headers map[string]string, body []byte) (int, http.Header, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, usageHTTPTimeout)
	defer cancel()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return 0, nil, nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", usageUserAgent)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, resp.Header, out, err
}

func usageJSON(out []byte) map[string]any {
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil || m == nil {
		return nil
	}
	return m
}

func usageNum(v any, fallback float64) float64 {
	if f, ok := usageFiniteNum(v); ok {
		return f
	}
	return fallback
}

func usageFiniteNum(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		if !math.IsNaN(n) && !math.IsInf(n, 0) {
			return n, true
		}
	case float32:
		f := float64(n)
		if !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f, true
		}
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case string:
		if s := strings.TrimSpace(n); s != "" {
			if f, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
				return f, true
			}
		}
	case map[string]any:
		// protobuf-json {val: n} envelope.
		if _, ok := n["val"]; ok {
			return usageFiniteNum(n["val"])
		}
	}
	return 0, false
}

func usageStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// usageResetTime mirrors upstream parseResetTime: unix s/ms, numeric strings,
// ISO strings → RFC3339, else "".
func usageResetTime(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) {
			return ""
		}
		ms := t
		if ms < 1e12 {
			ms *= 1000
		}
		return time.UnixMilli(int64(ms)).UTC().Format(time.RFC3339)
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return ""
		}
		if matched, _ := regexp.MatchString(`^\d+$`, s); matched {
			if n, err := strconv.ParseFloat(s, 64); err == nil {
				return usageResetTime(n)
			}
			return ""
		}
		if tm, err := time.Parse(time.RFC3339, s); err == nil {
			return tm.UTC().Format(time.RFC3339)
		}
		if tm, err := time.Parse("2006-01-02T15:04:05.999999999Z07:00", s); err == nil {
			return tm.UTC().Format(time.RFC3339)
		}
		// Naive datetimes (e.g. CodeBuddy "2026-09-30 23:59:59") parse in the
		// server-local zone — mirroring JS new Date(str) in parseResetTime.
		for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02"} {
			if tm, err := time.ParseInLocation(layout, s, time.Local); err == nil {
				return tm.UTC().Format(time.RFC3339)
			}
		}
		return ""
	default:
		return ""
	}
}

func usageQuota(used, total float64, resetAt string) map[string]any {
	used = math.Max(0, used)
	total = math.Max(0, total)
	q := map[string]any{"used": used, "total": total, "resetAt": nil, "unlimited": false}
	if resetAt != "" {
		q["resetAt"] = resetAt
	}
	if total > 0 {
		q["remainingPercentage"] = math.Max(0, total-used) / total * 100
	} else {
		q["remainingPercentage"] = 0
	}
	return q
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
