package chat

import (
	"context"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/translator"
	"9router/proxy/internal/webhook"
)

// webhookCapture builds a receiver server that decodes every delivery into a
// channel, so tests assert on the payload without sleeping.
func webhookCapture(t *testing.T) (*httptest.Server, *chan map[string]any) {
	t.Helper()
	ch := make(chan map[string]any, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Errorf("webhook body is not JSON: %v (%s)", err, body)
		}
		ch <- payload
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv, &ch
}

// armWebhook arms the webhook on the handler's OWN settings row — the row the
// request-terminal gate reads — and wires the emitter's package source to the
// same repo, the exact wiring the server boot performs (server.go).
func armWebhook(t *testing.T, repo *db.Repo, srv *httptest.Server, events db.WebhookEventsConfig) {
	t.Helper()
	if err := repo.UpdateSettingsRaw(map[string]any{
		"webhookEnabled": true,
		"webhookUrl":     srv.URL,
		"webhookEvents":  map[string]any{"usage": events.Usage, "quota": events.Quota, "error": events.Error},
	}); err != nil {
		t.Fatalf("seed webhook settings: %v", err)
	}
	webhook.ResetForTest()
	webhook.SetSource(func() *db.SettingsData {
		s, err := repo.GetSettings()
		if err != nil {
			return nil
		}
		return s
	})
}

func waitPayload(t *testing.T, ch *chan map[string]any) map[string]any {
	t.Helper()
	select {
	case p := <-*ch:
		return p
	case <-time.After(3 * time.Second):
		t.Fatal("no webhook delivery within 3s")
		return nil
	}
}

func assertSilent(t *testing.T, ch *chan map[string]any) {
	t.Helper()
	select {
	case p := <-*ch:
		t.Fatalf("unexpected webhook delivery: %v", p)
	case <-time.After(300 * time.Millisecond):
	}
}

// TestUsageWebhookFiresOnLogUsage pins the request-completion event at the
// response terminal (issue #2665): aggregates only, fired when the usage flag
// is on, silent when it is off.
func TestUsageWebhookFiresOnLogUsage(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	handler := NewChatHandler(repo)
	srv, ch := webhookCapture(t)

	// Flag off: the completed request fires nothing.
	webhook.ResetForTest()
	handler.LogUsage(context.Background(),
		&UsageLogInfo{Provider: "openai", Model: "gpt-test", ConnectionID: "conn-1", Endpoint: "/v1/chat/completions"},
		&translator.OpenAIUsage{PromptTokens: 7, CompletionTokens: 3},
		42, []byte(`{"model":"gpt-test"}`), nil,
	)
	assertSilent(t, ch)

	// Flag on: the same shape fires one usage event with the aggregate numbers.
	armWebhook(t, repo, srv, db.WebhookEventsConfig{Usage: true})
	handler.LogUsage(context.Background(),
		&UsageLogInfo{Provider: "openai", Model: "gpt-test", ConnectionID: "conn-1", Endpoint: "/v1/chat/completions"},
		&translator.OpenAIUsage{PromptTokens: 7, CompletionTokens: 3},
		42, []byte(`{"model":"gpt-test"}`), nil,
	)
	p := waitPayload(t, ch)
	if p["event"] != "usage" || p["name"] != "request_completed" {
		t.Errorf("event/name = %v/%v, want usage/request_completed", p["event"], p["name"])
	}
	if p["provider"] != "openai" || p["model"] != "gpt-test" {
		t.Errorf("provider/model = %v/%v, want openai/gpt-test", p["provider"], p["model"])
	}
	if p["promptTokens"] != float64(7) || p["completionTokens"] != float64(3) || p["totalTokens"] != float64(10) {
		t.Errorf("tokens = %v/%v/%v, want 7/3/10", p["promptTokens"], p["completionTokens"], p["totalTokens"])
	}
	if p["status"] != "success" {
		t.Errorf("status = %v, want success", p["status"])
	}
	if _, ok := p["messages"]; ok {
		t.Errorf("payload carries message content: %v", p)
	}
	assertSilent(t, ch)
}

// TestErrorWebhookFiresOnLogFailure pins the provider-error event at the
// failure terminal: the status the client saw and a bounded diagnostic, no
// credential and no request body.
func TestErrorWebhookFiresOnLogFailure(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	handler := NewChatHandler(repo)
	srv, ch := webhookCapture(t)

	armWebhook(t, repo, srv, db.WebhookEventsConfig{Error: true})
	handler.LogFailure(context.Background(),
		&UsageLogInfo{Provider: "openai", Model: "gpt-test", ConnectionID: "conn-1", Endpoint: "/v1/chat/completions"},
		&translator.OpenAIUsage{PromptTokens: 7},
		&upstreamError{StatusCode: http.StatusBadGateway, Body: []byte(`{"error":{"message":"boom"}}`)},
		42, []byte(`{"model":"gpt-test"}`), nil,
	)
	p := waitPayload(t, ch)
	if p["event"] != "error" || p["name"] != "request_failed" {
		t.Errorf("event/name = %v/%v, want error/request_failed", p["event"], p["name"])
	}
	if p["statusCode"] != float64(http.StatusBadGateway) {
		t.Errorf("statusCode = %v, want 502", p["statusCode"])
	}
	if p["status"] != "error" {
		t.Errorf("status = %v, want error", p["status"])
	}
	if p["provider"] != "openai" {
		t.Errorf("provider = %v, want openai", p["provider"])
	}
	if _, ok := p["messages"]; ok {
		t.Errorf("payload carries message content: %v", p)
	}
	assertSilent(t, ch)
}
