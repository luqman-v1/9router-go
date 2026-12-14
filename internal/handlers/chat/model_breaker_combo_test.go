package chat

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/modelbreaker"
	"9router/proxy/internal/models"
)

func tripTestModelBreaker(t *testing.T, provider, model string) {
	t.Helper()
	modelbreaker.ResetAll()
	t.Cleanup(modelbreaker.ResetAll)
	modelBreakerOptions = modelbreaker.Options{
		FailureThreshold:       1,
		CooldownBase:           60 * time.Second,
		CooldownMax:            10 * time.Minute,
		CooldownsBeforeDisable: 2,
	}
	t.Cleanup(func() { modelBreakerOptions = modelbreaker.Options{} })
	modelbreaker.BreakerFor(provider, model, modelBreakerOptions).RecordFailure()
	if modelBreakerAllowed(provider, model) {
		t.Fatalf("expected breaker for %s/%s to be open", provider, model)
	}
}

func TestIsModelBreakerRefusal(t *testing.T) {
	tests := []struct {
		name string
		ue   *upstreamError
		want bool
	}{
		{"breaker with retry-after", modelBreakerUnavailable(15 * time.Second), true},
		{"breaker without retry-after", modelBreakerUnavailable(0), true},
		{"local queue 429 is not breaker", &upstreamError{StatusCode: http.StatusTooManyRequests, Body: []byte(`{"error":{"code":"queue_full"}}`), Local: true}, false},
		{"upstream echoed breaker body is not local", &upstreamError{StatusCode: http.StatusServiceUnavailable, Body: breakerBody, Local: false}, false},
		{"nil error", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isModelBreakerRefusal(tt.ue); got != tt.want {
				t.Errorf("isModelBreakerRefusal() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestComboLockRetryableModelBreakerKeepsAccountForSiblingModels(t *testing.T) {
	h := &ChatHandler{}
	var excludeIDs []string
	h.comboLockRetryable(context.Background(), &excludeIDs, "conn-healthy", "openai", "broken-model", modelBreakerUnavailable(15*time.Second))
	if len(excludeIDs) != 0 {
		t.Fatalf("excludeIDs = %v, want empty (open model breaker must not exclude healthy account from sibling models)", excludeIDs)
	}
}

func TestComboEntrySendableSkipsModelBreakerOpen(t *testing.T) {
	tripTestModelBreaker(t, "openai", "breaker-open-model")

	h := &ChatHandler{}
	info := &ModelInfo{Provider: "openai", Model: "breaker-open-model"}
	cache := map[string][]*models.ProviderConnection{}

	if h.comboEntrySendable(context.Background(), info, nil, cache) {
		t.Fatal("comboEntrySendable = true for open model breaker, want false")
	}
	probeCtx := handlerutil.WithProbeContext(context.Background())
	if !h.comboEntrySendable(probeCtx, info, nil, cache) {
		t.Fatal("comboEntrySendable = false for probe context, want true")
	}
}

func TestModelBreakerCombo_SkipsOpenBreakerWithoutStarvingSiblingModel(t *testing.T) {
	tripTestModelBreaker(t, "openai", "broken-model")

	var brokenHits atomic.Int32
	var siblingHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Model == "broken-model" {
			brokenHits.Add(1)
		} else {
			siblingHits.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"from-sibling"}}]}`))
	}))
	defer upstream.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("clear connections: %v", err)
	}
	if _, err := database.Exec(`DELETE FROM combos`); err != nil {
		t.Fatalf("clear combos: %v", err)
	}

	repo := db.NewRepo(database)
	// Two healthy connections on the same provider: before the fix, the broken
	// model iterated both connections, added both to excludeIDs via
	// isLocalQueueRefusal, and starved the healthy sibling model on the same
	// provider.
	seedAvailabilityConnection(t, repo, "conn-oai-1", "openai", 1, upstream.URL)
	seedAvailabilityConnection(t, repo, "conn-oai-2", "openai", 1, upstream.URL)

	comboModels := []string{"openai/broken-model", "openai/healthy-sibling"}
	rawModels, _ := json.Marshal(comboModels)
	if _, err := database.Exec(
		`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt) VALUES ('c-breaker', 'c-breaker', 'fallback', ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		string(rawModels),
	); err != nil {
		t.Fatalf("seed combo: %v", err)
	}
	_ = repo.SetComboStrategy("c-breaker", db.ComboStrategy{Strategy: "fallback"})

	h := NewChatHandler(repo)
	rec := httptest.NewRecorder()
	h.handleComboFallback(
		context.Background(),
		rec,
		[]byte(`{"model":"c-breaker","messages":[{"role":"user","content":"hi"}]}`),
		comboModels,
		"fallback",
		false,
		false,
		"c-breaker",
		0,
	)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (sibling model on same provider must still be served); body=%s", rec.Code, rec.Body.String())
	}
	if brokenHits.Load() != 0 {
		t.Errorf("brokenHits = %d, want 0", brokenHits.Load())
	}
	if siblingHits.Load() != 1 {
		t.Errorf("siblingHits = %d, want 1", siblingHits.Load())
	}
}
