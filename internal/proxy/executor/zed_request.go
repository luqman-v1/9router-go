package executor

// Zed's request building: the envelope that wraps the provider-native body,
// and the per-provider bodies (Anthropic Messages, OpenAI Responses, Gemini)
// that go inside it.

import (
	"bytes"
	"fmt"
	"strings"

	json "encoding/json/v2"

	"9router/proxy/internal/translator"
)

// BuildZedCompletionBody wraps an OpenAI chat-completions request in Zed's
// envelope. threadID, when non-empty, is sent as the top-level thread_id so
// Zed can group the turn with the rest of its session. apiKeyID scopes the
// Gemini thought-signature lookup on the google wire provider, so two keys on
// one account never replay each other's signature.
func BuildZedCompletionBody(openAIRequest []byte, wire ZedWireModel, threadID string, apiKeyID ...string) ([]byte, error) {
	trimmed := bytes.TrimSpace(openAIRequest)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("zed: empty request body")
	}
	if wire.Provider == "" || wire.Model == "" {
		return nil, fmt.Errorf("zed: envelope needs a provider and a model")
	}

	var providerRequest map[string]any
	var err error
	switch wire.Provider {
	case "anthropic":
		providerRequest, err = zedClaudeProviderRequest(trimmed, wire.Model)
	case "open_ai":
		providerRequest, err = zedResponsesProviderRequest(trimmed, wire.Model)
	case "google":
		key := ""
		if len(apiKeyID) > 0 {
			key = apiKeyID[0]
		}
		providerRequest, err = zedGoogleProviderRequest(trimmed, wire.Model, key)
	case "x_ai":
		// xAI is OpenAI-shaped on Zed's wire: forward the client body as-is with
		// the catalogue model id and upstream-forced streaming.
		var body map[string]any
		if err := json.Unmarshal(trimmed, &body); err != nil {
			return nil, fmt.Errorf("zed: parse x_ai provider request: %w", err)
		}
		body["model"] = wire.Model
		body["stream"] = true
		providerRequest = body
	default:
		return nil, fmt.Errorf("zed: unsupported wire provider %q", wire.Provider)
	}
	if err != nil {
		return nil, err
	}

	envelope := map[string]any{
		"provider":         wire.Provider,
		"model":            wire.Model,
		"provider_request": providerRequest,
	}
	var withPrompt struct {
		PromptID string `json:"prompt_id"`
	}
	if err := json.Unmarshal(trimmed, &withPrompt); err == nil && withPrompt.PromptID != "" {
		envelope["prompt_id"] = withPrompt.PromptID
	}
	if threadID = strings.TrimSpace(threadID); threadID != "" {
		envelope["thread_id"] = threadID
	}
	payload, merr := marshalStable(envelope)
	if merr != nil {
		return nil, fmt.Errorf("zed: marshal completion envelope: %w", merr)
	}
	return payload, nil
}

// zedClaudeProviderRequest builds the Anthropic Messages body nested in the
// envelope. The OpenAI→Claude request conversion is the repo's own
// (EnsureClaudeMessagesFor), so tools, tool_choice, system extraction and the
// alternating-role invariant behave exactly as they do on every other
// Claude-shaped lane. The lane id "zed" (not the wire provider "anthropic") is
// the one consulted for the thinking shape: capabilities pins claude-haiku-5-5
// to adaptive thinking on this lane, which another provider's row would not see.
func zedClaudeProviderRequest(openAIBody []byte, model string) (map[string]any, error) {
	claudeBody := openAIBody
	if !zedBodyIsClaude(openAIBody) {
		claudeBody = EnsureClaudeMessagesFor(openAIBody, "zed", model)
	}

	var body map[string]any
	if err := json.Unmarshal(claudeBody, &body); err != nil {
		return nil, fmt.Errorf("zed: parse claude provider request: %w", err)
	}
	body["model"] = model
	// Zed streams every completion; a non-streaming client is served from the
	// aggregated stream, so the upstream is always asked to stream.
	body["stream"] = true
	delete(body, "stream_options")

	if mt := zedAsInt(body["max_tokens"]); mt <= 0 {
		body["max_tokens"] = zedDefaultMaxOutputTokens
	}

	// The Zed Claude lane serves adaptive thinking for claude-haiku-5-5, and
	// Anthropic rejects temperature on a thinking request unless it is exactly
	// 1 ("may only be set to 1 when thinking is enabled or in adaptive mode").
	// Editors send temperature on every chat turn, so the sampling knob is
	// dropped here rather than forwarded as a value the backend refuses.
	delete(body, "temperature")
	// The Messages API requires content to be an array of blocks. The shared
	// converter leaves a plain string alone on the plain-text path, so the
	// array is enforced here — on the envelope that actually goes upstream.
	if messages, ok := body["messages"].([]any); ok {
		for _, raw := range messages {
			if msg, isMap := raw.(map[string]any); isMap {
				zedNormalizeClaudeContent(msg)
			}
		}
	}
	return body, nil
}

// zedBodyIsClaude reports whether a body is already a Claude Messages request
// rather than an OpenAI chat one. A /v1/messages client's body reaches the
// executor untouched, and converting it again would double-encode it.
func zedBodyIsClaude(body []byte) bool {
	var probe map[string]any
	if err := json.Unmarshal(body, &probe); err != nil {
		return false
	}
	if _, ok := probe["anthropic_version"]; ok {
		return true
	}
	_, ok := probe["system"]
	return ok
}

// zedNormalizeClaudeContent rewrites a message's content into the block array
// the Messages API requires.
func zedNormalizeClaudeContent(msg map[string]any) {
	content, ok := msg["content"]
	if !ok || content == nil {
		return
	}
	switch v := content.(type) {
	case string:
		if v == "" {
			msg["content"] = []any{}
			return
		}
		msg["content"] = []any{map[string]any{"type": "text", "text": v}}
	case []any:
		blocks := make([]any, 0, len(v))
		for _, block := range v {
			if text, isStr := block.(string); isStr {
				blocks = append(blocks, map[string]any{"type": "text", "text": text})
				continue
			}
			if bm, isMap := block.(map[string]any); isMap {
				if bm["type"] == "tool_result" {
					if _, hasErr := bm["is_error"]; !hasErr {
						bm["is_error"] = translator.ToolResultIsError(bm)
					}
				}
				blocks = append(blocks, bm)
				continue
			}
			blocks = append(blocks, block)
		}
		msg["content"] = blocks
	}
}

// zedResponsesProviderRequest builds the OpenAI Responses body nested in the
// envelope. It reuses buildResponsesBody — the same Chat Completions → Responses
// transform every strict Responses upstream uses — so Zed's open_ai lane gets
// the exact tool schema normalization (object properties default, unicode
// pattern strip), call-id clamping, system/developer extraction into
// `instructions`, and `store: false` that a client-side `gpt-*` tool turn needs.
// The previous hand-rolled builder dropped all of those and was why a
// gpt-5.6-luna tool call reached cloud.zed.dev with nameless/oversized fields
// the Responses backend rejects.
func zedResponsesProviderRequest(openAIBody []byte, model string) (map[string]any, error) {
	built, _, err := buildResponsesBody(openAIBody)
	if err != nil {
		return nil, fmt.Errorf("zed: build responses provider request: %w", err)
	}
	var body map[string]any
	if err := json.Unmarshal(built, &body); err != nil {
		return nil, fmt.Errorf("zed: parse responses provider request: %w", err)
	}
	// buildResponsesBody strips the model's provider prefix for its own lane;
	// Zed's envelope carries the exact catalogue id the client asked for.
	body["model"] = model
	// Zed streams even a non-streaming ask; the response is folded by
	// zedWriteWhole when the client wants a single document.
	body["stream"] = true
	return body, nil
}
