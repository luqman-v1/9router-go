package chat

import (
	"context"
	"database/sql"
	"net/http"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/translator"
)

// Tail sampling keeps the traces an operator diagnoses from — errors and slow
// turns — in full, and samples routine successes by rate. Settings keys:
// traceTailSamplingEnabled / traceTailSampleRate / traceTailSlowMs.

func tailSamplingSettings(rate float64) map[string]any {
	return map[string]any{
		"traceTailSamplingEnabled": true,
		"traceTailSampleRate":      rate,
	}
}

func successDetailCount(t *testing.T, database *sql.DB) int {
	t.Helper()
	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM requestDetails WHERE status = 'success'`).Scan(&count); err != nil {
		t.Fatalf("count success details: %v", err)
	}
	return count
}

func errorDetailCount(t *testing.T, database *sql.DB) int {
	t.Helper()
	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM requestDetails WHERE status = 'error'`).Scan(&count); err != nil {
		t.Fatalf("count error details: %v", err)
	}
	return count
}

func logFastSuccess(t *testing.T, handler *ChatHandler) {
	t.Helper()
	handler.LogUsage(context.Background(),
		&UsageLogInfo{Provider: "openai", Model: "gpt-test", ConnectionID: "conn-1", Endpoint: "/v1/chat/completions"},
		&translator.OpenAIUsage{PromptTokens: 7, CompletionTokens: 3},
		42, []byte(`{"model":"gpt-test","messages":[]}`), nil,
	)
}

func TestTailSamplingDropsFastSuccessAtZeroRate(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	if err := repo.UpdateSettingsRaw(tailSamplingSettings(0)); err != nil {
		t.Fatalf("set tail sampling: %v", err)
	}
	handler := NewChatHandler(repo)

	logFastSuccess(t, handler)

	if count := successDetailCount(t, database); count != 0 {
		t.Errorf("sampled-out fast success wrote %d detail rows, want 0", count)
	}
}

func TestTailSamplingKeepsSlowSuccessAtZeroRate(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	if err := repo.UpdateSettingsRaw(tailSamplingSettings(0)); err != nil {
		t.Fatalf("set tail sampling: %v", err)
	}
	handler := NewChatHandler(repo)

	// 6000ms is past the default slow threshold (5000ms): a slow trace is
	// kept in full even at a zero sample rate.
	handler.LogUsage(context.Background(),
		&UsageLogInfo{Provider: "openai", Model: "gpt-test", ConnectionID: "conn-1", Endpoint: "/v1/chat/completions"},
		&translator.OpenAIUsage{PromptTokens: 7, CompletionTokens: 3},
		6000, []byte(`{"model":"gpt-test","messages":[]}`), nil,
	)

	if count := successDetailCount(t, database); count != 1 {
		t.Errorf("slow success kept %d detail rows at zero rate, want 1", count)
	}
}

func TestTailSamplingKeepsErrorTraceAtZeroRate(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	if err := repo.UpdateSettingsRaw(tailSamplingSettings(0)); err != nil {
		t.Fatalf("set tail sampling: %v", err)
	}
	handler := NewChatHandler(repo)

	handler.LogFailure(context.Background(),
		&UsageLogInfo{Provider: "openai", Model: "gpt-test", ConnectionID: "conn-1", Endpoint: "/v1/chat/completions"},
		&translator.OpenAIUsage{PromptTokens: 7},
		&upstreamError{StatusCode: http.StatusBadGateway, Body: []byte(`{"error":{"message":"boom"}}`)},
		42, []byte(`{"model":"gpt-test","messages":[]}`), nil,
	)

	if count := errorDetailCount(t, database); count != 1 {
		t.Errorf("error trace kept %d detail rows at zero rate, want 1", count)
	}
}

func TestTailSamplingRateOneKeepsFastSuccess(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	if err := repo.UpdateSettingsRaw(tailSamplingSettings(1)); err != nil {
		t.Fatalf("set tail sampling: %v", err)
	}
	handler := NewChatHandler(repo)

	logFastSuccess(t, handler)

	if count := successDetailCount(t, database); count != 1 {
		t.Errorf("rate-1 fast success kept %d detail rows, want 1", count)
	}
}

func TestTailSamplingDisabledKeepsFastSuccess(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	// Knobs present, flag absent: the default stays "keep every row".
	if err := repo.UpdateSettingsRaw(map[string]any{"traceTailSampleRate": 0.0, "traceTailSlowMs": 5000}); err != nil {
		t.Fatalf("set knobs without the flag: %v", err)
	}
	handler := NewChatHandler(repo)

	logFastSuccess(t, handler)

	if count := successDetailCount(t, database); count != 1 {
		t.Errorf("disabled tail sampling kept %d detail rows, want 1", count)
	}
}
