package chat

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestHandleChatCompletions_ComboRotatesOnPreOutputBillingQuota pins issue
// #1774: a 200 stream whose first frame is a structured billing-quota error
// is credential-scoped and the stream was never committed, so the combo
// rotates to the next account — sick upstream hit once, healthy member
// serves, the error frame never reaches the client.
func TestHandleChatCompletions_ComboRotatesOnPreOutputBillingQuota(t *testing.T) {
	sickHits := newCounter()
	healthyHits := newCounter()

	sickUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sickHits.inc()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`data: {"id":"gen-sick","object":"chat.completion.chunk","created":1,"model":"sick-model","choices":[],"error":{"code":"insufficient_quota","message":"You exceeded your current quota"}}` + "\n\n"))
	}))
	defer sickUpstream.Close()

	healthyUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		healthyHits.inc()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"healthy answer\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer healthyUpstream.Close()

	repo := seedComboWithTwoUpstreams(t, "combo-preoutput-quota", sickUpstream.URL, healthyUpstream.URL, "preoutput-quota")

	rec := httptest.NewRecorder()
	NewChatHandler(repo).HandleChatCompletions(rec,
		httptest.NewRequest("POST", "/chat/completions",
			strings.NewReader("{\"model\":\"preoutput-quota\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}],\"stream\":true}")))

	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q: %s", ct, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "healthy answer") {
		t.Fatalf("combo did not rotate to the healthy member, got body:\n%s", body)
	}
	if sickHits.get() != 1 {
		t.Fatalf("sick upstream hit %d times, want exactly 1", sickHits.get())
	}
	if healthyHits.get() != 1 {
		t.Fatalf("healthy upstream hit %d times, want exactly 1", healthyHits.get())
	}
	for _, swallowed := range []string{"exceeded your current quota", "gen-sick"} {
		if strings.Contains(body, swallowed) {
			t.Fatalf("swallowed billing-quota frame reached the client (%q): %s", swallowed, body)
		}
	}
}

// TestHandleChatCompletions_ComboDoesNotRotateOnMidStreamBillingQuota pins
// the post-output contract: once output was committed the turn is no longer
// reversible, so the committed output and the error frame are both relayed
// and the chain stops without failing over.
func TestHandleChatCompletions_ComboDoesNotRotateOnMidStreamBillingQuota(t *testing.T) {
	sickHits := newCounter()
	healthyHits := newCounter()

	sickUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sickHits.inc()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		// Output is committed first: the turn is no longer reversible.
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"half an answer\"}}]}\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		// The gap keeps the two frames in separate reads, so the second
		// one arrives after the peeker committed the first.
		time.Sleep(20 * time.Millisecond)
		_, _ = w.Write([]byte(`data: {"choices":[],"error":{"code":"credit_balance_exhausted","message":"credito esaurito"}}` + "\n\n"))
	}))
	defer sickUpstream.Close()

	healthyUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		healthyHits.inc()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"should not be served\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer healthyUpstream.Close()

	repo := seedComboWithTwoUpstreams(t, "combo-midstream-quota", sickUpstream.URL, healthyUpstream.URL, "midstream-quota")

	rec := httptest.NewRecorder()
	NewChatHandler(repo).HandleChatCompletions(rec,
		httptest.NewRequest("POST", "/chat/completions",
			strings.NewReader("{\"model\":\"midstream-quota\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}],\"stream\":true}")))

	body := rec.Body.String()
	if healthyHits.get() != 0 {
		t.Fatalf("healthy member served after a committed quota error, want no failover (hits=%d)", healthyHits.get())
	}
	if sickHits.get() != 1 {
		t.Fatalf("sick upstream hit %d times, want exactly 1", sickHits.get())
	}
	if !strings.Contains(body, "half an answer") {
		t.Fatalf("committed output was dropped: %s", body)
	}
	if !strings.Contains(body, "credito esaurito") {
		t.Fatalf("mid-stream quota error frame not relayed: %s", body)
	}
	if strings.Contains(body, "should not be served") {
		t.Fatalf("healthy member content must not be appended after the mid-stream error: %s", body)
	}
}
