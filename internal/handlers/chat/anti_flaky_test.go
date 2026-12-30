package chat

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/db"
)

// flakyUpstream answers HTTP 200 with a degenerate repetition loop the
// first `flaky` times, then with a healthy completion — the shape the
// anti-flaky guard exists to catch and retry past.
func flakyUpstream(t *testing.T, flaky int, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if int(n) <= flaky {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"` + strings.Repeat("OK.", 30) + `"},"finish_reason":"stop"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"from-healthy"},"finish_reason":"stop"}]}`))
	}))
}

// setupAntiFlakyCombo seeds a combo whose first member is modelA on the
// given connections (all pointing at upstream) and whose second member is
// a distinct provider nobody should need to dial.
func setupAntiFlakyCombo(t *testing.T, comboName string, conns int, upstream string) (*ChatHandler, *db.Repo) {
	t.Helper()
	database, cleanup := setupChatTestDB(t)
	t.Cleanup(cleanup)
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("clear connections: %v", err)
	}
	if _, err := database.Exec(`DELETE FROM combos`); err != nil {
		t.Fatalf("clear combos: %v", err)
	}
	repo := db.NewRepo(database)
	for i := 0; i < conns; i++ {
		seedAvailabilityConnection(t, repo, fmt.Sprintf("conn-a-%d", i), "openai-compatible-bench", 1, upstream)
	}
	seedAvailabilityConnection(t, repo, "conn-spare", "openai-compatible-spare", 1, upstream)

	models, _ := json.Marshal([]string{"openai-compatible-bench/hot-model", "openai-compatible-spare/cool-model"})
	if _, err := database.Exec(
		`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt) VALUES (?, ?, 'fallback', ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		comboName, comboName, string(models),
	); err != nil {
		t.Fatalf("seed combo: %v", err)
	}
	_ = repo.SetComboStrategy(comboName, db.ComboStrategy{Strategy: "fallback"})
	return NewChatHandler(repo), repo
}

func driveAntiFlakyCombo(t *testing.T, h *ChatHandler, comboName string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.handleComboFallback(context.Background(), rec,
		[]byte(`{"model":"`+comboName+`","messages":[{"role":"user","content":"hi"}]}`),
		[]string{"openai-compatible-bench/hot-model", "openai-compatible-spare/cool-model"},
		"fallback", false, false, comboName, 0)
	return rec
}

// A degenerate 200 is retried on another account of the same model, and
// the healthy answer carries the retry-count header.
func TestComboAntiFlakyGuardRetriesOnAnotherAccount(t *testing.T) {
	var hits atomic.Int32
	up := flakyUpstream(t, 1, &hits)
	defer up.Close()
	h, _ := setupAntiFlakyCombo(t, "c-af-retry", 2, up.URL)

	rec := driveAntiFlakyCombo(t, h, "c-af-retry")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (the healthy retry): %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "from-healthy") {
		t.Errorf("body = %s, want the healthy retry answer, not the degenerate 200", rec.Body.String())
	}
	if got := rec.Header().Get("x-9router-antiflaky-retries"); got != "1" {
		t.Errorf("x-9router-antiflaky-retries = %q, want 1", got)
	}
	if hits.Load() != 2 {
		t.Errorf("upstream hits = %d, want 2 (one flaky answer, one healthy retry on another account)", hits.Load())
	}
}

// The retry cap fails the guard open: the second flaky answer is retried,
// the third is delivered to the client, and no further account is dialled.
func TestComboAntiFlakyGuardCapDeliversLastFlakyResponse(t *testing.T) {
	var hits atomic.Int32
	up := flakyUpstream(t, 100, &hits) // always degenerate
	defer up.Close()
	h, _ := setupAntiFlakyCombo(t, "c-af-cap", 3, up.URL)

	rec := driveAntiFlakyCombo(t, h, "c-af-cap")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (the last flaky response is rescued): %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), strings.Repeat("OK.", 3)) {
		t.Errorf("body = %s, want the rescued last flaky response", rec.Body.String())
	}
	if got := rec.Header().Get("x-9router-antiflaky-retries"); got != "2" {
		t.Errorf("x-9router-antiflaky-retries = %q, want 2 (the cap)", got)
	}
	if hits.Load() != 3 {
		t.Errorf("upstream hits = %d, want 3 (cap = 2 retries, then the guard fails open)", hits.Load())
	}
}

// With the pool down to one member there is nothing to retry on, so the
// flaky response is served as-is and no retry header is set.
func TestComboAntiFlakyGuardServesFlakyWhenPoolRunsOut(t *testing.T) {
	var hits atomic.Int32
	up := flakyUpstream(t, 1, &hits)
	defer up.Close()

	database, cleanup := setupChatTestDB(t)
	t.Cleanup(cleanup)
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("clear connections: %v", err)
	}
	if _, err := database.Exec(`DELETE FROM combos`); err != nil {
		t.Fatalf("clear combos: %v", err)
	}
	repo := db.NewRepo(database)
	seedAvailabilityConnection(t, repo, "conn-solo", "openai-compatible-bench", 1, up.URL)
	models, _ := json.Marshal([]string{"openai-compatible-bench/hot-model"})
	if _, err := database.Exec(
		`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt) VALUES ('c-af-solo', 'c-af-solo', 'fallback', ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		string(models),
	); err != nil {
		t.Fatalf("seed combo: %v", err)
	}
	_ = repo.SetComboStrategy("c-af-solo", db.ComboStrategy{Strategy: "fallback"})
	h := NewChatHandler(repo)

	rec := httptest.NewRecorder()
	h.handleComboFallback(context.Background(), rec,
		[]byte(`{"model":"c-af-solo","messages":[{"role":"user","content":"hi"}]}`),
		[]string{"openai-compatible-bench/hot-model"}, "fallback", false, false, "c-af-solo", 0)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (single member serves its flaky answer): %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), strings.Repeat("OK.", 3)) {
		t.Errorf("body = %s, want the single member's flaky answer served as-is", rec.Body.String())
	}
	if got := rec.Header().Get("x-9router-antiflaky-retries"); got != "" {
		t.Errorf("x-9router-antiflaky-retries = %q, want empty (no retry happened)", got)
	}
	if hits.Load() != 1 {
		t.Errorf("upstream hits = %d, want 1 (no other account exists)", hits.Load())
	}
}

// A tool-call turn with a repetition-shaped content string is never
// intercepted: the guard stays off tool calls end to end, not just in the
// verifier unit.
func TestComboAntiFlakyGuardNeverFlagsToolCalls(t *testing.T) {
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"` + strings.Repeat("OK.", 30) + `","tool_calls":[{"id":"call_1","function":{"name":"get_weather","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`))
	}))
	defer up.Close()
	h, _ := setupAntiFlakyCombo(t, "c-af-tool", 2, up.URL)

	rec := driveAntiFlakyCombo(t, h, "c-af-tool")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "get_weather") {
		t.Errorf("body = %s, want the tool-call turn served intact", rec.Body.String())
	}
	if hits.Load() != 1 {
		t.Errorf("upstream hits = %d, want 1 (a tool-call turn is never flaky)", hits.Load())
	}
	if got := rec.Header().Get("x-9router-antiflaky-retries"); got != "" {
		t.Errorf("x-9router-antiflaky-retries = %q, want empty", got)
	}
}
