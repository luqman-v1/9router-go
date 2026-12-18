package chat

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/providers"
)

// Lane-level pins for the #2713 wiring on the chat handler's own streaming
// lane (non-executor providers). The executor lane is covered by
// internal/proxy/executor/stream_recovery_test.go.

func laneStreamServer(t *testing.T, hits *atomic.Int32, continuationBody *string, mu *sync.Mutex) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		w.Header().Set(constants.HeaderContentType, constants.ContentTypeEventStream)
		w.WriteHeader(http.StatusOK)
		if n == 2 && continuationBody != nil {
			var payload struct {
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			last := payload.Messages[len(payload.Messages)-1]
			mu.Lock()
			*continuationBody = last.Role + "|" + last.Content
			mu.Unlock()
			_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"quick brown fox jumps\"}}]}\n\n" +
				"data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
				"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":7}}\n\n" +
				"data: [DONE]\n\n"))
			return
		}
		if n == 1 && continuationBody != nil {
			_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"The quick brown fox\"}}]}\n\n" +
				"data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"length\"}]}\n\n" +
				"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":3}}\n\n" +
				"data: [DONE]\n\n"))
			return
		}
		// Truncation case: one frame, then the connection closes.
		_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"par\"}}]}\n\n"))
	}))
}

func TestForwardRequest_StreamRecoveryRetriesTruncation(t *testing.T) {
	t.Setenv("STREAM_RECOVERY_ENABLED", "1")
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(constants.HeaderContentType, constants.ContentTypeEventStream)
		w.WriteHeader(http.StatusOK)
		if hits.Add(1) == 1 {
			_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"par\"}}]}\n\n"))
			return
		}
		_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"recovered\"}}]}\n\n" +
			"data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
			"data: [DONE]\n\n"))
	}))
	defer srv.Close()
	h, cleanup := setupHandlerForForward(t)
	defer cleanup()

	cfg := &providers.ProviderConfig{BaseURL: srv.URL, AuthHeader: constants.HeaderAuthorization, StaticHeaders: map[string]string{}}
	rec := httptest.NewRecorder()
	body := []byte(`{"model":"x","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	if err := h.forwardRequest(context.Background(), rec, cfg, "k", body, true, false, &streamMetrics{}, nil, "openai", false, false); err != nil {
		t.Fatalf("forwardRequest: %v", err)
	}
	out := rec.Body.String()
	if got := hits.Load(); got != 2 {
		t.Errorf("upstream hits = %d, want 2 (one invisible retry)", got)
	}
	if !strings.Contains(out, "recovered") {
		t.Errorf("second attempt's frames missing from the relay:\n%s", out)
	}
	if strings.Contains(out, `"content":"par"`) {
		t.Errorf("first attempt's held bytes leaked to the client:\n%s", out)
	}
	if strings.Count(out, "data: [DONE]") != 1 {
		t.Errorf("want exactly one [DONE], got:\n%s", out)
	}
}

func TestForwardRequest_LengthContinuationExtends(t *testing.T) {
	t.Setenv("STREAM_LENGTH_CONTINUATION_ENABLED", "1")
	var hits atomic.Int32
	var mu sync.Mutex
	var continuationBody string
	srv := laneStreamServer(t, &hits, &continuationBody, &mu)
	defer srv.Close()
	h, cleanup := setupHandlerForForward(t)
	defer cleanup()

	cfg := &providers.ProviderConfig{BaseURL: srv.URL, AuthHeader: constants.HeaderAuthorization, StaticHeaders: map[string]string{}}
	rec := httptest.NewRecorder()
	body := []byte(`{"model":"x","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	if err := h.forwardRequest(context.Background(), rec, cfg, "k", body, true, false, &streamMetrics{}, nil, "openai", false, false); err != nil {
		t.Fatalf("forwardRequest: %v", err)
	}
	out := rec.Body.String()
	if got := hits.Load(); got != 2 {
		t.Fatalf("upstream hits = %d, want 2 (original + one bounded continuation)", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(continuationBody, "assistant|The quick brown fox") {
		t.Errorf("continuation request missing the assistant prefill: %q", continuationBody)
	}
	if !strings.Contains(out, "jumps") {
		t.Errorf("continuation suffix missing from the relay:\n%s", out)
	}
	if strings.Count(out, "data: [DONE]") != 1 {
		t.Errorf("want exactly one [DONE], got:\n%s", out)
	}
	if strings.Count(out, `"finish_reason"`) != 1 {
		t.Errorf("want exactly one terminal, got:\n%s", out)
	}
	if !strings.Contains(out, `"completion_tokens":10`) {
		t.Errorf("usage must sum both runs, got:\n%s", out)
	}
}
