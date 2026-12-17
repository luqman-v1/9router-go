package chat

import (
	"context"
	"testing"
	"time"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy/executor"
)

// awaitClaudeWireReadyFor is the same readiness wait the executor tests use,
// so the gate is asserted with a built client rather than with a race against
// the background build: a refusal that only holds because the client has not
// landed yet would prove nothing.
func awaitClaudeWireReadyFor(t *testing.T) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if executor.ClaudeWireReady() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the wire client never became ready, so the gate would be asserted unbuilt")
}

// TestClaudeCodeWireEngaged_RefusesEveryOtherLane is the safety half of the
// gate: with the wire client built and armed, every lane except first-party
// Anthropic Claude OAuth still stays on the shared transport.
func TestClaudeCodeWireEngaged_RefusesEveryOtherLane(t *testing.T) {
	executor.ResetClaudeWireForTest()
	t.Cleanup(executor.ResetClaudeWireForTest)
	// Arm the lazy build and wait for it, so a refusal below cannot be masked
	// by a client that simply has not landed yet.
	_ = executor.ClaudeWireReady()
	awaitClaudeWireReadyFor(t)

	official := &providers.ProviderConfig{BaseURL: "https://api.anthropic.com/v1/messages"}
	compatible := &providers.ProviderConfig{BaseURL: "https://node.example.com/v1/messages"}
	tests := []struct {
		name     string
		ctx      context.Context
		provider string
		cfg      *providers.ProviderConfig
	}{
		{"anthropic-compatible node", withClaudeCodeWire(context.Background(), true), "anthropic-compatible-x", compatible},
		{"bedrock-shaped upstream", withClaudeCodeWire(context.Background(), true), "claude", &providers.ProviderConfig{BaseURL: "https://gateway.internal/v1/messages"}},
		{"relay in front of anthropic", withClaudeCodeWire(context.Background(), true), "claude", &providers.ProviderConfig{BaseURL: "https://relay.example.com/v1/messages"}},
		{"api-key lane: no oauth flag", context.Background(), "claude", official},
		{"another provider on the same base", withClaudeCodeWire(context.Background(), true), "anthropic", official},
		{"no provider config", withClaudeCodeWire(context.Background(), true), "claude", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if claudeCodeWireEngaged(tt.ctx, tt.provider, tt.cfg) {
				t.Errorf("%s on %s must not ride the Claude Code wire", tt.provider, tt.cfg.BaseURL)
			}
		})
	}
}

// TestClaudeCodeWireEngaged_AcceptsTheClaudeOAuthLane is the other half: with the
// client built, the one lane the wire exists for does engage, on the plain base
// and on the beta endpoint alike.
func TestClaudeCodeWireEngaged_AcceptsTheClaudeOAuthLane(t *testing.T) {
	executor.ResetClaudeWireForTest()
	t.Cleanup(executor.ResetClaudeWireForTest)
	awaitClaudeWireReadyFor(t)

	if !claudeIsClaudeBetaLane("claude", "claude-sonnet-5-5") {
		t.Fatal("the claude lane must own the beta assembly for the wire to be consistent with")
	}
	for _, base := range []string{
		"https://api.anthropic.com/v1/messages",
		"https://api.anthropic.com/v1/messages?beta=true",
	} {
		cfg := &providers.ProviderConfig{BaseURL: base}
		if !claudeCodeWireEngaged(withClaudeCodeWire(context.Background(), true), "claude", cfg) {
			t.Errorf("%s must ride the wire once the client is built", base)
		}
	}
}

// withClaudeCodeWire only attaches a flag for an OAuth lane, so every other
// request keeps a context the gate reads as "not this lane".
func TestWithClaudeCodeWire_NoFlagForOtherLanes(t *testing.T) {
	base := context.Background()
	if claudeCodeWireEngaged(base, "claude", &providers.ProviderConfig{BaseURL: "https://api.anthropic.com/v1/messages"}) {
		t.Error("an unmarked context must never engage the wire")
	}
	marked := withClaudeCodeWire(base, true)
	if marked == base {
		t.Fatal("an OAuth lane must produce its own context")
	}
	if claudeCodeWireEngaged(withClaudeCodeWire(base, false), "claude", &providers.ProviderConfig{BaseURL: "https://api.anthropic.com/v1/messages"}) {
		t.Error("a non-OAuth lane must not engage the wire")
	}
}

// The OAuth decision is made where the connection is known: a subscription
// token (an access-token-only connection, or sk-ant-oat stored in either column)
// is OAuth; a pasted API key is not.
func TestClaudeWireOAuthEligible(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		conn     *ConnectionData
		apiKey   string
		want     bool
	}{
		{"claude subscription token", "claude", nil, claudeOAuthTokenMarker + "abc123", true},
		{"claude access-token-only connection", "claude", &ConnectionData{AccessToken: "token"}, "", true},
		{"claude connection storing the token as an api key", "claude", &ConnectionData{APIKey: claudeOAuthTokenMarker}, "", true},
		{"claude api key", "claude", nil, "sk-ant-api03-key", false},
		{"claude api key on a connection", "claude", &ConnectionData{APIKey: "sk-ant-api03-key"}, "", false},
		{"another provider with a token", "anthropic", nil, claudeOAuthTokenMarker + "abc123", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := claudeWireOAuthEligible(tt.provider, tt.conn, tt.apiKey); got != tt.want {
				t.Errorf("claudeWireOAuthEligible(%s, conn, %q) = %v, want %v", tt.provider, tt.apiKey, got, tt.want)
			}
		})
	}
}
