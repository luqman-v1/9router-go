package translator

import (
	"encoding/base64"
	json "encoding/json/v2"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Gemini API client direction: a Gemini SDK (the @google/genai client, the
// Python SDK, curl) posts `{contents, systemInstruction, generationConfig,
// tools}` and expects a `GenerateContentResponse` back. The gateway speaks
// OpenAI internally, so both directions have to be converted.
//
// This is the reverse of TranslateOpenAIToGemini, which serves the upstream
// side. Upstream reference: open-sse/translator/request/gemini-to-openai.js and
// response/gemini-to-openai.js.

// GeminiClientRequest is the body a Gemini SDK sends. It reuses the shared
// contents/parts types rather than declaring a parallel set: the wire names are
// identical, and two definitions would drift the first time either changed.
type GeminiClientRequest struct {
	Contents          []GeminiContent      `json:"contents"`
	SystemInstruction *GeminiContent       `json:"systemInstruction,omitempty"`
	GenerationConfig  *GeminiGenerationCfg `json:"generationConfig,omitempty"`
	Tools             []GeminiTool         `json:"tools,omitempty"`
}

// GeminiGenerationCfg is the sampling block a client sends.
type GeminiGenerationCfg struct {
	MaxOutputTokens int      `json:"maxOutputTokens,omitempty"`
	Temperature     float64  `json:"temperature,omitempty"`
	TopP            float64  `json:"topP,omitempty"`
	TopK            int      `json:"topK,omitempty"`
	StopSequences   []string `json:"stopSequences,omitempty"`
}

// GeminiClientToChatRequest converts a Gemini SDK request into the OpenAI Chat
// body the gateway routes.
func GeminiClientToChatRequest(body []byte, model string, stream bool) ([]byte, error) {
	var in GeminiClientRequest
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, fmt.Errorf("gemini client: parse request: %w", err)
	}

	out := map[string]any{
		"model":  model,
		"stream": stream,
	}
	msgs := make([]any, 0, len(in.Contents)+1)
	if in.SystemInstruction != nil {
		if text := geminiPartsText(in.SystemInstruction.Parts); strings.TrimSpace(text) != "" {
			msgs = append(msgs, map[string]any{"role": "system", "content": text})
		}
	}

	for _, content := range in.Contents {
		turn, err := convertGeminiClientContent(content)
		if err != nil {
			return nil, err
		}
		msgs = append(msgs, turn...)
	}

	out["messages"] = msgs

	if cfg := in.GenerationConfig; cfg != nil {
		if cfg.MaxOutputTokens > 0 {
			out["max_tokens"] = cfg.MaxOutputTokens
		}
		if cfg.Temperature > 0 {
			out["temperature"] = cfg.Temperature
		}
		if cfg.TopP > 0 {
			out["top_p"] = cfg.TopP
		}
		if len(cfg.StopSequences) > 0 {
			out["stop"] = cfg.StopSequences
		}
	}

	var tools []any
	for _, t := range in.Tools {
		for _, fn := range t.FunctionDeclarations {
			params := fn.Parameters
			if params == nil {
				params = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			tools = append(tools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        fn.Name,
					"description": fn.Description,
					"parameters":  params,
				},
			})
		}
	}
	if len(tools) > 0 {
		out["tools"] = tools
	}

	raw, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("gemini client: marshal chat body: %w", err)
	}
	return raw, nil
}

// convertGeminiClientContent converts one Gemini content turn into OpenAI
// messages. Upstream reference: convertGeminiContent in
// open-sse/translator/request/gemini-to-openai.js (ef2af4def).
//
// Every functionResponse becomes its own role:"tool" message, and all of them
// are emitted before any co-located follow-up text or functionCall message: a
// parallel-tool turn carries several results in one content block, and keeping
// only the last one (or interleaving them after the assistant message) leaves
// the other tool_call ids unanswered, which providers reject.
//
// Content blocks follow the order the parts arrived in: an inlineData
// attachment between two text parts stays between them. Adjacent text parts
// — ordinary text and decoded text attachments alike — still merge into one
// block, as they did before.
// A refusal from the inlineData decode (unsupported media type, invalid
// base64/UTF-8, oversized payload) bubbles out to the caller, which answers
// HTTP 400.
func convertGeminiClientContent(content GeminiContent) ([]any, error) {
	if len(content.Parts) == 0 {
		return nil, nil
	}
	role := "assistant"
	if content.Role == "user" || content.Role == "" {
		role = "user"
	}

	var reasoningParts []string
	var toolCalls []any
	var toolResults []any
	var blocks []any
	var pendingText []string

	// flushText closes the run of adjacent text parts: the next non-text
	// block must land after them, not before.
	flushText := func() {
		if len(pendingText) > 0 {
			blocks = append(blocks, map[string]any{"type": "text", "text": strings.Join(pendingText, "\n")})
			pendingText = nil
		}
	}

	for _, part := range content.Parts {
		switch {
		case part.Thought != nil && *part.Thought:
			if part.Text != "" {
				reasoningParts = append(reasoningParts, part.Text)
			}
		case part.Text != "":
			pendingText = append(pendingText, part.Text)
		case part.InlineData != nil && part.InlineData.Data != "":
			var decoded []any
			if err := appendInlineDataPart(part.InlineData, &decoded); err != nil {
				return nil, err
			}
			for _, block := range decoded {
				if text, ok := block.(map[string]any)["text"].(string); ok {
					// A decoded text attachment joins the text run it sits in.
					pendingText = append(pendingText, text)
					continue
				}
				flushText()
				blocks = append(blocks, block)
			}
		case part.FunctionCall != nil:
			// Gemini has no native call id, so derive one from the name. The
			// matching functionResponse derives the same id, and providers
			// require the pair to line up.
			id := part.FunctionCall.ID
			if id == "" {
				id = "call_" + part.FunctionCall.Name
			}
			args := "{}"
			if len(part.FunctionCall.Args) > 0 {
				if raw, err := json.Marshal(part.FunctionCall.Args); err == nil {
					args = string(raw)
				}
			}
			toolCalls = append(toolCalls, map[string]any{
				"id":   id,
				"type": "function",
				"function": map[string]any{
					"name":      part.FunctionCall.Name,
					"arguments": args,
				},
			})
		case part.FunctionResponse != nil:
			id := part.FunctionResponse.ID
			if id == "" {
				id = "call_" + part.FunctionResponse.Name
			}
			body := toolResultBody(part.FunctionResponse)
			toolResults = append(toolResults, map[string]any{
				"role":         "tool",
				"tool_call_id": id,
				"content":      body,
			})
		}
	}
	flushText()

	// A functionResponse is its own turn: the OpenAI shape pairs it with the
	// call by id, not by role.
	var msg map[string]any
	switch {
	case len(toolCalls) > 0:
		msg = map[string]any{"role": "assistant"}
		writeContentBlocks(msg, blocks)
		msg["tool_calls"] = toolCalls
	case len(blocks) > 0 || len(reasoningParts) > 0:
		msg = map[string]any{"role": role}
		if !writeContentBlocks(msg, blocks) {
			msg["content"] = ""
		}
	default:
		if len(toolResults) == 0 {
			msg = map[string]any{"role": role, "content": ""}
		}
	}

	if len(reasoningParts) > 0 {
		if msg == nil {
			msg = map[string]any{"role": role, "content": ""}
		}
		msg["reasoning_content"] = strings.Join(reasoningParts, "\n")
	}

	if len(toolResults) > 0 {
		if msg != nil {
			return append(toolResults, msg), nil
		}
		return toolResults, nil
	}
	if msg == nil {
		return nil, nil
	}
	return []any{msg}, nil
}

// writeContentBlocks puts the ordered blocks on the message, keeping a lone
// text block as a plain string the way a text-only message has always
// travelled. It reports whether it wrote anything, so a turn carrying only a
// tool call or only reasoning still omits the content key.
func writeContentBlocks(msg map[string]any, blocks []any) bool {
	if len(blocks) == 0 {
		return false
	}
	if len(blocks) == 1 {
		if text, ok := blocks[0].(map[string]any)["text"].(string); ok {
			msg["content"] = text
			return true
		}
	}
	msg["content"] = blocks
	return true
}

// toolResultBody renders a functionResponse payload the way the upstream
// client-request direction does: `response?.result || response || {}`. A truthy
// result is stringified as-is (a JSON string keeps its quotes); a response
// without a usable result falls back to the whole response object; nothing at
// all degrades to an empty object.
func toolResultBody(resp *GeminiFunctionResp) string {
	if resp == nil {
		return "{}"
	}
	if r := resp.Response; r != nil {
		if truthyJSON(r.Result) {
			// Re-emit the verbatim bytes the client sent. Marshalling the
			// decoded value back would reorder object members (json/v2
			// marshals decoded maps in unstable order), which changes the
			// tool payload byte for byte.
			if len(r.resultRaw) > 0 {
				return string(r.resultRaw)
			}
			if raw, err := json.Marshal(r.Result); err == nil {
				return string(raw)
			}
		}
		if len(r.raw) > 0 {
			return string(r.raw)
		}
		if raw, err := json.Marshal(r); err == nil {
			return string(raw)
		}
	}
	return "{}"
}

// truthyJSON mirrors JavaScript truthiness for the decoded `result` value:
// null, false, zero, empty string, empty array and empty object are falsy.
func truthyJSON(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case float64:
		return t != 0
	case int:
		return t != 0
	case []any:
		return len(t) > 0
	case map[string]any:
		return len(t) > 0
	}
	return true
}

// geminiPartsText joins the text parts of a turn.
func geminiPartsText(parts []GeminiPart) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

// geminiFinishReasons maps OpenAI finish reasons onto Gemini's vocabulary.
var geminiFinishReasons = map[string]string{
	"stop":           "STOP",
	"length":         "MAX_TOKENS",
	"tool_calls":     "STOP",
	"content_filter": "SAFETY",
	"function_call":  "STOP",
}

// ChatResponseToGemini turns one OpenAI chat.completion into a
// GenerateContentResponse.
func ChatResponseToGemini(body []byte, model string) ([]byte, error) {
	var in struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				ToolCalls        []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens        int                  `json:"prompt_tokens"`
			CompletionTokens    int                  `json:"completion_tokens"`
			TotalTokens         int                  `json:"total_tokens"`
			PromptTokensDetails *PromptTokensDetails `json:"prompt_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, fmt.Errorf("gemini client: parse chat response: %w", err)
	}

	parts := make([]any, 0, 3)
	if len(in.Choices) > 0 {
		msg := in.Choices[0].Message
		if msg.ReasoningContent != "" {
			parts = append(parts, map[string]any{"text": msg.ReasoningContent, "thought": true})
		}
		if msg.Content != "" {
			parts = append(parts, map[string]any{"text": msg.Content})
		}
		for _, tc := range msg.ToolCalls {
			var args any = map[string]any{}
			if tc.Function.Arguments != "" {
				if json.Unmarshal([]byte(tc.Function.Arguments), &args) != nil {
					args = map[string]any{}
				}
			}
			parts = append(parts, map[string]any{
				"functionCall": map[string]any{
					"id":   tc.ID,
					"name": tc.Function.Name,
					"args": args,
				},
			})
		}
	}
	if len(parts) == 0 {
		parts = append(parts, map[string]any{"text": ""})
	}

	candidate := map[string]any{
		"content": map[string]any{"role": "model", "parts": parts},
		"index":   0,
	}
	if len(in.Choices) > 0 {
		finish := geminiFinishReasons[in.Choices[0].FinishReason]
		if finish == "" {
			finish = "STOP"
		}
		candidate["finishReason"] = finish
	}

	out := map[string]any{"candidates": []any{candidate}}
	if model != "" {
		out["modelVersion"] = model
	}
	if in.Usage.TotalTokens > 0 {
		out["usageMetadata"] = map[string]any{
			"promptTokenCount":     in.Usage.PromptTokens,
			"candidatesTokenCount": in.Usage.CompletionTokens,
			"totalTokenCount":      in.Usage.TotalTokens,
		}
		// A details object that arrived — even with cached_tokens: 0 — is the
		// upstream stating a cache-read count, so the SDK must see the zero. An
		// absent or null details object reports nothing, and inventing a zero
		// there would claim a stat the upstream never made.
		if d := in.Usage.PromptTokensDetails; d != nil {
			usage["cachedContentTokenCount"] = d.CachedTokens
		}
		out["usageMetadata"] = usage
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("gemini client: marshal gemini response: %w", err)
	}
	return raw, nil
}

// ChatChunkToGemini converts one OpenAI SSE chunk payload into a Gemini SSE
// data frame. It returns false when the chunk carries nothing to emit, which is
// what a role-only or empty delta is.
func ChatChunkToGemini(chunk []byte, model string) ([]byte, bool) {
	var in struct {
		Choices []struct {
			Delta struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
			} `json:"delta"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage *struct {
			PromptTokens        int                  `json:"prompt_tokens"`
			CompletionTokens    int                  `json:"completion_tokens"`
			TotalTokens         int                  `json:"total_tokens"`
			PromptTokensDetails *PromptTokensDetails `json:"prompt_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(chunk, &in); err != nil {
		return nil, false
	}
	if len(in.Choices) == 0 {
		return nil, false
	}
	delta := in.Choices[0].Delta
	finish := in.Choices[0].FinishReason

	parts := make([]any, 0, 2)
	if delta.ReasoningContent != "" {
		parts = append(parts, map[string]any{"text": delta.ReasoningContent, "thought": true})
	}
	if ct := deltaContentString(delta.Content); ct != "" {
		parts = append(parts, map[string]any{"text": ct})
	}
	// A delta with neither text nor a finish signal carries nothing Gemini
	// clients can use — the role announcement is one of these.
	if len(parts) == 0 && finish == "" {
		return nil, false
	}
	if len(parts) == 0 {
		parts = append(parts, map[string]any{"text": ""})
	}

	candidate := map[string]any{
		"content": map[string]any{"role": "model", "parts": parts},
		"index":   0,
	}
	if finish != "" {
		mapped := geminiFinishReasons[finish]
		if mapped == "" {
			mapped = "STOP"
		}
		candidate["finishReason"] = mapped
	}
	out := map[string]any{"candidates": []any{candidate}}
	if finish != "" && in.Usage != nil && in.Usage.TotalTokens > 0 {
		usage := map[string]any{
			"promptTokenCount":     in.Usage.PromptTokens,
			"candidatesTokenCount": in.Usage.CompletionTokens,
			"totalTokenCount":      in.Usage.TotalTokens,
		}
		if d := in.Usage.PromptTokensDetails; d != nil {
			usage["cachedContentTokenCount"] = d.CachedTokens
		}
		out["usageMetadata"] = usage
	}
	if model != "" {
		out["modelVersion"] = model
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, false
	}
	return raw, true
}

// maxInlineTextBytes bounds a decoded text/JSON inline attachment. The request
// body already carries the global JSON ceiling (middleware.DefaultMaxBodySize),
// but a base64 payload expands 4/3 on the wire, so a body that fits the ceiling
// can still decode to more than the caller expects to hold in memory at once.
const maxInlineTextBytes = 1 << 20 // 1 MiB decoded

// appendInlineDataPart converts one inlineData part into either an image_url
// block (image/*) or a text block (UTF-8 text/* and JSON), appending it to
// blocks in the order the parts arrived. A non-text, non-image attachment or an
// invalid UTF-8/JSON payload is rejected with an error so the caller surfaces
// HTTP 400 instead of mislabeling the bytes.
//
// Divergence from decolua master@90e7293152: that commit also transcodes
// declared charsets (latin1, ...) and treats XML/YAML as text. This port keeps
// the bounded scope agreed for H1 — UTF-8 text and JSON only, no charset
// transcoding — so a non-UTF-8 charset parameter is ignored rather than
// transcoded, and XML/YAML attachments keep their existing image_url path.
func appendInlineDataPart(in *GeminiInlineData, blocks *[]any) error {
	mime := in.MimeType
	if i := strings.IndexByte(mime, ';'); i >= 0 {
		mime = mime[:i]
	}
	mime = strings.ToLower(strings.TrimSpace(mime))

	if strings.HasPrefix(mime, "image/") {
		*blocks = append(*blocks, map[string]any{
			"type": "image_url",
			"image_url": map[string]any{
				"url": "data:" + in.MimeType + ";base64," + in.Data,
			},
		})
		return nil
	}

	if !isTextMIME(mime) {
		return fmt.Errorf("gemini client: unsupported inline data media type %q", in.MimeType)
	}

	raw, err := base64.StdEncoding.DecodeString(in.Data)
	if err != nil {
		return fmt.Errorf("gemini client: invalid inline text data: %w", err)
	}
	if len(raw) > maxInlineTextBytes {
		return fmt.Errorf("gemini client: inline text data exceeds %d bytes", maxInlineTextBytes)
	}
	if !utf8.Valid(raw) {
		return fmt.Errorf("gemini client: invalid inline text data: not valid UTF-8")
	}
	*blocks = append(*blocks, map[string]any{"type": "text", "text": string(raw)})
	return nil
}

// isTextMIME reports whether a normalized (lowercase, parameter-free) MIME is
// in the bounded H1 scope: UTF-8 text and JSON.
func isTextMIME(mime string) bool {
	return strings.HasPrefix(mime, "text/") ||
		mime == "application/json" || strings.HasSuffix(mime, "+json")
}
