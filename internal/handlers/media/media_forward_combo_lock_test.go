package media

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/db"
)

// The combo lane must park a failing seat's connection the same way the
// direct lane does: classify, then LockConnectionModel with a cooldown and
// backoff level, so the next request skips the dead seat instead of paying
// its full upstream round trip again (issue #2929).
func TestHandleImagesComboLocksFailingSeat(t *testing.T) {
	const okPayload = `{"created":1,"data":[{"url":"https://example.com/cat.png"}]}`

	var seatAHits, seatBHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Header.Get("Authorization") {
		case "Bearer sk-combo-a":
			seatAHits.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limit exceeded"}}`))
		case "Bearer sk-combo-b":
			seatBHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(okPayload))
		default:
			t.Errorf("unexpected auth header: %q", r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer upstream.Close()

	database, cleanup := setupEmbeddingsTestDB(t)
	defer cleanup()

	if _, err := database.Exec(`CREATE TABLE IF NOT EXISTS combos (
		id TEXT PRIMARY KEY,
		name TEXT UNIQUE NOT NULL,
		kind TEXT,
		models TEXT NOT NULL,
		strategy TEXT DEFAULT 'fallback',
		createdAt TEXT NOT NULL,
		updatedAt TEXT NOT NULL,
		matchRules TEXT DEFAULT '',
		customPrompt TEXT DEFAULT ''
	)`); err != nil {
		t.Fatalf("create combos table: %v", err)
	}

	repo := db.NewRepo(database)
	if err := repo.CreateCombo("combo-img", "combo-img", "image", `["openai/dall-e-3","acme/pic-v2"]`, "fallback", ""); err != nil {
		t.Fatalf("seed combo: %v", err)
	}
	seedJSONMediaConn(t, database, "conn-combo-a", "openai", "sk-combo-a", upstream.URL+"/v1/chat/completions", 1)
	seedJSONMediaConn(t, database, "conn-combo-b", "acme", "sk-combo-b", upstream.URL+"/v1/chat/completions", 1)
	handler := newTestMediaHandler(repo)

	const comboBody = `{"model":"combo-img","prompt":"cat"}`
	post := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(comboBody))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.HandleImages(rec, req)
		return rec
	}

	rec := post()
	if rec.Code != http.StatusOK || rec.Body.String() != okPayload {
		t.Fatalf("first response = (%d, %s), want (200, %s)", rec.Code, rec.Body.String(), okPayload)
	}
	if seatAHits.Load() != 1 || seatBHits.Load() != 1 {
		t.Fatalf("first hits = (seatA %d, seatB %d), want (1, 1)", seatAHits.Load(), seatBHits.Load())
	}

	// seatA's connection must be parked for its model with a cooldown and an
	// escalated backoff level.
	if locked, err := repo.IsConnectionModelLocked(context.Background(), "conn-combo-a", "dall-e-3"); err != nil || !locked {
		t.Fatalf("conn-combo-a model lock for dall-e-3 = (%t, %v), want (true, nil)", locked, err)
	}
	if level := repo.GetConnectionBackoffLevel(context.Background(), "conn-combo-a"); level != 1 {
		t.Errorf("conn-combo-a backoff level = %d, want 1", level)
	}

	// The follow-up request must dispatch seatB without dialing seatA again.
	rec2 := post()
	if rec2.Code != http.StatusOK || rec2.Body.String() != okPayload {
		t.Fatalf("second response = (%d, %s), want (200, %s)", rec2.Code, rec2.Body.String(), okPayload)
	}
	if seatAHits.Load() != 1 || seatBHits.Load() != 2 {
		t.Errorf("second hits = (seatA %d, seatB %d), want (1, 2)", seatAHits.Load(), seatBHits.Load())
	}
}
