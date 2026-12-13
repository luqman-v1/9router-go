package media

import (
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/chat"
)

// A request-scoped upstream failure must not dial the remaining NVIDIA
// connections, and the caller must see the upstream error itself.
func TestForwardNvidiaTTS_StopsOnNonRetryableStatus(t *testing.T) {
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"unknown voice"}`))
	}))
	defer upstream.Close()

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	for _, id := range []string{"conn-nv-1", "conn-nv-2"} {
		data, _ := json.Marshal(map[string]any{
			"apiKey":  "nvidia-key-" + id,
			"baseUrl": upstream.URL,
		})
		if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
			(?, 'nvidia', 'apikey', ?, 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, id, id, string(data)); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}

	repo := db.NewRepo(database)
	handler := newTestMediaHandler(repo)
	req := httptest.NewRequest("POST", "/v1/audio/speech", strings.NewReader(`{"model":"nvidia/fastpitch/alloy","input":"hello"}`))
	rec := httptest.NewRecorder()

	handler.forwardNvidiaTTS(rec, req, []byte(`{"input":"hello"}`), &chat.ModelInfo{
		Provider: "nvidia",
		Model:    "fastpitch/alloy",
	}, "hello", "missing-voice", "json")

	if got := calls.Load(); got != 1 {
		t.Fatalf("upstream calls = %d, want 1", got)
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "unknown voice") {
		t.Errorf("upstream error not surfaced: %s", rec.Body.String())
	}
}
