package chat

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"9router/proxy/internal/proxy"
)

const agErrBody429 = `{"error":{"code":429,"message":"quota exceeded","details":[{"metadata":{"quotaResetDelay":"120s"}}]}}`

// The antigravity failure contract (record the outcome, park the account's
// model on 404, block the model on a 409/429 with a reset window) must
// survive the error being wrapped: inspect it through errors.As, the way the
// fallback lane already does, instead of a bare type assertion that dies the
// day the forward path adds a single %w.
func TestHandleAntigravityUpstreamErrorSurvivesWrapping(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	parkKey := "conn-wrap-404|gemini-4-argon"
	agRosterMissMu.Lock()
	delete(agRosterMissBlocked, parkKey)
	agRosterMissMu.Unlock()
	t.Cleanup(func() {
		agRosterMissMu.Lock()
		delete(agRosterMissBlocked, parkKey)
		agRosterMissMu.Unlock()
	})

	bare := &proxy.UpstreamError{StatusCode: http.StatusNotFound, Body: []byte("not found")}
	wrapped := fmt.Errorf("forward gemini native: %w", bare)

	handleAntigravityUpstreamError(context.Background(), srv.Client(), "conn-wrap-404", "gemini-4-argon", "tok", "proj", wrapped)

	agRosterMissMu.Lock()
	_, parked := agRosterMissBlocked[parkKey]
	agRosterMissMu.Unlock()
	if !parked {
		t.Fatal("wrapped 404 did not park the (connection, model) pair — the bare type assertion missed the wrapped *UpstreamError")
	}

	// A non-UpstreamError still records nothing and parks nothing.
	handleAntigravityUpstreamError(context.Background(), srv.Client(), "conn-wrap-404", "other-model", "tok", "proj", fmt.Errorf("transport: boom"))
	agRosterMissMu.Lock()
	_, parkedOther := agRosterMissBlocked["conn-wrap-404|other-model"]
	agRosterMissMu.Unlock()
	if parkedOther {
		t.Fatal("non-UpstreamError parked a model")
	}
}

// The 409/429 lane: a wrapped 429 carrying a reset window must still block
// the model until that window.
func TestHandleAntigravityUpstreamErrorBlocksModelOnWrapped429(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	const conn, model = "conn-wrap-429", "gemini-4-argon"
	agQuotaMu.Lock()
	delete(agQuotaCache, conn)
	agQuotaMu.Unlock()
	t.Cleanup(func() {
		agQuotaMu.Lock()
		delete(agQuotaCache, conn)
		agQuotaMu.Unlock()
	})

	wrapped := fmt.Errorf("forward gemini native: %w", &proxy.UpstreamError{
		StatusCode: http.StatusTooManyRequests, Body: []byte(agErrBody429),
	})
	handleAntigravityUpstreamError(context.Background(), srv.Client(), conn, model, "tok", "proj", wrapped)

	agQuotaMu.Lock()
	quota, blocked := agQuotaCache[conn][model]
	agQuotaMu.Unlock()
	if !blocked {
		t.Fatal("wrapped 429 did not block the model")
	}
	if until := time.Until(quota.ResetAt); until <= 0 || until > 3*time.Minute {
		t.Fatalf("ResetAt = %v, want ~120s from now", quota.ResetAt)
	}
}
