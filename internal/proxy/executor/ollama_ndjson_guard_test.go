package executor

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
)

// Ollama's native streaming protocol is NDJSON, not SSE, so an ollama-family
// upstream answers a healthy stream with `application/x-ndjson` and one JSON
// object per line. The non-SSE guard read that 200 as a suspect single
// document, failed to parse the concatenated lines, and answered 502 — the
// client lost a stream that was never broken (upstream a63ed187).
//
// The exemption is scoped to ollama-family providers: the same content-type
// from any other upstream is still the anomaly the guard exists for.
func TestForwardOpenAI_OllamaNDJSONStreamsPastNonSSEGuard(t *testing.T) {
	ndjson := strings.Join([]string{
		`{"model":"gpt-oss:120b","created_at":"2026-12-02T02:56:01Z","message":{"role":"assistant","content":""},"done":false}`,
		`{"model":"gpt-oss:120b","created_at":"2026-12-02T02:56:02Z","message":{"role":"assistant","content":"OK"},"done":false}`,
		`{"model":"gpt-oss:120b","created_at":"2026-12-02T02:56:03Z","message":{"role":"assistant","content":""},"done":true}`,
	}, "\n") + "\n"

	tests := []struct {
		name        string
		provider    string
		contentType string
		body        string
		wantErr     bool
	}{
		{name: "ollama cloud ndjson streams", provider: "ollama", contentType: "application/x-ndjson", body: ndjson},
		{name: "ollama local ndjson streams", provider: "ollama-local", contentType: "application/x-ndjson", body: ndjson},
		{name: "non-ollama ndjson stays an anomaly", provider: "openai", contentType: "application/x-ndjson", body: ndjson, wantErr: true},
		{name: "ollama html error page still blocked", provider: "ollama", contentType: "text/html", body: "<html><title>Bad Gateway</title></html>", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tt.contentType)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()

			rec := httptest.NewRecorder()
			err := ForwardOpenAI(rec, &Request{
				Ctx:      t.Context(),
				Client:   srv.Client(),
				Config:   &providers.ProviderConfig{BaseURL: srv.URL + "/api/chat"},
				Provider: tt.provider,
				APIKey:   "k",
				Body:     []byte(`{"model":"gpt-oss:120b","messages":[{"role":"user","content":"say OK"}],"stream":true}`),
				IsStream: true,
			})

			if tt.wantErr {
				var ue *proxy.UpstreamError
				if !errors.As(err, &ue) {
					t.Fatalf("error = %v, want *proxy.UpstreamError: the guard must keep blocking %s for %s", err, tt.contentType, tt.provider)
				}
				if ue.StatusCode != http.StatusBadGateway {
					t.Errorf("StatusCode = %d, want 502 so the router fails over", ue.StatusCode)
				}
				return
			}

			if err != nil {
				t.Fatalf("ForwardOpenAI: %v (a healthy ollama ndjson stream must not be rejected)", err)
			}
			if got := rec.Header().Get("Content-Type"); got != "application/x-ndjson" {
				t.Fatalf("Content-Type = %q, want the upstream's application/x-ndjson", got)
			}
			out := rec.Body.String()
			if out != ndjson {
				t.Fatalf("client body = %q, want the upstream bytes intact %q", out, ndjson)
			}
			if strings.Contains(out, "[DONE]") || strings.Contains(out, "finish_reason") {
				t.Fatalf("client stream carries frames the upstream never sent: %q", out)
			}
		})
	}
}
