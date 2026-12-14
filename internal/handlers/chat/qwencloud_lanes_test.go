package chat

import (
	"context"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/translator"
)

// QwenCloud serves three lanes on one key (upstream registry/qwencloud.js
// transports[]): the OpenAI-compatible chat endpoint the registry entry
// declares, the Anthropic-shaped Messages endpoint a /v1/messages caller is
// forwarded on untouched, and the Responses endpoint a /v1/responses caller is
// forwarded on untouched. Each lane is chosen per request from the client's own
// wire, so none of the three is ever fed another's body.

type qwencloudLaneRecorder struct {
	path        string
	authz       string
	apiKeyHead  string
	version     string
	body        []byte
	contentType string
}

func (r *qwencloudLaneRecorder) handler(w http.ResponseWriter, req *http.Request) {
	r.path = req.URL.Path
	r.authz = req.Header.Get("Authorization")
	r.apiKeyHead = req.Header.Get("x-api-key")
	r.version = req.Header.Get("anthropic-version")
	r.contentType = req.Header.Get("Content-Type")
	r.body, _ = io.ReadAll(req.Body)
	w.Header().Set("Content-Type", "application/json")
	// The shape each lane answers in, so the recorder's own reply cannot be
	// mistaken for a wire format it did not come from.
	switch req.URL.Path {
	case "/compatible-mode/v1/responses":
		w.Write([]byte(`{"id":"resp_1","object":"response","status":"completed","model":"qwen4-max",` +
			`"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],` +
			`"usage":{"input_tokens":120,"output_tokens":5,"input_tokens_details":{"cached_tokens":100}}}`))
	default:
		w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","model":"qwen4-max",` +
			`"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn",` +
			`"usage":{"input_tokens":1,"output_tokens":1}}`))
	}
}

func (r *qwencloudLaneRecorder) reset() {
	r.path, r.authz, r.apiKeyHead, r.version, r.body = "", "", "", "", nil
}

// seedQwenCloudConn stores one QwenCloud connection, the shape a real Token
// Plan key has: no baseUrl of its own, so every lane URL belongs to the
// provider's registry host.
func seedQwenCloudConn(t *testing.T, h *ChatHandler) *ConnectionData {
	t.Helper()
	keyData := map[string]any{"apiKey": "sk-sp-qwencloud"}
	raw, err := json.Marshal(keyData)
	if err != nil {
		t.Fatalf("encode connection data: %v", err)
	}
	q := `INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES (?, 'qwencloud', 'apikey', 'QwenCloud', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`
	if _, err := h.Repo.RawDB().Exec(q, "conn-qwencloud", string(raw)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	_, connData, err := h.getBestConnection("qwencloud", "conn-qwencloud", nil, "qwen4-max")
	if err != nil {
		t.Fatalf("getBestConnection(qwencloud): %v", err)
	}
	return connData
}

// withQwenCloudRegistryHost points the registry's three qwencloud endpoints at
// rec's test server and restores them afterwards.
func withQwenCloudRegistryHost(t *testing.T, rec *qwencloudLaneRecorder) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(rec.handler))
	original := providers.KnownProviders["qwencloud"]
	t.Cleanup(func() { providers.KnownProviders["qwencloud"] = original })
	patched := original
	patched.BaseURL = srv.URL + "/compatible-mode/v1/chat/completions"
	patched.ClaudeMessagesURL = srv.URL + "/apps/anthropic/v1/messages"
	patched.ResponsesURL = srv.URL + "/compatible-mode/v1/responses"
	providers.KnownProviders["qwencloud"] = patched
	return srv
}

// TestQwenCloudClaudeLane_Selection is the Claude Messages lane: the caller's
// Claude body is dialled on the Anthropic-shaped endpoint with a raw x-api-key
// and the anthropic-version header that endpoint requires, and the chat lane
// keeps its own Authorization bearer with no version header at all.
func TestQwenCloudClaudeLane_Selection(t *testing.T) {
	rec := &qwencloudLaneRecorder{}
	srv := withQwenCloudRegistryHost(t, rec)
	defer srv.Close()

	h, cleanup := setupHandlerForForward(t)
	defer cleanup()

	connData := seedQwenCloudConn(t, h)
	claudeBody := []byte(`{"model":"qwen4-max","max_tokens":16,"system":"be brief","messages":[{"role":"user","content":"hi"}]}`)

	rec.reset()
	out := httptest.NewRecorder()
	if err := h.tryForwardWithConnection(forwardRequestParams{
		Ctx: context.Background(), W: out, Provider: "qwencloud", Model: "qwen4-max",
		ConnectionID: "conn-qwencloud", ConnData: connData,
		Body: claudeBody, Endpoint: "/v1/messages",
	}); err != nil {
		t.Fatalf("claude lane forward: %v — body: %s", err, out.Body.String())
	}
	if rec.path != "/apps/anthropic/v1/messages" {
		t.Errorf("claude lane dialled %q, want /apps/anthropic/v1/messages", rec.path)
	}
	if rec.apiKeyHead != "sk-sp-qwencloud" {
		t.Errorf("claude lane x-api-key = %q, want the raw key sk-sp-qwencloud", rec.apiKeyHead)
	}
	if rec.authz != "" {
		t.Errorf("claude lane Authorization = %q, want it absent: the Messages endpoint reads x-api-key only", rec.authz)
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

	// The chat lane is unchanged: same host, bearer, no version header.
	rec.reset()
	out = httptest.NewRecorder()
	if err := h.tryForwardWithConnection(forwardRequestParams{
		Ctx: context.Background(), W: out, Provider: "qwencloud", Model: "qwen4-max",
		ConnectionID: "conn-qwencloud", ConnData: connData,
		Body: claudeBody, Endpoint: "/v1/chat/completions",
	}); err != nil {
		t.Fatalf("chat lane forward: %v — body: %s", err, out.Body.String())
	}
	if rec.path != "/compatible-mode/v1/chat/completions" {
		t.Errorf("chat lane dialled %q, want /compatible-mode/v1/chat/completions", rec.path)
	}
	if rec.authz != "Bearer sk-sp-qwencloud" {
		t.Errorf("chat lane Authorization = %q, want Bearer sk-sp-qwencloud", rec.authz)
	}
	if rec.apiKeyHead != "" {
		t.Errorf("chat lane x-api-key = %q, want the header absent", rec.apiKeyHead)
	}
	if rec.version != "" {
		t.Errorf("chat lane anthropic-version = %q, want the header absent", rec.version)
	}
}

// TestQwenCloudResponsesLane_Selection is the Responses lane: a /v1/responses
// caller's body is dialled on the Responses endpoint with its own wire intact,
// and the chat lane it would otherwise be converted to is left alone.
func TestQwenCloudResponsesLane_Selection(t *testing.T) {
	rec := &qwencloudLaneRecorder{}
	srv := withQwenCloudRegistryHost(t, rec)
	defer srv.Close()

	h, cleanup := setupHandlerForForward(t)
	defer cleanup()

	connData := seedQwenCloudConn(t, h)
	responsesBody := []byte(`{"model":"qwen4-max","max_output_tokens":16,"input":[{"role":"user","content":[{"type":"input_text","text":"hi"}]}]}`)
	ctx := translator.WithClientFormat(context.Background(), translator.ClientFormatResponses)

	rec.reset()
	out := httptest.NewRecorder()
	if err := h.tryForwardWithConnection(forwardRequestParams{
		Ctx: ctx, W: out, Provider: "qwencloud", Model: "qwen4-max",
		ConnectionID: "conn-qwencloud", ConnData: connData,
		Body: responsesBody, Endpoint: responsesEndpoint,
	}); err != nil {
		t.Fatalf("responses lane forward: %v — body: %s", err, out.Body.String())
	}
	if rec.path != "/compatible-mode/v1/responses" {
		t.Errorf("responses lane dialled %q, want /compatible-mode/v1/responses", rec.path)
	}
	if rec.authz != "Bearer sk-sp-qwencloud" {
		t.Errorf("responses lane Authorization = %q, want Bearer sk-sp-qwencloud", rec.authz)
	}
	if rec.apiKeyHead != "" {
		t.Errorf("responses lane x-api-key = %q, want the header absent", rec.apiKeyHead)
	}
	var sent map[string]any
	if err := json.Unmarshal(rec.body, &sent); err != nil {
		t.Fatalf("responses lane body is not JSON: %v", err)
	}
	if _, ok := sent["input"]; !ok {
		t.Errorf("responses lane body lost input[] — it was converted to Chat: %s", rec.body)
	}
	if _, present := sent["messages"]; present {
		t.Errorf("responses lane body carries messages[], which a Responses endpoint rejects: %s", rec.body)
	}

	// A Chat Completions caller on the same key must stay on the chat lane:
	// the Responses lane is a per-request choice, not a provider-wide format.
	rec.reset()
	out = httptest.NewRecorder()
	if err := h.tryForwardWithConnection(forwardRequestParams{
		Ctx: context.Background(), W: out, Provider: "qwencloud", Model: "qwen4-max",
		ConnectionID: "conn-qwencloud", ConnData: connData,
		Body: responsesBody, Endpoint: "/v1/chat/completions",
	}); err != nil {
		t.Fatalf("chat lane forward: %v — body: %s", err, out.Body.String())
	}
	if rec.path != "/compatible-mode/v1/chat/completions" {
		t.Errorf("a chat caller dialled %q, want /compatible-mode/v1/chat/completions", rec.path)
	}
}

// TestQwenCloudLanes_Registry pins the data both lane selections read, so a
// registry edit that drops an endpoint fails here instead of silently sending
// a caller's body to the wrong wire.
func TestQwenCloudLanes_Registry(t *testing.T) {
	cfg, ok := providers.KnownProviders["qwencloud"]
	if !ok {
		t.Fatal("qwencloud missing from KnownProviders")
	}
	if cfg.ClaudeMessagesURL != "https://token-plan.maas.qwencloudapi.com/apps/anthropic/v1/messages" {
		t.Errorf("ClaudeMessagesURL = %q", cfg.ClaudeMessagesURL)
	}
	if cfg.ResponsesURL != "https://token-plan.maas.qwencloudapi.com/compatible-mode/v1/responses" {
		t.Errorf("ResponsesURL = %q", cfg.ResponsesURL)
	}
	if cfg.BaseURL != "https://token-plan.maas.qwencloudapi.com/compatible-mode/v1/chat/completions" {
		t.Errorf("BaseURL = %q, the chat lane must stay the default", cfg.BaseURL)
	}
	// The Messages lane reads a different credential header than the other
	// two (upstream transports[].auth of the "claude" format).
	if cfg.ClaudeAuthHeader != "x-api-key" || cfg.ClaudeAuthScheme != "raw" {
		t.Errorf("claude lane auth = %q/%q, want x-api-key/raw", cfg.ClaudeAuthHeader, cfg.ClaudeAuthScheme)
	}
	// Isolation: a sibling Alibaba plan provider declares no lane of its own,
	// so neither qwencloud's traffic nor its endpoints can move onto it.
	for _, sibling := range []string{"alitp-intl", "alims-intl", "alicode-intl"} {
		if providers.KnownProviders[sibling].ResponsesURL != "" {
			t.Errorf("%s must not inherit qwencloud's Responses endpoint", sibling)
		}
	}
}
