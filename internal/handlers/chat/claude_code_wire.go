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

type claudeCodeWireContextKey struct{}

func withClaudeCodeWire(ctx context.Context, oauth bool) context.Context {
	if !oauth {
		return ctx
	}
	return context.WithValue(ctx, claudeCodeWireContextKey{}, true)
}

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

const claudeOAuthTokenMarker = "sk-ant-oat"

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
