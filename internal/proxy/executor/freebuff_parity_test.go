package executor

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The Freebuff upstream rejects requests that do not carry the CLI's own
// identity headers, and it counts every request against the client id it
// declares. These tests pin the wire contract the shipped CLI (0.2.38)
// produces, so a change that stops looking like the CLI is caught here.

func TestFreebuff_IdentityHeaders(t *testing.T) {
	req, err := http.NewRequest(http.MethodPost, "https://www.codebuff.com/api/v1/chat/completions", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	applyFreebuffIdentityHeaders(req)

	if got := req.Header.Get(freebuffClientVersionHeader); got != freebuffCLIVersion {
		t.Errorf("%s = %q, want %q", freebuffClientVersionHeader, got, freebuffCLIVersion)
	}
	if got := req.Header.Get(freebuffClientHeader); got != freebuffClientHeaderValue {
		t.Errorf("%s = %q, want %q", freebuffClientHeader, got, freebuffClientHeaderValue)
	}
	env := req.Header.Get(freebuffEnvHeader)
	if !strings.HasPrefix(env, "v1;") {
		t.Errorf("%s = %q, want a v1 fingerprint", freebuffEnvHeader, env)
	}
	for _, key := range []string{"in=", "out=", "tp=", "term=", "sz=", "ci=", "px=", "tls="} {
		if !strings.Contains(env, key) {
			t.Errorf("%s is missing %q: %q", freebuffEnvHeader, key, env)
		}
	}
}

func TestFreebuff_ClientIDIsPerRun(t *testing.T) {
	first := freebuffClientID()
	second := freebuffClientID()
	if first == "" {
		t.Fatal("client id must not be empty")
	}
	if first == second {
		t.Errorf("client id must differ per run, got %q twice", first)
	}
	if strings.HasPrefix(first, "9router-") {
		t.Errorf("client id must not carry router branding, got %q", first)
	}
}

func TestFreebuff_AgentIDPrefersCatalog(t *testing.T) {
	var catalogCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != freebuffCatalogPath {
			http.NotFound(w, r)
			return
		}
		catalogCalls++
		if got := r.Header.Get(freebuffCatalogProtocolHeader); got != freebuffCatalogProtocolValue {
			t.Errorf("%s = %q, want %q", freebuffCatalogProtocolHeader, got, freebuffCatalogProtocolValue)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"rows":[{"key":"deepseek/deepseek-v4-flash","handle":"base3-free-from-catalog"}]}`))
	}))
	defer srv.Close()

	agent := freebuffAgentIDForModel(context.Background(), srv.Client(), srv.URL, "tok", "deepseek/deepseek-v4-flash")
	if agent != "base3-free-from-catalog" {
		t.Errorf("agent id = %q, want the catalog handle", agent)
	}
	if catalogCalls != 1 {
		t.Errorf("catalog calls = %d, want 1", catalogCalls)
	}

	// The second lookup must be served from the cache, not refetched.
	agent = freebuffAgentIDForModel(context.Background(), srv.Client(), srv.URL, "tok", "deepseek/deepseek-v4-flash")
	if agent != "base3-free-from-catalog" {
		t.Errorf("cached agent id = %q, want the catalog handle", agent)
	}
	if catalogCalls != 1 {
		t.Errorf("catalog calls = %d, want the catalog cached after the first fetch", catalogCalls)
	}
}

func TestFreebuff_AgentIDFallsBackToTable(t *testing.T) {
	// A catalog the server refuses must not break the run: the hardcoded
	// table is the fallback.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer srv.Close()

	agent := freebuffAgentIDForModel(context.Background(), srv.Client(), srv.URL, "tok", "z-ai/glm-5.2")
	if agent != "base3-free-glm" {
		t.Errorf("agent id = %q, want the table fallback base3-free-glm", agent)
	}
}

func TestFreebuff_FinishRunCarriesAccounting(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	finishFreebuffRun(context.Background(), srv.Client(), srv.URL, "tok", "run-1", "completed", nil)

	for _, key := range []string{"action", "runId", "status", "totalSteps", "directCredits", "totalCredits", "steps"} {
		if _, ok := body[key]; !ok {
			t.Errorf("finish body is missing %q: %v", key, body)
		}
	}
	if body["action"] != "FINISH" {
		t.Errorf("action = %v, want FINISH", body["action"])
	}
}
