package executor

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/providers"
)

// proxy.DoRequest converts every non-200 into *proxy.UpstreamError with a nil
// response, so a stale session on the chat call (428 waiting_room_required,
// 409 session_superseded, 410 session_expired) used to die in the error branch
// as an opaque "freebuff upstream" failure: the recovery block keyed on
// resp.StatusCode was dead. The stale status must be unwrapped from the error
// and drive the existing recovery — drop the lease, clear the session,
// re-claim, retry the chat once.
func TestForwardFreebuff_StaleSessionRecoveryReclaimsAndRetries(t *testing.T) {
	var chatCalls, admissionCalls int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == freebuffAdmissionPath:
			atomic.AddInt64(&admissionCalls, 1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"active","instanceId":"inst-stale-1","expiresAt":"2099-01-01T00:00:00Z"}`))
		case r.URL.Path == freebuffRunPath:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"runId":"run-stale-1"}`))
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			if atomic.AddInt64(&chatCalls, 1) == 1 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":"session_superseded","message":"session superseded"}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"recovered"},"finish_reason":"stop"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	token, model := "auth-"+"credential", "deepseek/deepseek-v4-flash"
	clearFreebuffSession(token, model)

	rec := httptest.NewRecorder()
	err := ForwardFreebuff(rec, &Request{
		Ctx:    context.Background(),
		Client: ts.Client(),
		Config: &providers.ProviderConfig{
			BaseURL: ts.URL + "/chat/completions",
		},
		APIKey:   token,
		Body:     []byte(`{"model":"deepseek/deepseek-v4-flash","messages":[{"role":"user","content":"Hi"}]}`),
		IsStream: false,
	})
	if err != nil {
		t.Fatalf("ForwardFreebuff after a stale 409 session: %v", err)
	}
	if got := atomic.LoadInt64(&chatCalls); got != 2 {
		t.Errorf("expected 2 chat calls (stale 409 then retry), got %d", got)
	}
	if got := atomic.LoadInt64(&admissionCalls); got != 2 {
		t.Errorf("expected the session to be re-claimed (2 admission calls), got %d", got)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200 after recovery, got %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.UnmarshalRead(rec.Body, &out); err != nil {
		t.Fatalf("parse completion body %s: %v", rec.Body.String(), err)
	}
	if len(out.Choices) != 1 || out.Choices[0].Message.Content != "recovered" {
		t.Errorf("expected the retried completion, got %+v", out)
	}

	// The re-claim must also re-cache the fresh session.
	if sess, ok := getFreebuffSession(token, model); !ok || sess.InstanceID != "inst-stale-1" {
		t.Errorf("expected the reclaimed session to be cached, got %+v ok=%v", sess, ok)
	}
}
