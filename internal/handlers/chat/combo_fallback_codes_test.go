package chat

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/db"
)

// errorUpstream answers every request with the given status and a plain
// JSON error body — no breaker shape, no deprecation marker, so the code
// reaches the combo fallback trigger decision untouched.
func errorUpstream(t *testing.T, status int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":{"message":"upstream refused"}}`))
	}))
}

// setupFallbackCodesCombo seeds a two-member fallback combo whose members
// point at the two given upstreams, with the given per-combo trigger
// override ("" = none).
func setupFallbackCodesCombo(t *testing.T, comboName, override string, firstUp, secondUp string) (*ChatHandler, *db.Repo) {
	t.Helper()
	database, cleanup := setupChatTestDB(t)
	t.Cleanup(cleanup)
	if _, err := database.Exec(`DELETE FROM combos`); err != nil {
		t.Fatalf("clear combos: %v", err)
	}
	repo := db.NewRepo(database)
	seedAvailabilityConnection(t, repo, "conn-fb-a", "openai-compatible-fba", 1, firstUp)
	seedAvailabilityConnection(t, repo, "conn-fb-b", "openai-compatible-fbb", 1, secondUp)

	models, _ := json.Marshal([]string{"openai-compatible-fba/m-a", "openai-compatible-fbb/m-b"})
	if _, err := database.Exec(
		`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt) VALUES (?, ?, 'fallback', ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		comboName, comboName, string(models),
	); err != nil {
		t.Fatalf("seed combo: %v", err)
	}
	_ = repo.SetComboStrategy(comboName, db.ComboStrategy{Strategy: "fallback"})
	if override != "" {
		if err := repo.SetComboFallbackCodes(context.Background(), comboName, override); err != nil {
			t.Fatalf("set combo fallback codes: %v", err)
		}
	}
	return NewChatHandler(repo), repo
}

func driveFallbackCodesCombo(t *testing.T, h *ChatHandler, comboName string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.handleComboFallback(context.Background(), rec,
		[]byte(`{"model":"`+comboName+`","messages":[{"role":"user","content":"hi"}]}`),
		[]string{"openai-compatible-fba/m-a", "openai-compatible-fbb/m-b"},
		"fallback", false, false, comboName, 0)
	return rec
}

// Widening: a 400 is request-scoped in the global set, so with no override
// the first member's 400 is the terminal error even though the second member
// fails later with a 500. With the combo's override [400], the 400 is an
// account-scoped fallback trigger instead: the walk keeps lastErr, and the
// client sees the second member's 500.
func TestComboFallbackWidenAdds400Trigger(t *testing.T) {
	upA := errorUpstream(t, http.StatusBadRequest)
	defer upA.Close()
	upB := errorUpstream(t, http.StatusInternalServerError)
	defer upB.Close()

	// No override: today's behaviour, the 400 names the request.
	h, _ := setupFallbackCodesCombo(t, "c-fb-default", "", upA.URL, upB.URL)
	if rec := driveFallbackCodesCombo(t, h, "c-fb-default"); rec.Code != http.StatusBadRequest {
		t.Fatalf("no override: status = %d, want 400 (request-scoped first refusal): %s", rec.Code, rec.Body.String())
	}

	// Override [400]: 400 now triggers account fallback, so the terminal
	// error is the last failure, the 500.
	h, _ = setupFallbackCodesCombo(t, "c-fb-widen", "[400]", upA.URL, upB.URL)
	if rec := driveFallbackCodesCombo(t, h, "c-fb-widen"); rec.Code != http.StatusInternalServerError {
		t.Fatalf("override [400]: status = %d, want 500 (400 became an account-scoped trigger): %s", rec.Code, rec.Body.String())
	}
}

// Narrowing: 401 is in the global set, so with no override both members'
// failures are account-scoped and the terminal error is the last one (403).
// With the combo's override [429] the 401 is no longer a trigger — it is a
// request-scoped refusal, and it is what the client sees.
func TestComboFallbackNarrowDrops401Trigger(t *testing.T) {
	upA := errorUpstream(t, http.StatusUnauthorized)
	defer upA.Close()
	upB := errorUpstream(t, http.StatusForbidden)
	defer upB.Close()

	h, _ := setupFallbackCodesCombo(t, "c-fb-narrow", "[429]", upA.URL, upB.URL)
	if rec := driveFallbackCodesCombo(t, h, "c-fb-narrow"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("override [429]: status = %d, want 401 (401 no longer an account trigger): %s", rec.Code, rec.Body.String())
	}

	// Without the override the 401 stays account-scoped: terminal is 403.
	h, _ = setupFallbackCodesCombo(t, "c-fb-narrow-default", "", upA.URL, upB.URL)
	if rec := driveFallbackCodesCombo(t, h, "c-fb-narrow-default"); rec.Code != http.StatusForbidden {
		t.Fatalf("no override: status = %d, want 403 (last account-scoped failure): %s", rec.Code, rec.Body.String())
	}
}

// The messages lane reads the same override: with [400], a first member 400
// no longer terminates the walk as a request-scoped refusal.
func TestComboFallbackCodesMessagesLane(t *testing.T) {
	upA := errorUpstream(t, http.StatusBadRequest)
	defer upA.Close()
	upB := errorUpstream(t, http.StatusInternalServerError)
	defer upB.Close()

	h, _ := setupFallbackCodesCombo(t, "c-fb-msg", "[400]", upA.URL, upB.URL)
	rec := httptest.NewRecorder()
	translatedReq := map[string]any{
		"model":      "c-fb-msg",
		"max_tokens": 50,
		"messages":   []map[string]any{{"role": "user", "content": "hi"}},
	}
	h.handleMessagesComboFallback(context.Background(), rec, translatedReq,
		[]string{"openai-compatible-fba/m-a", "openai-compatible-fbb/m-b"}, "fallback", false, "c-fb-msg", 0)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("messages lane override [400]: status = %d, want 500: %s", rec.Code, rec.Body.String())
	}
}
