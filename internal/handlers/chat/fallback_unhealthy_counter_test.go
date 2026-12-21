package chat

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"

	"9router/proxy/internal/db"
	"9router/proxy/internal/observ"
)

// fallbacks_total{reason=unhealthy} must count the dispatches the health gate
// refused, not every healthy dispatch that merely had no pinned connection.
func TestFallbackUnhealthyReasonCountsRealSkips(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	clearSeededConns(t, database)

	// Every active account for codex is model-locked for the model, so the
	// health pre-check answers "unhealthy".
	future := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	if _, err := database.Exec(`INSERT INTO providerConnections
		(id, provider, authType, name, priority, isActive, data, createdAt, updatedAt)
		VALUES ('conn-locked', 'codex', 'oauth', 'conn-locked', 1, 1,
		'{"accessToken":"tok","modelLock_gpt-6-solo":"` + future + `"}',
		'2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`); err != nil {
		t.Fatalf("seed locked codex connection: %v", err)
	}

	repo := db.NewRepo(database)
	h := NewChatHandler(repo)
	body := []byte(`{"model":"gpt-6-solo","input":[{"role":"user","content":"hi"}]}`)

	unhealthy := func() float64 {
		c := observ.Default().Fallbacks.WithLabelValues("codex", "gpt-6-solo", observ.FallbackReasonUnhealthy)
		var m dto.Metric
		if err := c.Write(&m); err != nil {
			t.Fatalf("read fallbacks counter: %v", err)
		}
		return m.GetCounter().GetValue()
	}

	rec := httptest.NewRecorder()
	if err := h.handleAccountFallback(context.Background(), rec, "codex", "gpt-6-solo", "", body, false, false, "/v1/responses"); err == nil {
		t.Fatal("expected the unhealthy gate to refuse the provider")
	}
	if got := unhealthy(); got != 1 {
		t.Errorf("fallbacks_total{reason=unhealthy} = %v, want 1 after a real unhealthy skip", got)
	}

	// A healthy provider (an empty pool stays available) must not inflate the
	// unhealthy reason on its ordinary no-pin dispatch.
	if _, err := database.Exec(`DELETE FROM providerConnections WHERE id = 'conn-locked'`); err != nil {
		t.Fatalf("clear codex connections: %v", err)
	}
	rec = httptest.NewRecorder()
	if err := h.handleAccountFallback(context.Background(), rec, "codex", "gpt-6-solo", "", body, false, false, "/v1/responses"); err == nil {
		t.Fatal("expected an error from an empty pool")
	}
	if got := unhealthy(); got != 1 {
		t.Errorf("fallbacks_total{reason=unhealthy} = %v, want still 1 after a healthy no-pin dispatch", got)
	}
}
