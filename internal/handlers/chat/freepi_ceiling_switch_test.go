package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/db"
)

// TestHandleAccountFallback_FreePiHourlyCeilingSwitchesAccount pins the reported
// flow: the first free-pi account has spent its hourly allowance (429
// hourly_ceiling), and the request must still be served by the second account.
//
// The ceiling is an account-level quota verdict, so the first account is
// allowed to be parked; what the user asked for is that the switch happens,
// not that the turn ends on the first account.
func TestHandleAccountFallback_FreePiHourlyCeilingSwitchesAccount(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("clear seeded connections: %v", err)
	}

	failHits := &atomic.Int32{}
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		failHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "2444")
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`{"code":"hourly_ceiling","message":"Our spare capacity is busy right now. Try again in a little while, or use /buy-credits to keep going at full speed."}`))
	}))
	t.Cleanup(failSrv.Close)

	okHits := &atomic.Int32{}
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		okHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(upstreamJSON))
	}))
	t.Cleanup(okSrv.Close)

	seedConnDB(t, database, "free-pi", "fp-spent", "jwt-spent", failSrv.URL)
	seedConnDB(t, database, "free-pi", "fp-fresh", "jwt-fresh", okSrv.URL)
	if _, err := database.Exec(`UPDATE providerConnections SET priority = 0 WHERE id = 'fp-spent'`); err != nil {
		t.Fatalf("set spent priority: %v", err)
	}
	if _, err := database.Exec(`UPDATE providerConnections SET priority = 1 WHERE id = 'fp-fresh'`); err != nil {
		t.Fatalf("set fresh priority: %v", err)
	}

	handler := NewChatHandler(db.NewRepo(database))
	rec := httptest.NewRecorder()
	body := []byte(`{"model":"fp/deepseek/deepseek-v4-flash","messages":[{"role":"user","content":"hello"}]}`)
	err := handler.handleAccountFallback(context.Background(), rec, "free-pi", "deepseek/deepseek-v4-flash", "", body, false, false, "/v1/chat/completions")
	if err != nil {
		t.Fatalf("request should have switched to the second free-pi account, got error: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	if got := failHits.Load(); got != 1 {
		t.Errorf("spent account hits = %d, want 1", got)
	}
	if got := okHits.Load(); got != 1 {
		t.Errorf("fresh account hits = %d, want 1: the switch did not happen", got)
	}
}
