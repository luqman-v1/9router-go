package executor

import (
	"context"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/translator"
)

func TestForwardCommandcodeGoat_RoutesToMessagesForClaude(t *testing.T) {
	var gotPath, gotAuth, gotVersion string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if got := r.Header.Get("CommandCode-Session-Id"); got != "conversation-123" {
			t.Errorf("upstream session ID = %q, want conversation-123", got)
		}
		gotAuth = r.Header.Get("Authorization")
		gotVersion = r.Header.Get("anthropic-version")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	defer srv.Close()

	cfg := providers.ProviderConfig{
		BaseURL:    srv.URL,
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		StaticHeaders: map[string]string{
			"anthropic-version": "2023-06-01",
		},
	}
	req := &Request{
		SessionID:    "conversation-123",
		Ctx:          context.Background(),
		Client:       srv.Client(),
		Config:       &cfg,
		Provider:     "commandcode-goat",
		APIKey:       "user_testkey123",
		ClaudeClient: true,
		Body:         []byte(`{"model":"claude-haiku-5-5","messages":[{"role":"user","content":"hi"}]}`),
	}
	rec := httptest.NewRecorder()
	if err := ForwardCommandcodeGoat(rec, req); err != nil {
		t.Fatalf("ForwardCommandcodeGoat error: %v", err)
	}
	if gotPath != "/messages" {
		t.Errorf("got path %q, want /messages", gotPath)
	}
	if gotAuth != "Bearer user_testkey123" {
		t.Errorf("got auth %q, want Bearer user_testkey123", gotAuth)
	}
	if gotVersion != "2023-06-01" {
		t.Errorf("got anthropic-version %q, want 2023-06-01", gotVersion)
	}
}

func TestForwardCommandcodeGoat_RoutesToChatForOpenModel(t *testing.T) {
	var gotPath, gotAuth, gotZDR string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if got := r.Header.Get("CommandCode-Session-Id"); got != "conversation-123" {
			t.Errorf("upstream session ID = %q, want conversation-123", got)
		}
		gotAuth = r.Header.Get("Authorization")
		gotZDR = r.Header.Get("x-cmd-zdr")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer srv.Close()

	cfg := providers.ProviderConfig{
		BaseURL:    srv.URL,
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	}
	req := &Request{
		SessionID: "conversation-123",
		Ctx:       context.Background(),
		Client:    srv.Client(),
		Config:    &cfg,
		Provider:  "commandcode-goat",
		APIKey:    "user_testkey123",
		ConnData:  map[string]any{"zdr": true},
		Body:      []byte(`{"model":"zai-org/GLM-5.3","messages":[{"role":"user","content":"hi"}]}`),
	}
	rec := httptest.NewRecorder()
	if err := ForwardCommandcodeGoat(rec, req); err != nil {
		t.Fatalf("ForwardCommandcodeGoat error: %v", err)
	}
	if gotPath != "/chat/completions" {
		t.Errorf("got path %q, want /chat/completions", gotPath)
	}
	if gotAuth != "Bearer user_testkey123" {
		t.Errorf("got auth %q, want Bearer user_testkey123", gotAuth)
	}
	if gotZDR != "1" {
		t.Errorf("got x-cmd-zdr %q, want 1", gotZDR)
	}
}

func TestForwardCommandcodeGoat_RoutesResponsesClientToResponsesLane(t *testing.T) {
	var gotPath, gotModel string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if got := r.Header.Get("CommandCode-Session-Id"); got != "conversation-123" {
			t.Errorf("upstream session ID = %q, want conversation-123", got)
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err == nil {
			gotModel, _ = body["model"].(string)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"resp_1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	defer srv.Close()

	cfg := providers.ProviderConfig{
		BaseURL:    srv.URL,
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	}
	ctx := translator.WithClientFormat(context.Background(), translator.ClientFormatResponses)
	req := &Request{
		SessionID: "conversation-123",
		Ctx:       ctx,
		Client:    srv.Client(),
		Config:    &cfg,
		Provider:  "commandcode-goat",
		APIKey:    "user_testkey123",
		Body:      []byte(`{"model":"cmc-goat/deepseek/deepseek-v4.1-flash","input":"hi","stream":false}`),
	}
	rec := httptest.NewRecorder()
	if err := ForwardCommandcodeGoat(rec, req); err != nil {
		t.Fatalf("ForwardCommandcodeGoat error: %v", err)
	}
	if gotPath != "/responses" {
		t.Errorf("got path %q, want /responses", gotPath)
	}
	if gotModel != "deepseek/deepseek-v4.1-flash" {
		t.Errorf("got model %q, want deepseek/deepseek-v4.1-flash", gotModel)
	}
}

func TestForwardCommandcodeGoat_StripsProviderPrefix(t *testing.T) {
	var gotModel string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"c1","choices":[{"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()

	cfg := providers.ProviderConfig{
		BaseURL: srv.URL,
	}
	for _, raw := range []string{"cmc-goat/zai-org/GLM-5.3", "commandcode-goat/zai-org/GLM-5.3(high)"} {
		req := &Request{
			Ctx:      context.Background(),
			Client:   srv.Client(),
			Config:   &cfg,
			Provider: "commandcode-goat",
			APIKey:   "test",
			Body:     []byte(`{"model":"` + raw + `","messages":[{"role":"user","content":"hi"}]}`),
		}
		gotModel = commandcodeGoatModel(req.Body)
		if gotModel != "zai-org/GLM-5.3" {
			t.Errorf("for %q, gotModel = %q, want zai-org/GLM-5.3", raw, gotModel)
		}
	}
}

func TestCommandcodeGoatDial_OmitsInvalidSessionID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("CommandCode-Session-Id"); got != "" {
			t.Errorf("upstream should not receive invalid session ID %q", got)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	for _, sessionID := range []string{"", "null", "undefined", "non-ascii-é", strings.Repeat("a", 257)} {
		req := &Request{Client: srv.Client(), SessionID: sessionID}
		resp, err := commandcodeGoatDial(context.Background(), req, srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
}

func TestForwardCommandcodeGoat_ClaudeClientUsesMessagesForMultiLaneModel(t *testing.T) {
	var gotPath, gotVersion, gotBeta string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotVersion = r.Header.Get("anthropic-version")
		gotBeta = r.Header.Get("anthropic-beta")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	defer srv.Close()

	ctx := context.Background()
	ctx = handlerutil.WithClientAnthropicVersion(ctx, "2023-06-01")
	ctx = handlerutil.WithClientAnthropicBeta(ctx, "claude-code-20250219")

	cfg := providers.ProviderConfig{BaseURL: srv.URL, AuthHeader: "Authorization", AuthScheme: "bearer"}
	req := &Request{
		Ctx:          ctx,
		Client:       srv.Client(),
		Config:       &cfg,
		Provider:     "commandcode-goat",
		APIKey:       "user_testkey123",
		ClaudeClient: true,
		Body:         []byte(`{"model":"deepseek/deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}]}`),
	}
	rec := httptest.NewRecorder()
	if err := ForwardCommandcodeGoat(rec, req); err != nil {
		t.Fatalf("ForwardCommandcodeGoat error: %v", err)
	}
	if gotPath != "/messages" {
		t.Errorf("got path %q, want /messages", gotPath)
	}
	if gotVersion != "2023-06-01" {
		t.Errorf("got anthropic-version %q, want 2023-06-01", gotVersion)
	}
	if gotBeta != "claude-code-20250219" {
		t.Errorf("got anthropic-beta %q, want claude-code-20250219", gotBeta)
	}
}

func TestCommandcodeGoatDial_DefaultsAnthropicVersionAndDerivesSessionID(t *testing.T) {
	var gotVersion, gotSession string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotVersion = r.Header.Get("anthropic-version")
		gotSession = r.Header.Get("CommandCode-Session-Id")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	req := &Request{Client: srv.Client(), SessionID: ""}
	body := []byte(`{"model":"claude-sonnet-5-5","messages":[{"role":"user","content":"hello world"}]}`)
	resp, err := commandcodeGoatDial(context.Background(), req, srv.URL+"/messages", body)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	if gotVersion != "2023-06-01" {
		t.Errorf("got default anthropic-version %q, want 2023-06-01", gotVersion)
	}
	if gotSession == "" {
		t.Error("expected derived CommandCode-Session-Id from body, got empty")
	}
}
