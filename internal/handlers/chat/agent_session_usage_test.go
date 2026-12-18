package chat

import (
	"context"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/models"
	"9router/proxy/internal/translator"
)

// The chat lane wiring for agent-session usage (#2710): logUsage reads the
// session id it already carries on the request context and hands the session
// upsert to the bundle, so the counters move in the same transaction as the
// usage row. The db-level tests pin the SQL; this one pins the wiring.

func TestLogUsageRecordsAgentSessionFromContext(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	handler := NewChatHandler(db.NewRepo(database))

	ctx := handlerutil.WithSessionID(context.Background(), "sess-e2e")
	ctx = context.WithValue(ctx, middleware.ApiKeyContextKey, &models.APIKey{ID: "k1", Key: "sk-" + "livekey000000000000000000", IsActive: 1})

	handler.LogUsage(ctx,
		&UsageLogInfo{Provider: "openai", Model: "gpt-test", ConnectionID: "conn-1", Endpoint: "/v1/chat/completions"},
		&translator.OpenAIUsage{PromptTokens: 120, CompletionTokens: 30},
		42, []byte(`{"model":"gpt-test","messages":[]}`), nil,
	)

	var (
		clientKey       string
		clientSessionID string
		requestCount    int
	)
	if err := database.QueryRow(
		`SELECT client_key, client_session_id, request_count FROM agent_sessions`,
	).Scan(&clientKey, &clientSessionID, &requestCount); err != nil {
		t.Fatalf("read agent session: %v", err)
	}
	if clientSessionID != "sess-e2e" {
		t.Errorf("client_session_id = %q, want sess-e2e (from the request context)", clientSessionID)
	}
	if requestCount != 1 {
		t.Errorf("request_count = %d, want 1", requestCount)
	}
	if clientKey != maskAPIKey("sk-"+"livekey000000000000000000") {
		t.Errorf("client_key = %q, want the masked caller key", clientKey)
	}

	// A second turn under the same session id aggregates into the same row.
	handler.LogUsage(handlerutil.WithSessionID(context.Background(), "sess-e2e"),
		&UsageLogInfo{Provider: "openai", Model: "gpt-test", ConnectionID: "conn-1", Endpoint: "/v1/chat/completions"},
		&translator.OpenAIUsage{PromptTokens: 10, CompletionTokens: 5},
		20, []byte(`{"model":"gpt-test","messages":[]}`), nil,
	)
	var total int
	if err := database.QueryRow(`SELECT SUM(request_count) FROM agent_sessions`).Scan(&total); err != nil {
		t.Fatalf("count requests: %v", err)
	}
	if total != 2 {
		t.Errorf("aggregated request_count = %d, want 2", total)
	}
}

// TestLogUsageWithoutSessionStillAggregates pins the idle-window default: a
// request with no session identity is not dropped — it joins the key's most
// recent anonymous session (the first one creates it).
func TestLogUsageWithoutSessionStillAggregates(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	handler := NewChatHandler(db.NewRepo(database))

	handler.LogUsage(context.Background(),
		&UsageLogInfo{Provider: "openai", Model: "gpt-test", ConnectionID: "conn-1", Endpoint: "/v1/chat/completions"},
		&translator.OpenAIUsage{PromptTokens: 7, CompletionTokens: 3},
		15, []byte(`{"model":"gpt-test","messages":[]}`), nil,
	)
	handler.LogUsage(context.Background(),
		&UsageLogInfo{Provider: "openai", Model: "gpt-test", ConnectionID: "conn-1", Endpoint: "/v1/chat/completions"},
		&translator.OpenAIUsage{PromptTokens: 7, CompletionTokens: 3},
		15, []byte(`{"model":"gpt-test","messages":[]}`), nil,
	)

	var rows, requestCount int
	if err := database.QueryRow(`SELECT COUNT(*), COALESCE(SUM(request_count), 0) FROM agent_sessions`).Scan(&rows, &requestCount); err != nil {
		t.Fatalf("read sessions: %v", err)
	}
	if rows != 1 || requestCount != 2 {
		t.Errorf("rows=%d request_count=%d, want 1 and 2 (second request joined the idle-window session)", rows, requestCount)
	}
}
