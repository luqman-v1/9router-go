package chat

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/models"
)

// The /v1/responses lane must answer to the same per-session ceilings (#2721)
// as the Chat Completions and Messages lanes: its runaway loops are Codex CLI
// agent sessions. A key with MaxIterations=1 admits the first call and
// refuses the second with 429.
func TestResponsesLaneSessionCapsRefuseSecondCall(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"pong\"},\"finish_reason\":\"stop\"}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	seedConnDB(t, database, "bn", "conn-responses-cap", "sk-cap", upstream.URL)
	handler := NewChatHandler(db.NewRepo(database))

	key := &models.APIKey{ID: "k-resp-cap", Key: "sk-respcap...0001", IsActive: 1, MaxIterations: 1}
	post := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/v1/responses",
			bytes.NewReader([]byte(fmt.Sprintf(responsesRequestBody, "bn/claude-sonnet-4.5"))))
		req.Header.Set("X-Session-Affinity", "sess-resp-cap-2829")
		req = req.WithContext(context.WithValue(req.Context(), middleware.ApiKeyContextKey, key))
		rec := httptest.NewRecorder()
		handler.HandleResponses(rec, req)
		return rec
	}

	if rec := post(); rec.Code != http.StatusOK {
		t.Fatalf("first call status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	rec := post()
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second call status = %d, want 429: the /v1/responses lane never ran the session caps", rec.Code)
	}
	if body := rec.Body.String(); !strings.Contains(body, "insufficient_quota") {
		t.Errorf("body = %s, want the insufficient_quota envelope", body)
	}
}

// The /v1/responses lane must carry the gateway's end-to-end bound: a request
// parked on a hung upstream answers 504 within the bound instead of hanging.
func TestResponsesLaneTotalRequestDeadline(t *testing.T) {
	release := make(chan struct{})
	hung := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer hung.Close()
	defer close(release)

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	seedConnDB(t, database, "bn", "conn-responses-deadline", "sk-deadline", hung.URL)

	repo := db.NewRepo(database)
	if err := repo.UpdateSettingsRaw(map[string]any{TotalRequestTimeoutSetting: 300}); err != nil {
		t.Fatal(err)
	}

	handler := NewChatHandler(repo)
	body := strings.Replace(fmt.Sprintf(responsesRequestBody, "bn/claude-sonnet-4.5"), `"stream":true`, `"stream":false`, 1)
	req := httptest.NewRequest("POST", "/v1/responses", bytes.NewReader([]byte(body)))
	rec := httptest.NewRecorder()

	done := make(chan struct{})
	start := time.Now()
	go func() {
		handler.HandleResponses(rec, req)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("/v1/responses never returned: the lane installed no total request deadline")
	}

	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("request held for %v, the 300ms bound never fired", elapsed)
	}
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("status = %d, want 504 (body: %s)", rec.Code, rec.Body.String())
	}
	if got := rec.Body.String(); !strings.Contains(got, "total request timeout") {
		t.Fatalf("body = %s, want the deadline message", got)
	}
}
