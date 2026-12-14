package chat

import (
	"context"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/providers"
)

// alitp-intl serves two lanes on one credential: the OpenAI-compatible
// endpoint (the registry BaseURL) and the Anthropic-shaped Messages endpoint
// (upstream registry/alitp-intl.js transports[] entry of format "claude").
// A /v1/messages request must be dialled on the Claude URL with the caller's
// Claude body and its own anthropic-version header, while a /v1/chat/completions
// request stays on the compatible-mode URL and is byte-identical to before.

type alitpLaneRecorder struct {
	path    string
	auth    string
	version string
	body    []byte
}

func (r *alitpLaneRecorder) handler(w http.ResponseWriter, req *http.Request) {
	r.path = req.URL.Path
	r.auth = req.Header.Get("Authorization")
	r.version = req.Header.Get("anthropic-version")
	r.body, _ = io.ReadAll(req.Body)
	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","model":"qwen4-max",` +
		`"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn",` +
		`"usage":{"input_tokens":1,"output_tokens":1}}`))
}

func (r *alitpLaneRecorder) reset() {
	r.path, r.auth, r.version, r.body = "", "", "", nil
}

func seedAlitpConn(t *testing.T, h *ChatHandler) *ConnectionData {
	t.Helper()
	data := map[string]any{"apiKey": "sk-alitp"}
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("encode connection data: %v", err)
	}
	q := `INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES (?, 'alitp-intl', 'apikey', 'Alitp', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`
	if _, err := h.Repo.RawDB().Exec(q, "conn-alitp", string(raw)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	_, connData, err := h.getBestConnection("alitp-intl", "conn-alitp", nil, "qwen4-max")
	if err != nil {
		t.Fatalf("getBestConnection(alitp-intl): %v", err)
	}
	return connData
}

// withAlitpRegistryHost points the registry's two alitp-intl endpoints at rec's
// test server and restores them afterwards. The lane under test is chosen from
// the registry, which is the shape a real Token Plan connection has: no baseUrl
// of its own, so both endpoints belong to the provider's own host.
func withAlitpRegistryHost(t *testing.T, rec *alitpLaneRecorder) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(rec.handler))
	original := providers.KnownProviders["alitp-intl"]
	t.Cleanup(func() { providers.KnownProviders["alitp-intl"] = original })
	patched := original
	patched.BaseURL = srv.URL + "/compatible-mode/v1/chat/completions"
	patched.ClaudeMessagesURL = srv.URL + "/apps/anthropic/v1/messages"
	providers.KnownProviders["alitp-intl"] = patched
	return srv
}

func TestAlitpClaudeTransport_LaneSelection(t *testing.T) {
	rec := &alitpLaneRecorder{}
	srv := withAlitpRegistryHost(t, rec)
	defer srv.Close()

	h, cleanup := setupHandlerForForward(t)
	defer cleanup()

	connData := seedAlitpConn(t, h)
	// The gateway re-serialises the body (key order is not preserved), so the
	// assertion is on the Claude wire shape: a top-level system field and no
	// OpenAI-only keys, which is what a converted body would fail.
	claudeBody := []byte(`{"model":"qwen4-max","max_tokens":16,"system":"be brief","messages":[{"role":"user","content":"hi"}]}`)

	// Claude lane: the /v1/messages endpoint the provider declares.
	rec.reset()
	out := httptest.NewRecorder()
	if err := h.tryForwardWithConnection(forwardRequestParams{
		Ctx: context.Background(), W: out, Provider: "alitp-intl", Model: "qwen4-max",
		ConnectionID: "conn-alitp", ConnData: connData,
		Body: claudeBody, Endpoint: "/v1/v1/messages",
	}); err != nil {
		t.Fatalf("claude lane forward: %v — body: %s", err, out.Body.String())
	}
	if rec.path != "/apps/anthropic/v1/messages" {
		t.Errorf("claude lane dialled %q, want /apps/anthropic/v1/messages", rec.path)
	}
	if rec.auth != "Bearer sk-alitp" {
		t.Errorf("claude lane Authorization = %q, want Bearer sk-alitp", rec.auth)
	}
	if rec.version != providers.AnthropicAPIVersion {
		t.Errorf("claude lane anthropic-version = %q, want %q", rec.version, providers.AnthropicAPIVersion)
	}
	var sent map[string]any
	if err := json.Unmarshal(rec.body, &sent); err != nil {
		t.Fatalf("claude lane body is not JSON: %v", err)
	}
	if sent["system"] != "be brief" {
		t.Errorf("claude lane body lost the top-level system field: %s", rec.body)
	}
	for _, key := range []string{"tools", "tool_choice", "stream_options"} {
		if _, present := sent[key]; present {
			t.Errorf("claude lane body carries OpenAI-only key %q: %s", key, rec.body)
		}
	}

	// OpenAI lane: unchanged, on the compatible-mode endpoint.
	rec.reset()
	out = httptest.NewRecorder()
	if err := h.tryForwardWithConnection(forwardRequestParams{
		Ctx: context.Background(), W: out, Provider: "alitp-intl", Model: "qwen4-max",
		ConnectionID: "conn-alitp", ConnData: connData,
		Body: claudeBody, Endpoint: "/v1/chat/completions",
	}); err != nil {
		t.Fatalf("openai lane forward: %v — body: %s", err, out.Body.String())
	}
	if rec.path != "/compatible-mode/v1/chat/completions" {
		t.Errorf("openai lane dialled %q, want /compatible-mode/v1/chat/completions", rec.path)
	}
	if rec.version != "" {
		t.Errorf("openai lane sent anthropic-version %q, want the header absent", rec.version)
	}
}

// TestAlitpClaudeTransport_Registry pins the data the lane selection reads, so
// a registry edit that drops the second endpoint fails here instead of silently
// sending Claude bodies to the compatible-mode route.
func TestAlitpClaudeTransport_Registry(t *testing.T) {
	cfg, ok := providers.KnownProviders["alitp-intl"]
	if !ok {
		t.Fatal("alitp-intl missing from KnownProviders")
	}
	if cfg.ClaudeMessagesURL != "https://token-plan.ap-southeast-1.maas.aliyuncs.com/apps/anthropic/v1/messages" {
		t.Errorf("ClaudeMessagesURL = %q", cfg.ClaudeMessagesURL)
	}
	if cfg.Format != "" {
		t.Errorf("Format = %q, want the OpenAI default so the existing lane is unchanged", cfg.Format)
	}
	// Isolation: a sibling Alibaba plan provider declares no second lane, so
	// nothing can route its traffic onto alitp-intl's Claude endpoint.
	// QwenCloud is not the sibling to check here — it now carries its own
	// Messages lane on its own host (upstream registry/qwencloud.js
	// transports[]), and both endpoints live in their provider's entry rather
	// than in a shared default.
	for _, sibling := range []string{"alims-intl", "alicode-intl", "alicode"} {
		if providers.KnownProviders[sibling].ClaudeMessagesURL != "" {
			t.Errorf("%s must not inherit alitp-intl's Claude endpoint", sibling)
		}
	}
}

// TestAlitpClaudeTransport_EffectiveCatalogLimits pins the resolved window the
// Claude lane serves: a floor value here would cap every request on the lane.
func TestAlitpClaudeTransport_EffectiveCatalogLimits(t *testing.T) {
	detail := providers.GetCapabilitiesDetailForModel("alitp-intl", "qwen4-max")
	if detail.ContextWindow != 1000000 || detail.MaxOutput != 393216 {
		t.Errorf("qwen4-max window = %d/%d, want 1000000/393216", detail.ContextWindow, detail.MaxOutput)
	}
}
