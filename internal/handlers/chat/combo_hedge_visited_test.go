package chat

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"9router/proxy/internal/db"
)

// hedgeFallbackCombo seeds a two-member combo over two fake upstreams plus one
// fallback combo, with a first-token budget — the setting that arms the
// delayed hedge (Pro's useHedge: the hedge window must fit the budget).
func hedgeFallbackCombo(t *testing.T, combo, fbCombo, firstURL, secondURL, fbURL string, firstTokenTimeoutMs int) *db.Repo {
	t.Helper()
	sqlDB, cleanup := setupChatTestDB(t)
	t.Cleanup(cleanup)
	database := db.NewRepo(sqlDB)

	conn := func(id, provider, url string, priority int) {
		t.Helper()
		if err := database.CreateProviderConnectionFull(context.Background(), id, provider, "apikey", id, &priority,
			fmt.Sprintf(`{"apiKey":"sk-mock","baseUrl":%q}`, url)); err != nil {
			t.Fatal(err)
		}
	}
	conn("c1", "provider1", firstURL, 1)
	conn("c2", "provider2", secondURL, 2)
	conn("c3", "provider3", fbURL, 3)

	if err := database.CreateCombo(combo, combo, "chat", `["provider1/m1", "provider2/m2"]`, "fallback", ""); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateCombo(fbCombo, fbCombo, "chat", `["provider3/m3"]`, "fallback", ""); err != nil {
		t.Fatal(err)
	}
	if err := database.SetComboStrategy(combo, db.ComboStrategy{
		Strategy:            "fallback",
		FallbackCombos:      []string{fbCombo},
		FirstTokenTimeoutMs: firstTokenTimeoutMs,
	}); err != nil {
		t.Fatal(err)
	}
	return database
}

// newStallUpstream answers an SSE header and then goes silent, returning when
// the gateway cancels the request (or after the bound, so a turn that leaves
// the upstream connection open cannot hang the test binary).
func newStallUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
}

// TestComboHedgeFallbackComboDispatchedOnce: the hedge member's recursion
// shares the turn's visited set. The clone the hedge used to walk was taken
// before the turn marked its own combos, so when the hedged member also
// failed, both the turn and the hedge dispatched the same fallback combo —
// two upstream spends for one answer.
//
// Member 1 stalls into its response timeout while the hedged member 2 fails
// fast (429), so the hedge child reaches the fallback stage long before the
// turn does. The fallback combo's member answers 451 — a prompt,
// non-account-locking policy block — so every dispatch costs exactly one
// upstream request and commits nothing.
func TestComboHedgeFallbackComboDispatchedOnce(t *testing.T) {
	setHedgeDelay(t, 20*time.Millisecond)

	var fbCalls atomic.Int64
	fbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fbCalls.Add(1)
		w.WriteHeader(http.StatusUnavailableForLegalReasons)
		_, _ = w.Write([]byte(`{"error":{"message":"policy block"}}`))
	}))
	defer fbServer.Close()

	stallServer := newStallUpstream(t)
	defer stallServer.Close()

	failServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A 429 fails the hedged member inside its own budget without the
		// proxy-level retry loop a 5xx would spin into.
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited","type":"rate_limit_error","code":429}}`))
	}))
	defer failServer.Close()

	repo := hedgeFallbackCombo(t, "hedge-fb-combo", "fb-combo", stallServer.URL, failServer.URL, fbServer.URL, 400)
	handler := NewChatHandler(repo)

	rec := httptest.NewRecorder()
	handler.HandleChatCompletions(rec, hedgeStreamRequest(t, "hedge-fb-combo", true))

	if calls := fbCalls.Load(); calls != 1 {
		t.Fatalf("the fallback combo was dispatched %d times, want at most 1", calls)
	}
}

// The hedge path must still deliver the fallback combo's answer when the
// hedged member is the one that reaches it: claiming the combo must not
// swallow the dispatch itself.
func TestComboHedgeFallbackComboStillAnswers(t *testing.T) {
	setHedgeDelay(t, 20*time.Millisecond)

	var fbCalls atomic.Int64
	fbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fbCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"fallback answer\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer fbServer.Close()

	stallServer := newStallUpstream(t)
	defer stallServer.Close()

	failServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited","type":"rate_limit_error","code":429}}`))
	}))
	defer failServer.Close()

	repo := hedgeFallbackCombo(t, "hedge-fb-answer", "fb-answer", stallServer.URL, failServer.URL, fbServer.URL, 400)
	handler := NewChatHandler(repo)

	rec := httptest.NewRecorder()
	handler.HandleChatCompletions(rec, hedgeStreamRequest(t, "hedge-fb-answer", true))

	if calls := fbCalls.Load(); calls != 1 {
		t.Fatalf("the fallback combo was dispatched %d times, want 1", calls)
	}
	if !strings.Contains(rec.Body.String(), "fallback answer") {
		t.Fatalf("expected the fallback combo's answer, got code %d:\n%s", rec.Code, rec.Body.String())
	}
}
