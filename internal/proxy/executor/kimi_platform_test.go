package executor

import (
	"context"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/translator"
)

// A Moonshot platform API key (any apikey credential that is not a Kimi Code
// sk-kimi-* key) must travel to api.moonshot.ai, not the Kimi Code coding
// endpoint — upstream decolua/9router 107ee2be.
func TestForwardKimi_PlatformKeyRoutesToPlatformLanes(t *testing.T) {
	probe := newKimiProbe(t, kimiChatReply)
	restore := kimiPlatformBaseURL
	kimiPlatformBaseURL = probe.server.URL
	t.Cleanup(func() { kimiPlatformBaseURL = restore })

	platformKey := "sk-" + "moonshotplatformkey123"
	rec := httptest.NewRecorder()
	req := &Request{
		Ctx:      context.Background(),
		Client:   probe.server.Client(),
		Config:   kimiTestConfig(probe),
		APIKey:   platformKey,
		AuthType: "apikey",
		Body:     []byte(`{"model":"kimi-k3","messages":[{"role":"user","content":"hi"}],"stream":true}`),
		IsStream: true,
	}
	if err := ForwardKimi(rec, req); err != nil {
		t.Fatalf("ForwardKimi: %v", err)
	}
	if probe.path != "/v1/chat/completions" {
		t.Fatalf("a platform key must hit the platform chat endpoint, got %q", probe.path)
	}
}

func TestForwardKimi_PlatformKeyResponsesLane(t *testing.T) {
	probe := newKimiProbe(t, kimiResponsesReply)
	restore := kimiPlatformBaseURL
	kimiPlatformBaseURL = probe.server.URL
	t.Cleanup(func() { kimiPlatformBaseURL = restore })

	platformKey := "sk-" + "moonshotplatformkey123"
	rec := httptest.NewRecorder()
	ctx := translator.WithClientFormat(context.Background(), translator.ClientFormatResponses)
	req := &Request{
		Ctx:      ctx,
		Client:   probe.server.Client(),
		Config:   kimiTestConfig(probe),
		APIKey:   platformKey,
		AuthType: "apikey",
		Body:     []byte(`{"model":"kimi-k3","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}],"stream":true}`),
		IsStream: true,
	}
	if err := ForwardKimi(rec, req); err != nil {
		t.Fatalf("ForwardKimi: %v", err)
	}
	if probe.path != "/v1/responses" {
		t.Fatalf("a platform key must hit the platform responses endpoint, got %q", probe.path)
	}
}

// Kimi Code credentials stay on the coding endpoint: an sk-kimi-* key and any
// OAuth connection keep today's URLs byte for byte.
func TestForwardKimi_KimiCodeCredentialsStayOnCoding(t *testing.T) {
	probe := newKimiProbe(t, kimiChatReply)
	restore := kimiPlatformBaseURL
	kimiPlatformBaseURL = probe.server.URL
	t.Cleanup(func() { kimiPlatformBaseURL = restore })

	codingKey := "sk-kimi-" + "abc123def456"
	rec := httptest.NewRecorder()
	req := &Request{
		Ctx:      context.Background(),
		Client:   probe.server.Client(),
		Config:   kimiTestConfig(probe),
		APIKey:   codingKey,
		AuthType: "apikey",
		Body:     []byte(`{"model":"kimi-k3","messages":[{"role":"user","content":"hi"}],"stream":true}`),
		IsStream: true,
	}
	if err := ForwardKimi(rec, req); err != nil {
		t.Fatalf("ForwardKimi: %v", err)
	}
	if probe.path != "/coding/v1/chat/completions" {
		t.Fatalf("a Kimi Code key must stay on the coding endpoint, got %q", probe.path)
	}

	// An OAuth access token is not an sk-kimi-* string but must never route
	// to the platform: only apikey credentials take the platform lanes.
	rec = httptest.NewRecorder()
	req = &Request{
		Ctx:      context.Background(),
		Client:   probe.server.Client(),
		Config:   kimiTestConfig(probe),
		APIKey:   "eyJ" + ".oauth.access.token",
		AuthType: "oauth",
		Body:     []byte(`{"model":"kimi-k3","messages":[{"role":"user","content":"hi"}],"stream":true}`),
		IsStream: true,
	}
	if err := ForwardKimi(rec, req); err != nil {
		t.Fatalf("ForwardKimi (oauth): %v", err)
	}
	if probe.path != "/coding/v1/chat/completions" {
		t.Fatalf("an OAuth connection must stay on the coding endpoint, got %q", probe.path)
	}
}

// The platform discriminator is the shared shape check in providers.
func TestKimiPlatformAPIKeyShape(t *testing.T) {
	if !providers.IsKimiPlatformAPIKeyShape("sk-" + "abc") {
		t.Error("a non-sk-kimi- key is a platform key")
	}
	if providers.IsKimiPlatformAPIKeyShape("sk-kimi-" + "abc") {
		t.Error("an sk-kimi- key is a Kimi Code key")
	}
	if providers.IsKimiPlatformAPIKeyShape("") {
		t.Error("an empty key is not a platform key")
	}
}
