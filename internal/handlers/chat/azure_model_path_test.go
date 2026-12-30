package chat

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy/executor"
)

// TestForwardAzureRequest_EscapesDeploymentSegment pins the boundary with a
// benign synthetic deployment: a "/" must stay inside the deployments segment
// and a "?" must not open the api-version query.
func TestForwardAzureRequest_EscapesDeploymentSegment(t *testing.T) {
	var gotPath, gotQuery string
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotPath, gotQuery = r.URL.EscapedPath(), r.URL.RawQuery
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"id":"x","choices":[{"message":{"content":"ok"}}],"usage":{}}`))
	}))
	defer srv.Close()

	t.Setenv("AZURE_ENDPOINT", srv.URL)
	t.Setenv("AZURE_DEPLOYMENT", "synthetic/deployment-v1")
	t.Setenv("AZURE_API_VERSION", "2024-10-01-preview")

	rec := httptest.NewRecorder()
	err := executor.ForwardAzure(rec, &executor.Request{
		Client: srv.Client(),
		Config: &providers.ProviderConfig{},
		APIKey: "sk-azure",
		Body:   []byte(`{"model":"synthetic/deployment-v1","messages":[]}`),
	})
	if err != nil {
		t.Fatalf("ForwardAzure() error = %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("upstream hits = %d, want 1", hits.Load())
	}
	wantPath := "/openai/deployments/synthetic%2Fdeployment-v1/chat/completions"
	if gotPath != wantPath {
		t.Errorf("upstream path = %q, want %q", gotPath, wantPath)
	}
	if gotQuery != "api-version=2024-10-01-preview" {
		t.Errorf("upstream query = %q, want only api-version", gotQuery)
	}
}

// TestForwardAzureRequest_RefusesDotDeployment: the request is refused before
// the upstream is dialed, with a request-scoped status a client can act on.
func TestForwardAzureRequest_RefusesDotDeployment(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	defer srv.Close()

	for _, tc := range []struct{ name, env, model string }{
		{name: "dot", env: ".", model: "gpt-4"},
		{name: "dotdot", env: "..", model: "gpt-4"},
		{name: "empty env falls back to dot model", env: "", model: "."},
	} {
		t.Setenv("AZURE_ENDPOINT", srv.URL)
		t.Setenv("AZURE_DEPLOYMENT", tc.env)
		rec := httptest.NewRecorder()
		err := executor.ForwardAzure(rec, &executor.Request{
			Client: srv.Client(),
			Config: &providers.ProviderConfig{},
			APIKey: "sk-azure",
			Body:   []byte(`{"model":"` + tc.model + `","messages":[]}`),
		})
		if err == nil {
			t.Errorf("ForwardAzure(%s) error = nil, want refusal", tc.name)
			continue
		}
		var ue *upstreamError
		if !errors.As(err, &ue) {
			t.Errorf("ForwardAzure(%s) error type = %T, want *upstreamError", tc.name, err)
			continue
		}
		if ue.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("ForwardAzure(%s) status = %d, want 422", tc.name, ue.StatusCode)
		}
		if !strings.Contains(string(ue.Body), "model must not be empty") {
			t.Errorf("ForwardAzure(%s) body = %s, want the refusal message", tc.name, ue.Body)
		}
	}
	if hits.Load() != 0 {
		t.Errorf("upstream hits = %d, want 0 (refused before dialing)", hits.Load())
	}
}
