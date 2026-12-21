package chat

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"9router/proxy/internal/db"
)

// TestAdapterTrimRunsOncePerEntry pins the hoisted trim: adapterTrimmedBody is
// loop-invariant over the connection walk, so a member whose first connection
// fails must not re-run the trim pass for the retry. The forwarded body bytes
// must stay identical across attempts.
func TestAdapterTrimRunsOncePerEntry(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	hits := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(raw))
		hits++
		h := hits
		mu.Unlock()
		if h == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			w.Write([]byte(`{"error":{"message":"transient"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer upstream.Close()

	database, cleanup := setupChatTestDB(t)
	t.Cleanup(cleanup)

	database.Exec(`DELETE FROM providerConnections`)
	for _, id := range []string{"conn-a", "conn-b"} {
		data, _ := json.Marshal(map[string]any{"apiKey": "sk-mock", "baseUrl": upstream.URL})
		database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES (?, 'deepseek', 'apikey', ?, 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, id, id, string(data))
	}

	prev := stripHistoryForContextHook
	calls := 0
	stripHistoryForContextHook = func(body []byte, window int) []byte {
		calls++
		return prev(body, window)
	}
	t.Cleanup(func() { stripHistoryForContextHook = prev })

	h := NewChatHandler(db.NewRepo(database))
	rec := httptest.NewRecorder()
	reqBody := `{"model":"trim-combo","messages":[{"role":"user","content":"hi"}],"stream":false}`
	cw := newCommittedResponseWriter(rec)
	h.handleComboFallbackWithVisited(context.Background(), cw, []byte(reqBody), []string{"deepseek/deepseek-chat"}, "fallback", false, false, "trim-combo", 0, map[string]bool{}, true, "deepseek/deepseek-chat")

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 after the retry, got %d: %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Errorf("stripHistoryForContext ran %d times for one entry, want 1", calls)
	}
	if len(bodies) != 2 {
		t.Fatalf("upstream saw %d requests, want 2", len(bodies))
	}
	if bodies[0] != bodies[1] {
		t.Errorf("forwarded body changed between attempts:\n first: %s\nsecond: %s", bodies[0], bodies[1])
	}
}
