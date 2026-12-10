package executor

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/providers"
)

// A Vibe-scoped key is billed against its own allowance only when the request
// announces the Vibe call site (upstream decolua/9router#e1dbbd82). A missing
// label means Mistral draws api_budget and a key with vibe_budget left 402s.
func TestNormalizeMistralVibeRequestFillsCallSource(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
	}{
		{"absent", `{"model":"glm-5.3","messages":[]}`, "vibe_code"},
		{"empty", `{"model":"glm-5.3","metadata":{"call_source":""},"messages":[]}`, "vibe_code"},
		{"responses shape", `{"model":"glm-5.3","input":"hi"}`, "vibe_code"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var chat map[string]any
			if err := json.Unmarshal(normalizeMistralVibeRequest([]byte(tc.body)), &chat); err != nil {
				t.Fatalf("decode normalized request: %v", err)
			}
			metadata, _ := chat["metadata"].(map[string]any)
			if metadata == nil {
				t.Fatalf("metadata missing entirely: %v", chat)
			}
			if got := metadata["call_source"]; got != tc.want {
				t.Errorf("call_source = %v, want %v", got, tc.want)
			}
		})
	}
}

// The client's own value wins, and a metadata member that is not an object is
// left exactly as it was sent.
func TestNormalizeMistralVibeRequestPreservesClientCallSource(t *testing.T) {
	var chat map[string]any
	if err := json.Unmarshal(normalizeMistralVibeRequest([]byte(
		`{"model":"glm-5.3","metadata":{"call_source":"my_app"},"messages":[]}`)), &chat); err != nil {
		t.Fatalf("decode normalized request: %v", err)
	}
	metadata := chat["metadata"].(map[string]any)
	if got := metadata["call_source"]; got != "my_app" {
		t.Errorf("explicit call_source overwritten: %v", got)
	}

	var chat2 map[string]any
	if err := json.Unmarshal(normalizeMistralVibeRequest([]byte(
		`{"model":"glm-5.3","metadata":"not-an-object","messages":[]}`)), &chat2); err != nil {
		t.Fatalf("decode normalized request: %v", err)
	}
	if got := chat2["metadata"]; got != "not-an-object" {
		t.Errorf("non-object metadata rewritten: %v", got)
	}
}

// The wire proof: the body that actually leaves the gateway carries the label.
func TestForwardMistralSendsCallSourceOnVibeLane(t *testing.T) {
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()

	req := &Request{
		Ctx:      context.Background(),
		Client:   srv.Client(),
		Config:   &providers.ProviderConfig{BaseURL: srv.URL, AuthScheme: "bearer", AuthHeader: "Authorization"},
		Provider: "mistral",
		APIKey:   "test",
		ConnData: map[string]any{"usageLane": "vibe"},
		Body:     []byte(`{"model":"mistral-large","messages":[{"role":"user","content":"hi"}]}`),
	}
	if err := ForwardMistral(httptest.NewRecorder(), req); err != nil {
		t.Fatalf("ForwardMistral: %v", err)
	}
	var sent map[string]any
	if err := json.Unmarshal(gotBody, &sent); err != nil {
		t.Fatalf("upstream body not JSON: %s", gotBody)
	}
	metadata, _ := sent["metadata"].(map[string]any)
	if metadata == nil || metadata["call_source"] != "vibe_code" {
		t.Errorf("upstream body carries call_source = %v, want vibe_code: %s", metadata, gotBody)
	}
}

// An ordinary Mistral connection is not Vibe-scoped and carries no label.
func TestForwardMistralSendsNoCallSourceOnAPILane(t *testing.T) {
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()

	req := &Request{
		Ctx:      context.Background(),
		Client:   srv.Client(),
		Config:   &providers.ProviderConfig{BaseURL: srv.URL, AuthScheme: "bearer", AuthHeader: "Authorization"},
		Provider: "mistral",
		APIKey:   "test",
		ConnData: map[string]any{"usageLane": "api"},
		Body:     []byte(`{"model":"mistral-large","messages":[{"role":"user","content":"hi"}]}`),
	}
	if err := ForwardMistral(httptest.NewRecorder(), req); err != nil {
		t.Fatalf("ForwardMistral: %v", err)
	}
	if strings.Contains(string(gotBody), "call_source") {
		t.Errorf("API lane must carry no call_source: %s", gotBody)
	}
}
