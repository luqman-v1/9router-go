//go:build integration

package integration

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// billingQuotaChunk mimics a provider whose account is out of credit
// answering HTTP 200 with a structured billing-quota frame as the stream's
// first event (issue #1774). The stream was never committed, so the failure
// is credential-scoped and reversible.
const billingQuotaChunk = `data: {"id":"gen-sick-2","object":"chat.completion.chunk","created":1791132819,"model":"sick-model","choices":[],"error":{"code":"insufficient_quota","message":"You exceeded your current quota"}}` + "\n\n"

// quotaStreamResponder answers 200 with only the billing-quota event, then
// closes: no content, no [DONE], the turn never had an answer.
func quotaStreamResponder() http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(billingQuotaChunk))
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
	}
}

// midStreamQuotaResponder answers 200 with a content delta first and the
// billing-quota event second: the turn is committed before the refusal, so
// the failure is no longer reversible.
func midStreamQuotaResponder() http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"id\":\"gen-sick-2\",\"object\":\"chat.completion.chunk\",\"created\":1791132819,\"model\":\"sick-model\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"half an answer\"},\"finish_reason\":null}]}\n\n"))
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		// The gap keeps the two frames in separate reads, so the quota
		// frame arrives after the peeker committed the content.
		<-time.After(20 * time.Millisecond)
		_, _ = w.Write([]byte(billingQuotaChunk))
	}
}

// TestComboRotatesOnPreOutputBillingQuota pins issue #1774: the first
// request is served by the healthy member — the sick account is hit once,
// no error frame reaches the client — because a pre-output billing-quota
// frame is credential-scoped and the stream was never committed.
func TestComboRotatesOnPreOutputBillingQuota(t *testing.T) {
	env := newEnv(t)

	sick := env.NewUpstream(t, quotaStreamResponder())
	well := env.NewUpstream(t, streamResponder())

	env.AddConnection(t, "conn-sick", "deepseek", "Sick Account", sick, "sk-sick")
	env.AddConnection(t, "conn-well", "groq", "Well Account", well, "sk-well")
	env.AddCombo(t, "combo-1", "wombo", []string{"deepseek/sick-model", "groq/good-model"})

	resp := env.Post(t, "/v1/chat/completions", ChatBody("wombo", true))
	if resp.Status != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions = %d, want 200 from the healthy member (body: %s)",
			resp.Status, truncate(resp.Body))
	}
	body := string(resp.Body)
	if !strings.Contains(body, "streamed ") {
		t.Errorf("first stream missing the healthy member content: %q", truncate(resp.Body))
	}
	for _, swallowed := range []string{"insufficient_quota", "exceeded your current quota", "gen-sick-2"} {
		if strings.Contains(body, swallowed) {
			t.Errorf("first stream relays the swallowed billing-quota frame %q: %q", swallowed, truncate(resp.Body))
		}
	}
	if got := sick.Count(); got != 1 {
		t.Fatalf("sick upstream received %d requests, want 1", got)
	}
	if got := well.Count(); got != 1 {
		t.Fatalf("healthy upstream received %d requests, want 1", got)
	}
	if got := well.Last(t).Model(t); got != "good-model" {
		t.Errorf("healthy upstream model = %q, want the combo's second member model", got)
	}
}

// TestComboDoesNotRotateOnMidStreamBillingQuota pins the post-output
// contract: once output was committed the turn is no longer reversible, so
// the healthy member is never tried, the committed output stays, and the
// error frame is relayed as the chain's stop.
func TestComboDoesNotRotateOnMidStreamBillingQuota(t *testing.T) {
	env := newEnv(t)

	sick := env.NewUpstream(t, midStreamQuotaResponder())
	well := env.NewUpstream(t, streamResponder())

	env.AddConnection(t, "conn-sick", "deepseek", "Sick Account", sick, "sk-sick")
	env.AddConnection(t, "conn-well", "groq", "Well Account", well, "sk-well")
	env.AddCombo(t, "combo-1", "wombo", []string{"deepseek/sick-model", "groq/good-model"})

	resp := env.Post(t, "/v1/chat/completions", ChatBody("wombo", true))
	body := string(resp.Body)
	if !strings.Contains(body, "half an answer") {
		t.Errorf("committed output was dropped: %q", truncate(resp.Body))
	}
	if !strings.Contains(body, "exceeded your current quota") {
		t.Errorf("mid-stream quota error frame not relayed: %q", truncate(resp.Body))
	}
	if got := well.Count(); got != 0 {
		t.Errorf("healthy upstream received %d requests, want 0 (no failover after commit)", got)
	}
	if got := sick.Count(); got != 1 {
		t.Errorf("sick upstream received %d requests, want 1", got)
	}
}
