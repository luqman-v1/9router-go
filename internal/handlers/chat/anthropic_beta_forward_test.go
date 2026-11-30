package chat

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/providers"
)

// The caller's anthropic-beta flags have to reach every Anthropic Messages
// upstream, not only api.anthropic.com.
//
// The merge used to be gated on isAnthropicUpstream, which matches exactly two
// shapes: api.anthropic.com/v1/messages and a config with UpstreamIsAnthropic
// (bedrock). Every other Messages lane therefore dropped the caller's flags:
// anthropic-compatible-* custom nodes, a claude/anthropic connection on a custom
// or relay base URL, and the Claude lanes of opencode-zen/opencode-go. A client
// asking for a beta the gateway does not list was refused without being told
// why, and a beta-gated field was silently stripped.
//
// Prior art: BerriAI/litellm 505f16fe8c6c6bb01ac64bd330b7c816ddcb7aab
// (PR #55113) — LiteLLM prior art, NOT decolua parity.
const betaFlag = "context-1m-2025-08-07"

// anthropicMessagesUpstream answers the Messages wire and records the
// anthropic-beta header it actually received.
func anthropicMessagesUpstream(t *testing.T, got *string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*got = r.Header.Get("Anthropic-Beta")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","model":"` +
			`claude-sonnet-4-5","content":[{"type":"text","text":"hi"}],` +
			`"stop_reason":"end_turn","usage":{"input_tokens":2,"output_tokens":1}}`))
	}))
}

// betaHeaderValues splits a comma-separated header and drops blanks, so a
// duplicated flag shows up as a repeated element.
func betaHeaderValues(header string) []string {
	out := make([]string, 0, 8)
	for _, flag := range strings.Split(header, ",") {
		if trimmed := strings.TrimSpace(flag); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// assertSingleFlag fails when flag appears more than once, which is what a
// merge that appends instead of de-duplicating produces.
func assertSingleFlag(t *testing.T, header, flag string) {
	t.Helper()
	count := 0
	for _, got := range betaHeaderValues(header) {
		if got == flag {
			count++
		}
	}
	if count != 1 {
		t.Errorf("Anthropic-Beta = %q, want %q exactly once", header, flag)
	}
}

// seedAnthropicBetaConn stores one active connection for provider aimed at baseURL.
//
// A compatible node keeps its endpoint in providerSpecificData (the dashboard's
// custom-node shape); every registry provider takes it as data.baseUrl. psd is
// merged in for providers that carry credentials there (bedrock's accessKeyId).
func seedAnthropicBetaConn(t *testing.T, h *ChatHandler, provider, connID, baseURL, model string, psd map[string]any) *ConnectionData {
	t.Helper()
	data := map[string]any{"apiKey": "sk-test"}
	if strings.HasPrefix(provider, "anthropic-compatible-") {
		specific := map[string]any{"baseUrl": baseURL}
		data["providerSpecificData"] = specific
		for k, v := range psd {
			specific[k] = v
		}
	} else {
		data["baseUrl"] = baseURL
		specific := map[string]any{}
		for k, v := range psd {
			specific[k] = v
		}
		if len(specific) > 0 {
			data["providerSpecificData"] = specific
		}
	}
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("encode connection data: %v", err)
	}
	q := `INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES (?, ?, 'apikey', 'Test', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`
	if _, err := h.Repo.RawDB().Exec(q, connID, provider, string(raw)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	_, connData, err := h.getBestConnection(provider, connID, nil, model)
	if err != nil {
		t.Fatalf("getBestConnection(%s): %v", provider, err)
	}
	return connData
}

// TestForwardClientAnthropicBeta_Table covers the lanes whose executor forwards
// cfg.StaticHeaders verbatim, so the merged header is observable on the wire.
func TestForwardClientAnthropicBeta_Table(t *testing.T) {
	tests := []struct {
		name        string
		provider    string
		model       string
		wantMerged  bool
		wantDefault bool
	}{
		{
			name:       "claude connection on a custom base URL merges",
			provider:   "claude",
			model:      "claude-sonnet-4-5",
			wantMerged: true,
		},
		{
			name:        "anthropic-compatible node merges and keeps the static default",
			provider:    "anthropic-compatible-acme",
			model:       "claude-sonnet-4-5",
			wantMerged:  true,
			wantDefault: true,
		},
		{
			name:     "a non-Messages OpenAI provider gets no Anthropic-Beta",
			provider: "deepseek",
			model:    "deepseek-chat",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotBeta string
			srv := anthropicMessagesUpstream(t, &gotBeta)
			defer srv.Close()

			h, cleanup := setupHandlerForForward(t)
			defer cleanup()

			connData := seedAnthropicBetaConn(t, h, tt.provider, "conn-beta", srv.URL, tt.model, nil)
			ctx := handlerutil.WithClientAnthropicBeta(context.Background(), betaFlag)
			rec := httptest.NewRecorder()
			body := []byte(`{"model":"` + tt.model + `","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
			err := h.tryForwardWithConnection(forwardRequestParams{
				Ctx: ctx, W: rec, Provider: tt.provider, Model: tt.model,
				ConnectionID: "conn-beta", ConnData: connData,
				Body:     body,
				Endpoint: "/v1/chat/completions",
			})
			if err != nil {
				t.Fatalf("forward: %v — body: %s", err, rec.Body.String())
			}

			values := betaHeaderValues(gotBeta)
			if !tt.wantMerged {
				if len(values) != 0 {
					t.Fatalf("Anthropic-Beta = %q, want the header absent", gotBeta)
				}
				return
			}
			if len(values) == 0 {
				t.Fatalf("Anthropic-Beta is empty, want the caller's %q", betaFlag)
			}
			assertSingleFlag(t, gotBeta, betaFlag)
			if tt.wantDefault {
				// The registry default for a claude- model must survive the merge.
				assertSingleFlag(t, gotBeta, "prompt-caching-scope-2026-01-05")
			}
		})
	}
}

// TestForwardClientAnthropicBeta_BedrockIsUpstreamIsAnthropic covers the lane
// that earns upstreamClaude without any anthropic-compatible-* prefix. Bedrock
// signs its own header set (SigV4), so cfg.StaticHeaders never reaches the wire
// there; what is pinned is that the resolved config carries the merged flags —
// the executor-side gap is a separate concern from the gate this change widens.
func TestForwardClientAnthropicBeta_BedrockIsUpstreamIsAnthropic(t *testing.T) {
	h, cleanup := setupHandlerForForward(t)
	defer cleanup()

	const model = "us.anthropic.claude-sonnet-4-5"
	connData := seedAnthropicBetaConn(t, h, "bedrock", "conn-br", "https://bedrock-runtime.us-east-1.amazonaws.com", model,
		map[string]any{"accessKeyId": "AKIAIOSFODNN7EXAMPLE", "region": "us-east-1"})

	ctx := handlerutil.WithClientAnthropicBeta(context.Background(), betaFlag)
	cfg, err := h.getProviderConfigCtx(ctx, "bedrock", connData)
	if err != nil {
		t.Fatalf("getProviderConfigCtx(bedrock): %v", err)
	}
	if !servesClaudeMessages("bedrock", cfg) {
		t.Fatalf("bedrock config Format = %q, want %q", cfg.Format, providers.FormatClaude)
	}

	merged := providers.MergeAnthropicBeta(cfg.StaticHeaders["Anthropic-Beta"],
		handlerutil.GetClientAnthropicBeta(ctx))
	if !strings.Contains(merged, betaFlag) {
		t.Errorf("merged Anthropic-Beta = %q, want it to contain %q", merged, betaFlag)
	}
	assertSingleFlag(t, merged, betaFlag)
}

// TestForwardClientAnthropicBeta_DoesNotMutateRegistry pins the other half: the
// merge edits a request-local copy. A shared registry map mutated here would
// leak one caller's beta flags into every later request for that provider.
func TestForwardClientAnthropicBeta_DoesNotMutateRegistry(t *testing.T) {
	registryBeta := providers.KnownProviders["claude"].StaticHeaders["Anthropic-Beta"]

	var gotBeta string
	srv := anthropicMessagesUpstream(t, &gotBeta)
	defer srv.Close()

	h, cleanup := setupHandlerForForward(t)
	defer cleanup()

	connData := seedAnthropicBetaConn(t, h, "claude", "conn-reg", srv.URL+"/relay/v1/messages", "claude-sonnet-4-5", nil)
	ctx := handlerutil.WithClientAnthropicBeta(context.Background(), betaFlag)
	rec := httptest.NewRecorder()
	if err := h.tryForwardWithConnection(forwardRequestParams{
		Ctx: ctx, W: rec, Provider: "claude", Model: "claude-sonnet-4-5",
		ConnectionID: "conn-reg", ConnData: connData,
		Body:     []byte(`{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`),
		Endpoint: "/v1/chat/completions",
	}); err != nil {
		t.Fatalf("forward: %v — body: %s", err, rec.Body.String())
	}

	assertSingleFlag(t, gotBeta, betaFlag)
	if after := providers.KnownProviders["claude"].StaticHeaders["Anthropic-Beta"]; after != registryBeta {
		t.Errorf("registry Anthropic-Beta mutated: %q, want %q", after, registryBeta)
	}
}

// TestForwardClientAnthropicBeta_RepeatedFlagIsNotDuplicated drives the same
// lane twice with the same flag and checks each request carries it once.
func TestForwardClientAnthropicBeta_RepeatedFlagIsNotDuplicated(t *testing.T) {
	var gotBeta string
	srv := anthropicMessagesUpstream(t, &gotBeta)
	defer srv.Close()

	h, cleanup := setupHandlerForForward(t)
	defer cleanup()

	connData := seedAnthropicBetaConn(t, h, "anthropic-compatible-acme", "conn-dup", srv.URL+"/proxy/v1", "claude-sonnet-4-5", nil)
	for attempt := 0; attempt < 2; attempt++ {
		rec := httptest.NewRecorder()
		ctx := handlerutil.WithClientAnthropicBeta(context.Background(), betaFlag)
		if err := h.tryForwardWithConnection(forwardRequestParams{
			Ctx: ctx, W: rec, Provider: "anthropic-compatible-acme", Model: "claude-sonnet-4-5",
			ConnectionID: "conn-dup", ConnData: connData,
			Body:     []byte(`{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`),
			Endpoint: "/v1/chat/completions",
		}); err != nil {
			t.Fatalf("attempt %d: %v — body: %s", attempt, err, rec.Body.String())
		}
		assertSingleFlag(t, gotBeta, betaFlag)
	}
}

// minimaxCodeUpstream answers the mavis Messages wire and records every header
// the gateway actually received, so the assertion is on the wire and not on the
// resolved config.
func minimaxCodeUpstream(t *testing.T, got http.Header) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for k, v := range r.Header {
			got[k] = v
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant",` +
			`"model":"MiniMax-M3.1-Flash-Preview","content":[{"type":"text","text":"hi"}],` +
			`"stop_reason":"end_turn","usage":{"input_tokens":2,"output_tokens":1}}`))
	}))
}

// TestForwardClientAnthropicBeta_MinimaxCodeForwardsCallerBeta pins the lane the
// widened gate is observable on beyond the anthropic-compatible nodes: MiniMax
// Code speaks Messages on the mavis gateway and its executor copies
// req.Config.StaticHeaders verbatim, so the merged caller flag reaches mavis.
//
// The model id deliberately does not start with "claude-", so the static
// claude- default block never fires here and only the caller-beta merge applies.
// The last two assertions are the preserved prior behaviour: mavis keeps its own
// anthropic-version, User-Agent and agent id, and a request without a caller flag
// still carries no Anthropic-Beta at all.
func TestForwardClientAnthropicBeta_MinimaxCodeForwardsCallerBeta(t *testing.T) {
	const model = "MiniMax-M3.1-Flash-Preview"

	tests := []struct {
		name       string
		provider   string
		clientBeta string
		wantBeta   bool
	}{
		{
			name:       "caller flag reaches mavis",
			provider:   "minimax-code",
			clientBeta: betaFlag,
			wantBeta:   true,
		},
		{
			name:       "global site gets it too",
			provider:   "minimax-code-global",
			clientBeta: betaFlag,
			wantBeta:   true,
		},
		{
			name:     "no caller flag keeps the prior header set",
			provider: "minimax-code",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := http.Header{}
			srv := minimaxCodeUpstream(t, got)
			defer srv.Close()

			h, cleanup := setupHandlerForForward(t)
			defer cleanup()

			connData := seedAnthropicBetaConn(t, h, tt.provider, "conn-mm", srv.URL, model, nil)
			ctx := context.Background()
			if tt.clientBeta != "" {
				ctx = handlerutil.WithClientAnthropicBeta(ctx, tt.clientBeta)
			}
			rec := httptest.NewRecorder()
			err := h.tryForwardWithConnection(forwardRequestParams{
				Ctx: ctx, W: rec, Provider: tt.provider, Model: model,
				ConnectionID: "conn-mm", ConnData: connData,
				Body:     []byte(`{"model":"` + model + `","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`),
				Endpoint: "/v1/chat/completions",
			})
			if err != nil {
				t.Fatalf("forward: %v — body: %s", err, rec.Body.String())
			}

			beta := got.Get("Anthropic-Beta")
			if !tt.wantBeta {
				if beta != "" {
					t.Fatalf("Anthropic-Beta = %q, want the header absent", beta)
				}
			} else {
				if beta == "" {
					t.Fatalf("Anthropic-Beta is empty, want the caller's %q", betaFlag)
				}
				assertSingleFlag(t, beta, betaFlag)
			}

			// Preserved: mavis pins its own version and identity headers.
			if v := got.Get("Anthropic-Version"); v != "2023-06-01" {
				t.Errorf("Anthropic-Version = %q, want %q", v, "2023-06-01")
			}
			if v := got.Get("User-Agent"); v != "MiniMaxAgent" {
				t.Errorf("User-Agent = %q, want %q", v, "MiniMaxAgent")
			}
			if v := got.Get("X-Mavis-Agent-Id"); v != "main" {
				t.Errorf("X-Mavis-Agent-Id = %q, want %q", v, "main")
			}
			if v := got.Get("Authorization"); !strings.HasPrefix(v, "Bearer ") {
				t.Errorf("Authorization = %q, want a bearer token", v)
			}
		})
	}
}
