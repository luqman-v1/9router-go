package chat

import (
	"context"
	"strings"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy/executor"
)

// The Claude Code wire, chat side: the gate that decides which requests ride
// it and the pointer to the lane that carries them.
//
// Upstream decolua/9router@e7b88b3 makes Claude OAuth traffic to first-party
// Anthropic present the Claude Code 2.1.337 TLS ClientHello and header order;
// this file decides when that applies here, executor/claude_code_wire.go owns
// the transport that does it. Two things are deliberately kept apart: the
// transport lives beside the other TLS-fidelity lanes in the executor (it is
// the one that writes the request), and the gate lives beside the Claude
// fingerprint lane (it is the one that knows provider, OAuth state and which
// base URL is first-party Anthropic).
//
// The gate is OAuth and first-party Anthropic only. A Claude API-key request,
// an anthropic-compatible node and every other provider keep the shared Go
// transport, which is what they have always used.

// claudeCodeWireContextKey carries the OAuth/lane decision from the connection
// loop — the one place that knows whether this connection authenticated with an
// Anthropic OAuth token — down to the forward step, so the forward signature
// does not have to grow a flag nobody else reads.
type claudeCodeWireContextKey struct{}

// withClaudeCodeWire records whether this request is a first-party Anthropic
// Claude OAuth one.
func withClaudeCodeWire(ctx context.Context, oauth bool) context.Context {
	if !oauth {
		return ctx
	}
	return context.WithValue(ctx, claudeCodeWireContextKey{}, true)
}

// claudeCodeWireEngaged reports whether this request rides the Claude Code wire.
//
// Ready is the last check and it is cheap: the wire client is built in the
// background, so a request that arrives before the build lands is served on the
// shared transport instead of waiting for it. Every other failure mode inside
// the lane behaves the same way, so the answer can only ever be "no" in a way
// that keeps the request working.
func claudeCodeWireEngaged(ctx context.Context, provider string, cfg *providers.ProviderConfig) bool {
	if provider != "claude" || cfg == nil {
		return false
	}
	if !isOfficialAnthropicBase(cfg.BaseURL) {
		return false
	}
	if ctx == nil || ctx.Value(claudeCodeWireContextKey{}) == nil {
		return false
	}
	return executor.ClaudeWireReady()
}

// claudeOAuthTokenMarker is the prefix an Anthropic subscription (Claude Code
// OAuth) token carries. It is the one signal available at the forward step for
// "this lane authenticates with a subscription token, not an API key".
const claudeOAuthTokenMarker = "sk-ant-oat"

// claudeWireOAuthEligible reports whether this connection is a first-party
// Anthropic Claude OAuth one, the only lane the Claude Code wire applies to.
// A connection without an API key carries an access token, and an operator may
// store the same token in the API-key column; both authenticate with a
// subscription token rather than an API key, which is what decides it.
func claudeWireOAuthEligible(provider string, connData *ConnectionData, apiKey string) bool {
	if provider != "claude" {
		return false
	}
	if connData != nil && connData.APIKey == "" && connData.AccessToken != "" {
		return true
	}
	token := apiKey
	if connData != nil && connData.APIKey != "" {
		token = connData.APIKey
	}
	return strings.Contains(token, claudeOAuthTokenMarker)
}
