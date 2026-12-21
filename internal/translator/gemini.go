package translator

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"path/filepath"
	"strings"
)

// ─── OpenAI → Gemini Native Format ───

// GeminiStreamState holds translation state for Gemini stream chunks.
type GeminiStreamState struct {
	// RoleSent tracks whether the deferred `role: "assistant"` delta has been
	// merged into the first real content/reasoning/tool_call delta. Empty
	// prefill frames must not fabricate an assistant turn.
	RoleSent         bool
	MessageStartSent bool
	MessageId        string
	// SessionID is the conversation this stream belongs to, taken from the
	// client's session header. A thought signature is only valid for the call
	// it was issued for, so the store is namespaced by the conversation that
	// produced it rather than by the per-response MessageId — two parallel
	// conversations on one account mint the same tool_call ids often enough
	// that a global key replays the other one's signature.
	SessionID            string
	Model                string
	Usage                *OpenAIUsage
	FinishReason         string
	LastThoughtSignature string
	// APIKeyId scopes bare-key thought signatures when a client sends no
	// session header, so two keys on one account never replay each other's
	// signature through the shared tool_call_id namespace.
	APIKeyId      string
	ToolCallCount int
}

// GeminiFileData represents remote or uploaded files referenced by URI.
type GeminiFileData struct {
	FileUri  string `json:"fileUri"`
	MimeType string `json:"mimeType"`
}

// GeminiPart is a single part in a Gemini content block.
type GeminiPart struct {
	Text             string              `json:"text,omitempty"`
	Thought          *bool               `json:"thought,omitempty"`
	ThoughtSignature string              `json:"thoughtSignature,omitempty"`
	FunctionCall     *GeminiFunctionCall `json:"functionCall,omitempty"`
	FunctionResponse *GeminiFunctionResp `json:"functionResponse,omitempty"`
	InlineData       *GeminiInlineData   `json:"inlineData,omitempty"`
	FileData         *GeminiFileData     `json:"fileData,omitempty"`
}

// UnmarshalJSON handles both thoughtSignature (camelCase) and thought_signature (snake_case).
func (p *GeminiPart) UnmarshalJSON(data []byte) error {
	type Alias GeminiPart
	aux := &struct {
		ThoughtSignatureSnake string `json:"thought_signature"`
		*Alias
	}{
		Alias: (*Alias)(p),
	}
	if err := json.Unmarshal(data, aux); err != nil {
		return err
	}
	if aux.ThoughtSignatureSnake != "" && p.ThoughtSignature == "" {
		p.ThoughtSignature = aux.ThoughtSignatureSnake
	}
	return nil
}

type GeminiFunctionCall struct {
	Name string         `json:"name"`
	Args map[string]any `json:"args"`
	// ID correlates a call with its response. Gemini rejects a functionResponse
	// whose id does not match an open call, so the terminal-turn guard below has
	// to be able to echo it.
	ID string `json:"id,omitempty"`
}

// DefaultThinkingSignature is the hardcoded thought signature the Next.js
// reference backfills onto functionCall parts that arrive without one
// (DEFAULT_THINKING_AG_SIGNATURE from open-sse/config/defaultThinkingSignature.js).
// Gemini thinking models reject a current-turn function call that carries no
// thought_signature; this keeps combos mixing Gemini with non-Gemini models
// from 400ing. The real signature (via __ts__ transport) is preferred whenever
// it exists.
const DefaultThinkingSignature = "EuwGCukGAXLI2nxwZIq54WWSoL/YN0P3TsDZ7zRnLi8g0S4aVr2HUGxvaHKySuY6HAVzcE0GPGjXrytLIldxthSvfxgUlJh6Qa9Z+Oj5QZBlYdg6HaJ6yuY5R7waE6rdwBsRf7Ft2j3DJ9rMi9qhWFqApewYtPhls3VHtuvND3l8Rm09+lbAXQs6KKWEWrxNLKTBkfpMgXhRERc/TQRMZu1twAablm6/Zk1tsYRvfWKLsNbeKF+CCojJdXJKvnR/8Ouuoa+Y2Ti20hcW7aZIIjZDFYPU//k6Ybmhg69J/imbFai2ckhfLaisqdDkdoIiBJScTOUvYqP6AE9d4MsydSC+UlhIMk4hoP76R8vUSCZRMkjOaDXstf/QoVZKbt94wyRZgAJ1G0BqI8L5ow86kLpA4wJEtxsRGymOE4bKUvApveBakYDNM9APkf+LbtbzWSseGjoZcSlycF9iN8Q2XNYKRrHbv3Lr5Y8JjdH/5y/6SHkNehTEZugaeGnSPSyCTWto1kQgHpxdWmhkLfJGNUGLmue7Mesj4TSms4J33mRpYVhNB/J333FCqIP0hr/E7BkkjEn7yZ4X7SQlh+xKPurapsnHRwiKmtsilmEFrnTE9iQr+pMr6M29qqFNv1tr5yumbaJw8JW9sB15tNsRv+dW6BjNanbsKz7HCgKUBc8tGy+7YuhXzAfViyRefcjK7eZW0Fbyt7AbybJTKz78W8NH7ye6LAwzOebXpeZ4D43fNIt8bKh26qgduSQv/7o+pAflkuqHZ99YWgHQ8h8OkZFi3eOiSYjsjhdZ/czWOdoPI/OnqIldzMPF5YlrKBLFX8VhRKVmqgsmWf5PHGulHhMkVlS+XG2UIseGy69ARa93D78Gsa+1n1kJr7EEB7Rh+27vUMxVYLdz1yMSvE5nalTAlg/ZeG8+XQ0cHuAI3KbQpHW2Q++RdXfm5JzD5WdJZUU+Zn8t8UUn85BH4RxZLeE0qJikgSsKoYVBc6YhiMjhPgkR95ReimY4Z0xCJdRo1gjexOFeODZMpQF6Yxnoic7IrdgsFA3iePTbFnPp3IAM1fAThWhXJUn3QInUOTd5o1qmTmn6REbL15g/JQNl+dqUoPkhleeb2V3kjqp1okmO3wMZbPknR3S1LZNmlS72/iBQUm+n2b/RCn4PjmM2"

type GeminiFunctionResp struct {
	Name     string          `json:"name"`
	ID       string          `json:"id,omitempty"`
	Response *GeminiFuncResp `json:"response,omitempty"`
}

type GeminiFuncResp struct {
	Result any `json:"result,omitempty"`
	// raw holds the verbatim response object bytes, captured on unmarshal.
	// The client request direction stringifies `result` when it is truthy and
	// falls back to the whole response object otherwise (upstream
	// `response?.result || response || {}`), so keys beside "result" must
	// survive the decode.
	raw jsontext.Value
	// resultRaw holds the verbatim `result` value bytes. Re-emitting them
	// verbatim matters: decoding result into a map loses the member order,
	// and json/v2 re-marshals decoded maps in unstable order, which would
	// make the tool payload non-deterministic byte for byte.
	resultRaw jsontext.Value
}

// UnmarshalJSON decodes the known result field and keeps the verbatim object
// for the whole-response fallback.
func (r *GeminiFuncResp) UnmarshalJSON(data []byte) error {
	type alias GeminiFuncResp
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*r = GeminiFuncResp(a)
	if len(data) > 0 {
		r.raw = append(jsontext.Value(nil), data...)
	}
	var fields struct {
		Result jsontext.Value `json:"result"`
	}
	if err := json.Unmarshal(data, &fields); err == nil && len(fields.Result) > 0 {
		r.resultRaw = append(jsontext.Value(nil), fields.Result...)
	}
	return nil
}

// remoteImageMimeType maps a remote image URL extension to a concrete MIME
// type for the fileData fallback in convertContentToGeminiParts. The result
// comes from a fixed set, never from the URL, so a caller-supplied URL cannot
// inject anything into the emitted MIME string; unknown extensions fall back
// to the default. Port of decolua/9router 7ba1d1ca (remoteImageMimeType),
// serving the same Antigravity "Unsupported mime type: image/*" 400).
func remoteImageMimeType(rawURL string) string {
	path := rawURL
	if idx := strings.IndexByte(path, '?'); idx >= 0 {
		path = path[:idx]
	}
	if idx := strings.IndexByte(path, '#'); idx >= 0 {
		path = path[:idx]
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	case ".bmp":
		return "image/bmp"
	}
	return "image/png"
}

type GeminiInlineData struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

// GeminiContent is one message in Gemini's contents array.
type GeminiContent struct {
	Role  string       `json:"role"`
	Parts []GeminiPart `json:"parts"`
}

// GeminiTool is the tool definition format Gemini expects.
type GeminiTool struct {
	FunctionDeclarations []GeminiFunctionDecl `json:"functionDeclarations"`
}

type GeminiFunctionDecl struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Parameters  any    `json:"parameters,omitempty"`
}

// GeminiRequest is the full Gemini API request body.
//
// The JSON member names are lowerCamelCase, which is what both the public
// v1beta API and the Cloud Code/Antigravity envelope use on the wire. Upstream's
// translator emits the same spelling (open-sse/translator/request/openai-to-gemini.js),
// and the real agy 1.5.9 CLI sends `systemInstruction` — the snake_case spelling
// this struct used before was accepted by protojson but was a fingerprint no
// official client presents.
type GeminiRequest struct {
	SystemInstruction *GeminiContent  `json:"systemInstruction,omitempty"`
	Contents          []GeminiContent `json:"contents"`
	Tools             []GeminiTool    `json:"tools,omitempty"`
	ToolConfig        any             `json:"toolConfig,omitempty"`
	GenerationConfig  jsontext.Value  `json:"generationConfig,omitempty"`
	// SessionID is the numeric Cloud Code conversation id the official client
	// scopes a cascade to. It is only populated on the Antigravity lane; the
	// public Gemini API has no such field and omitempty keeps it off that wire.
	SessionID string `json:"sessionId,omitempty"`
	// Labels carries the native Antigravity identity (trajectory_id,
	// last_step_index, used_claude, used_claude_conservative) the official
	// client sends beside sessionId inside the generateContent request. Only
	// populated on the Antigravity lane.
	Labels map[string]string `json:"labels,omitempty"`
}

// GeminiPromptFeedback reports why a prompt was blocked before any candidate
// was produced (SAFETY, RECITATION, ...). Both the non-stream response and the
// SSE chunk carry it (issue #2940).
type GeminiPromptFeedback struct {
	BlockReason string `json:"blockReason,omitempty"`
}

// GeminiResponse is the Gemini API response body (non-stream).
type GeminiResponse struct {
	Candidates []struct {
		Content      *GeminiContent `json:"content,omitempty"`
		FinishReason string         `json:"finishReason,omitempty"`
	} `json:"candidates"`
	PromptFeedback *GeminiPromptFeedback `json:"promptFeedback,omitempty"`
	UsageMetadata  *struct {
		PromptTokenCount        int `json:"promptTokenCount"`
		CandidatesTokenCount    int `json:"candidatesTokenCount"`
		CachedContentTokenCount int `json:"cachedContentTokenCount,omitempty"`
		CachedContentToken      int `json:"cachedContentToken,omitempty"`
		CandidatesTokenDetails  *struct {
			ReasoningTokens int `json:"reasoningTokens"`
		} `json:"candidatesTokenDetails,omitempty"`
	} `json:"usageMetadata,omitempty"`
}

// GeminiStreamChunk represents one SSE chunk from Gemini stream.
type GeminiStreamChunk struct {
	Candidates []struct {
		Content      *GeminiContent `json:"content,omitempty"`
		FinishReason string         `json:"finishReason,omitempty"`
		Index        int            `json:"index"`
	} `json:"candidates"`
	PromptFeedback *GeminiPromptFeedback `json:"promptFeedback,omitempty"`
	UsageMetadata  *struct {
		PromptTokenCount        int `json:"promptTokenCount"`
		CandidatesTokenCount    int `json:"candidatesTokenCount"`
		CachedContentTokenCount int `json:"cachedContentTokenCount,omitempty"`
		CachedContentToken      int `json:"cachedContentToken,omitempty"`
	} `json:"usageMetadata,omitempty"`
}
