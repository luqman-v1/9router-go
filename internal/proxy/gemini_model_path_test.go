package proxy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/providers"
)

// TestForwardGeminiModelStaysOneSegment pins the boundary with a benign
// synthetic id: a "/" in the model must not add a path segment and a "?" must
// not open a query, or the gateway would address a resource the router never
// resolved.
func TestForwardGeminiModelStaysOneSegment(t *testing.T) {
	var gotPath, gotQuery string
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotPath, gotQuery = r.URL.EscapedPath(), r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`))
	}))
	defer srv.Close()

	cfg := &providers.ProviderConfig{BaseURL: srv.URL}
	body := `{"model":"synthetic/model-v1","messages":[{"role":"user","content":"hi"}]}`
	resp, err := ForwardGemini(context.Background(), srv.Client(), cfg, "fake-key", body, false, "", "synthetic/model-v1", "")
	if err != nil {
		t.Fatalf("ForwardGemini() error = %v", err)
	}
	defer resp.Body.Close()

	if hits.Load() != 1 {
		t.Fatalf("upstream hits = %d, want 1", hits.Load())
	}
	wantPath := "/v1beta/models/synthetic%2Fmodel-v1:generateContent"
	if gotPath != wantPath {
		t.Errorf("upstream path = %q, want %q", gotPath, wantPath)
	}
	if gotQuery != "" {
		t.Errorf("upstream query = %q, want none", gotQuery)
	}
}

// TestForwardGeminiRefusesDotModel: "." and ".." survive escaping and path
// normalization moves them, so the request must be refused before dialing.
func TestForwardGeminiRefusesDotModel(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	defer srv.Close()

	cfg := &providers.ProviderConfig{BaseURL: srv.URL}
	for _, model := range []string{"", ".", ".."} {
		body := `{"model":"` + model + `","messages":[{"role":"user","content":"hi"}]}`
		_, err := ForwardGemini(context.Background(), srv.Client(), cfg, "fake-key", body, false, "", model, "")
		if err == nil {
			t.Errorf("ForwardGemini(model %q) error = nil, want refusal", model)
			continue
		}
		var ue *UpstreamError
		if !errors.As(err, &ue) {
			t.Errorf("ForwardGemini(model %q) error type = %T, want *UpstreamError", model, err)
			continue
		}
		if ue.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("ForwardGemini(model %q) status = %d, want 422", model, ue.StatusCode)
		}
		if !strings.Contains(string(ue.Body), "model must not be empty") {
			t.Errorf("ForwardGemini(model %q) body = %s, want the refusal message", model, ue.Body)
		}
	}
	if hits.Load() != 0 {
		t.Errorf("upstream hits = %d, want 0 (refused before dialing)", hits.Load())
	}
}
