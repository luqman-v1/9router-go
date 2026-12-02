package chat

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A structured billing-quota rejection (insufficient_quota /
// credit_balance_exhausted) that arrives before any output commits the stream
// is credential-scoped and reversible: the combo must fail over to the next
// member instead of parking the model. A generic in-band error (numeric code)
// still stops the chain — that contract is pinned by
// TestHandleChatCompletions_ComboDoesNotFailoverOnInbandError.
func TestHandleChatCompletions_ComboFailsOverOnPreOutputBillingQuota(t *testing.T) {
	sickHits := newCounter()

	sickUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sickHits.inc()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"error\":{\"code\":\"insufficient_quota\",\"message\":\"You exceeded your current quota\"}}\n\n"))
	}))
	defer sickUpstream.Close()

	healthyUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"healthy answer\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer healthyUpstream.Close()

	repo := seedComboWithTwoUpstreams(t, "combo-billing-quota", sickUpstream.URL, healthyUpstream.URL, "billing-quota-test")

	rec := httptest.NewRecorder()
	NewChatHandler(repo).HandleChatCompletions(rec,
		httptest.NewRequest("POST", "/chat/completions",
			strings.NewReader("{\"model\":\"billing-quota-test\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}],\"stream\":true}")))

	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q: %s", ct, rec.Body.String())
	}
	if sickHits.get() != 1 {
		t.Fatalf("sick upstream hit %d times, want exactly 1", sickHits.get())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "healthy answer") {
		t.Fatalf("healthy member content must be served after the pre-output billing-quota rejection, got:\n%s", body)
	}
	if strings.Contains(body, "insufficient_quota") {
		t.Fatalf("the pre-output billing-quota error frame must not reach the client, got:\n%s", body)
	}
}

// Once output has committed the stream, a billing-quota code must NOT trigger
// failover: the client has seen the turn, replay is forbidden, and the error
// frame is relayed as the terminal answer.
func TestHandleChatCompletions_NoFailoverOnPostOutputBillingQuota(t *testing.T) {
	sickHits := newCounter()

	sickUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sickHits.inc()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"partial answer\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"error\":{\"code\":\"insufficient_quota\",\"message\":\"spent mid-turn\"}}\n\n"))
	}))
	defer sickUpstream.Close()

	healthyUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"should not be served\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer healthyUpstream.Close()

	repo := seedComboWithTwoUpstreams(t, "combo-billing-quota-post", sickUpstream.URL, healthyUpstream.URL, "billing-quota-post-test")

	rec := httptest.NewRecorder()
	NewChatHandler(repo).HandleChatCompletions(rec,
		httptest.NewRequest("POST", "/chat/completions",
			strings.NewReader("{\"model\":\"billing-quota-post-test\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}],\"stream\":true}")))

	if sickHits.get() != 1 {
		t.Fatalf("sick upstream hit %d times, want exactly 1 (no failover after committed output)", sickHits.get())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "partial answer") {
		t.Fatalf("committed output must reach the client, got:\n%s", body)
	}
	if strings.Contains(body, "should not be served") {
		t.Fatalf("healthy member content must not follow committed output, got:\n%s", body)
	}
	if !strings.Contains(body, "spent mid-turn") {
		t.Fatalf("post-output in-band error frame must be relayed to the client, got:\n%s", body)
	}
}
