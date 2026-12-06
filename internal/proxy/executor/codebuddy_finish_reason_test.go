package executor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/providers"
)

func TestForwardCodebuddyCN_NormalizesEmptyFinishReasonSSE(t *testing.T) {
	runStream := func(t *testing.T, upstreamBody string) (string, error) {
		t.Helper()
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(upstreamBody))
		}))
		defer ts.Close()

		rec := httptest.NewRecorder()
		req := &Request{
			Ctx:      context.Background(),
			Client:   ts.Client(),
			Config:   &providers.ProviderConfig{BaseURL: ts.URL},
			APIKey:   "test-token",
			IsStream: true,
			Body:     []byte(`{"model":"glm-5.2","messages":[{"role":"user","content":"hi"}]}`),
		}
		err := ForwardCodebuddyCN(rec, req)
		return rec.Body.String(), err
	}

	t.Run("rewrites empty finish_reason to null and injects stop for text turn", func(t *testing.T) {
		upstream := strings.Join([]string{
			`data: {"id":"cb-1","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":""}]}`,
			`data: [DONE]`,
		}, "\n\n") + "\n\n"

		out, err := runStream(t, upstream)
		if err != nil {
			t.Fatalf("ForwardCodebuddyCN: %v", err)
		}
		if strings.Contains(out, `"finish_reason":""`) {
			t.Fatalf("empty finish_reason leaked to client: %q", out)
		}
		if !strings.Contains(out, `"finish_reason":null`) {
			t.Fatalf("expected finish_reason:null on normalized delta chunk, got %q", out)
		}
		if !strings.Contains(out, `"finish_reason":"stop"`) {
			t.Fatalf("expected injected finish_reason:stop terminal, got %q", out)
		}
		if got := strings.Count(out, "data: [DONE]"); got != 1 {
			t.Fatalf("expected 1 [DONE] sentinel, got %d in %q", got, out)
		}
	})

	t.Run("rewrites empty finish_reason to null and injects tool_calls for tool turn", func(t *testing.T) {
		upstream := strings.Join([]string{
			`data: {"id":"cb-2","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"bash","arguments":"{}"}}]},"finish_reason":""}]}`,
			`data: [DONE]`,
			`data: [DONE]`,
		}, "\n\n") + "\n\n"

		out, err := runStream(t, upstream)
		if err != nil {
			t.Fatalf("ForwardCodebuddyCN: %v", err)
		}
		if strings.Contains(out, `"finish_reason":""`) {
			t.Fatalf("empty finish_reason leaked to client: %q", out)
		}
		if !strings.Contains(out, `"finish_reason":null`) {
			t.Fatalf("expected finish_reason:null on normalized delta chunk, got %q", out)
		}
		if !strings.Contains(out, `"finish_reason":"tool_calls"`) {
			t.Fatalf("expected injected finish_reason:tool_calls terminal, got %q", out)
		}
		if got := strings.Count(out, "data: [DONE]"); got != 1 {
			t.Fatalf("expected duplicate [DONE] collapsed to 1, got %d in %q", got, out)
		}
	})

	t.Run("preserves real upstream finish_reason without injecting duplicate", func(t *testing.T) {
		upstream := strings.Join([]string{
			`data: {"id":"cb-3","choices":[{"index":0,"delta":{"content":"done"},"finish_reason":"stop"}]}`,
			`data: [DONE]`,
		}, "\n\n") + "\n\n"

		out, err := runStream(t, upstream)
		if err != nil {
			t.Fatalf("ForwardCodebuddyCN: %v", err)
		}
		if got := strings.Count(out, `"finish_reason":"stop"`); got != 1 {
			t.Fatalf("expected exactly 1 stop terminal, got %d in %q", got, out)
		}
	})

	t.Run("error-only stream closes with error frame and never invents finish", func(t *testing.T) {
		upstream := strings.Join([]string{
			`data: {"error":{"message":"upstream overloaded","code":503}}`,
			`data: [DONE]`,
		}, "\n\n") + "\n\n"

		out, err := runStream(t, upstream)
		if err == nil {
			t.Fatalf("expected upstream failure on error-only stream, got nil (out=%q)", out)
		}
		if strings.Contains(out, `"finish_reason":"stop"`) || strings.Contains(out, `"finish_reason":"tool_calls"`) {
			t.Fatalf("error-only stream must never invent a successful finish, got %q", out)
		}
	})
}
