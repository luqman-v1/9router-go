package translator

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"strings"
	"time"

	"9router/proxy/internal/pricing"
)

// StreamState holds translation state for a single SSE stream.
type StreamState struct {
	CreatedAt            time.Time
	MessageStartSent     bool
	MessageId            string
	Model                string
	NextBlockIndex       int
	TextBlockStarted     bool
	TextBlockClosed      bool
	TextBlockIndex       int
	ThinkingBlockStarted bool
	ThinkingBlockIndex   int
	ToolCalls            map[int]ToolCallState
	ToolArgBuffers       map[int]*strings.Builder
	// DSMLBuffer accumulates response content that may contain DeepSeek DSML
	// tool invocation blocks across stream chunks.
	DSMLBuffer string
	// DSMLBuffered records that a DSML marker was seen and buffered content is
	// being held back until finish rather than streamed as raw text.
	DSMLBuffered bool
	// DSMLEmitted is the number of DSML tool calls already emitted as tool_use
	// blocks, so a re-parse of the growing buffer does not re-emit them.
	DSMLEmitted int
	// DSMLCleanedLen is how many bytes of the cleaned buffer have already been
	// streamed as text, so cleaned text is never streamed twice.
	DSMLCleanedLen int
	FinishReason   string
	Usage          *OpenAIUsage
	// TerminalSent records that the terminal message_delta + message_stop
	// pair actually went out. FinishReason alone does not imply it: with
	// stream_options.include_usage the usage chunk arrives AFTER the finish
	// chunk, so the terminal is deferred until the usage is known (or the
	// stream ends) — see TranslateOpenAIToClaudeStreamSession.
	TerminalSent bool
	// ToolsFlushed records that the tool_use blocks were already emitted (with
	// their input_json_delta and content_block_stop) by the finish chunk.
	// EnsureStreamClosed must not emit them a second time: a content_block_delta
	// after content_block_stop is an event Claude Code rejects as a malformed
	// stream.
	ToolsFlushed bool
	// PromptEstimate is the request-body token estimate popped from
	// SeedStreamPromptEstimate when message_start went out. It is consulted
	// by the terminal usage block only when the upstream never reported
	// prompt tokens; it never enters Usage or the analytics path.
	PromptEstimate int
	// PricingProvider/PricingModel are the pair the ledger prices this
	// stream with, seeded by SeedStreamPricing from the forwarder. The
	// terminal usage block reads them to stamp the same cost the
	// usageHistory row records.
	PricingProvider string
	PricingModel    string
}

// ToolCallState holds partial tool call info during streaming.
type ToolCallState struct {
	ID         string
	Name       string
	BlockIndex int
}

// OpenAIUsage tracks token counts.
type OpenAIUsage struct {
	PromptTokens             int `json:"prompt_tokens"`
	CompletionTokens         int `json:"completion_tokens"`
	CachedTokens             int `json:"cached_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	// Anthropic splits a cache write by the window it was billed at. They are
	// kept apart because the two windows are priced differently (1.25x vs 2x)
	// and an operator tuning the ttl needs to see which one traffic used.
	CacheCreation5mInputTokens int                      `json:"cache_creation_5m_input_tokens,omitempty"`
	CacheCreation1hInputTokens int                      `json:"cache_creation_1h_input_tokens,omitempty"`
	PromptTokensDetails        *PromptTokensDetails     `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails    *CompletionTokensDetails `json:"completion_tokens_details,omitempty"`
	// CacheWriteTokens is the `cache_write_tokens` spelling several gateways use
	// for the same count `cache_creation_input_tokens` carries. It is kept apart
	// from the flat field so the precedence between the two stays explicit.
	CacheWriteTokens    int                 `json:"cache_write_tokens,omitempty"`
	InputTokensDetails  *InputTokensDetails `json:"input_tokens_details,omitempty"`
	PromptCacheIncluded bool                `json:"-"`
	// Cost is the gateway's own USD estimate for the request, stamped by
	// StampCost from the same internal/pricing calculation the usageHistory
	// row records (issue #2688). Unset — and omitted on the wire — when
	// nothing prices the model or the turn prices to zero: an invented zero
	// is worse than an absent field.
	Cost float64 `json:"cost,omitempty"`
	// CostDetails is the input/output split behind Cost. The
	// upstream_inference_* variants this fork's pricing cannot break down are
	// omitted rather than zero-filled.
	CostDetails *UsageCostDetails `json:"cost_details,omitempty"`
}

// UsageCostDetails is the wire's cost breakdown, named after OpenRouter's
// usage-accounting shape. Only the split this fork's pricing genuinely
// computes appears: the input side and the output side of CalculateCost.
type UsageCostDetails struct {
	UpstreamInferencePromptCost      float64 `json:"upstream_inference_prompt_cost,omitempty"`
	UpstreamInferenceCompletionsCost float64 `json:"upstream_inference_completions_cost,omitempty"`
}

// PricingTokens renders the counts the pricing formula reads. prompt_tokens
// is cache-inclusive: the cached and cache-creation subsets are handed over
// so the formula can take them out of the input rate — the same hand-off the
// completion path makes before pricing the ledger row.
func (u *OpenAIUsage) PricingTokens() pricing.TokenCounts {
	if u == nil {
		return pricing.TokenCounts{}
	}
	return pricing.TokenCounts{
		PromptTokens:          u.PromptTokens,
		CompletionTokens:      u.CompletionTokens,
		CachedTokens:          u.GetCachedTokens(),
		CacheCreationTokens:   u.CacheCreationInputTokens,
		CacheCreation1hTokens: u.CacheCreation1hInputTokens,
		ReasoningTokens:       u.ReasoningTokens(),
	}
}

// StampCost prices the turn from the gateway's own tables (operator overrides
// first) and records it on the usage object, so the client-facing write-back
// and the usageHistory row read one calculation. A model the tables do not
// price — or one priced at zero — leaves the fields unset.
func (u *OpenAIUsage) StampCost(provider, model string) {
	if u == nil || provider == "" || model == "" {
		return
	}
	bd, total, ok := pricing.EstimateCostBreakdown(provider, model, u.PricingTokens())
	if !ok || total == 0 {
		return
	}
	u.Cost = total
	u.CostDetails = &UsageCostDetails{
		UpstreamInferencePromptCost:      bd.PromptCost,
		UpstreamInferenceCompletionsCost: bd.CompletionCost,
	}
}

// claudeCacheCreation is Anthropic's per-window split of a cache write.
// Older models and non-Anthropic upstreams omit it, so a nil pointer means
// "not reported" rather than "no 5-minute write".
type claudeCacheCreation struct {
	Ephemeral5m int `json:"ephemeral_5m_input_tokens"`
	Ephemeral1h int `json:"ephemeral_1h_input_tokens"`
}

// apply copies the split onto u. It is safe on a nil receiver so a caller can
// chain it without a nil check.
func (cc *claudeCacheCreation) apply(u *OpenAIUsage) {
	if cc == nil || u == nil {
		return
	}
	u.CacheCreation5mInputTokens = cc.Ephemeral5m
	u.CacheCreation1hInputTokens = cc.Ephemeral1h
}

// InputTokensDetails carries the Responses-shaped input token detail, including
// the cache-write counters a provider reports nested rather than flat.
type InputTokensDetails struct {
	CachedTokens int `json:"cached_tokens"`
	// CacheCreationTokens is the nested `cache_creation_tokens` spelling of the
	// cache write. Zero means "not reported here", never "reported as zero".
	CacheCreationTokens int `json:"cache_creation_tokens,omitempty"`
	// CacheCreationInputTokens is the nested `cache_creation_input_tokens`
	// spelling gateways built on new-api use.
	CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`
	// CacheWriteTokens is the nested `cache_write_tokens` alias.
	CacheWriteTokens int `json:"cache_write_tokens,omitempty"`
	// CacheCreationInPrompt records whether the write is already inside the
	// prompt total. Nil means the provider stated no inclusion contract.
	CacheCreationInPrompt *bool `json:"cache_creation_in_prompt,omitempty"`
	// CacheCreation5mInputTokens and CacheCreation1hInputTokens carry the
	// per-window split beside the nested total.
	CacheCreation5mInputTokens int `json:"cache_creation_5m_input_tokens,omitempty"`
	CacheCreation1hInputTokens int `json:"cache_creation_1h_input_tokens,omitempty"`
}

type PromptTokensDetails struct {
	CachedTokens int `json:"cached_tokens"`
	// CacheCreationTokens is the nested `cache_creation_tokens` spelling of the
	// cache write, as chat-shaped upstreams report it.
	CacheCreationTokens int `json:"cache_creation_tokens,omitempty"`
	// CacheCreationInputTokens is the nested `cache_creation_input_tokens`
	// spelling gateways built on new-api use.
	CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`
	// CacheWriteTokens is the nested `cache_write_tokens` alias.
	CacheWriteTokens int `json:"cache_write_tokens,omitempty"`
	// CacheCreationInPrompt records whether the write is already inside the
	// prompt total. Nil means the provider stated no inclusion contract.
	CacheCreationInPrompt *bool `json:"cache_creation_in_prompt,omitempty"`
}

func (u *OpenAIUsage) GetCachedTokens() int {
	if u == nil {
		return 0
	}
	if u.CachedTokens > 0 {
		return u.CachedTokens
	}
	if u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens > 0 {
		return u.PromptTokensDetails.CachedTokens
	}
	return 0
}

type CompletionTokensDetails struct {
	ReasoningTokens int `json:"reasoning_tokens"`
}

func (u *OpenAIUsage) ReasoningTokens() int {
	if u != nil && u.CompletionTokensDetails != nil {
		return u.CompletionTokensDetails.ReasoningTokens
	}
	return 0
}

// OpenAIChunk represents a single SSE chunk from an OpenAI-compatible stream.
type OpenAIChunk struct {
	ID      string         `json:"id"`
	Model   string         `json:"model"`
	Choices []OpenAIChoice `json:"choices"`
	Usage   *OpenAIUsage   `json:"usage"`
}

// OpenAIChoice holds one choice from an OpenAI stream chunk.
type OpenAIChoice struct {
	Index        int         `json:"index"`
	Delta        OpenAIDelta `json:"delta"`
	FinishReason *string     `json:"finish_reason"`
}

// OpenAIResponse represents a non-streaming OpenAI-compatible response.
type OpenAIResponse struct {
	ID      string                 `json:"id"`
	Model   string                 `json:"model"`
	Choices []OpenAIResponseChoice `json:"choices"`
	Usage   *OpenAIUsage           `json:"usage"`
}

// OpenAIResponseChoice holds one choice from a non-streaming OpenAI response.
type OpenAIResponseChoice struct {
	Index        int           `json:"index"`
	Message      OpenAIRespMsg `json:"message"`
	FinishReason *string       `json:"finish_reason"`
}

// OpenAIRespMsg holds the message in a non-streaming OpenAI response choice.
type OpenAIRespMsg struct {
	Role string `json:"role"`
	// Content is any, not string: Mistral non-stream and several gateways
	// answer with array-shaped content parts, and a string field fails the
	// whole Unmarshal (issue #2918). extractContentString handles both shapes.
	Content          any                    `json:"content"`
	ReasoningContent string                 `json:"reasoning_content"`
	ReasonResult     string                 `json:"reason_result"`
	Reasoning        string                 `json:"reasoning"`
	ToolCalls        []OpenAIToolCallStream `json:"tool_calls"`
}

// OpenAIReasoningDetail is one entry of reasoning_details. Vendors disagree on
// the shape: some send a bare string, others an object carrying text or content.
type OpenAIReasoningDetail struct {
	Text    string
	Content string
}

// UnmarshalJSON accepts both the bare-string and the object shape.
func (d *OpenAIReasoningDetail) UnmarshalJSON(b []byte) error {
	var raw any
	if err := json.Unmarshal(b, &raw); err != nil {
		return fmt.Errorf("OpenAIReasoningDetail.UnmarshalJSON: %w", err)
	}
	switch v := raw.(type) {
	case string:
		d.Text = v
	case map[string]any:
		d.Text, _ = v["text"].(string)
		d.Content, _ = v["content"].(string)
	}
	return nil
}

// MarshalJSON emits the bare string when the entry carries nothing but text, so
// a translated request round-trips back to the shape the vendor expects.
func (d OpenAIReasoningDetail) MarshalJSON() ([]byte, error) {
	if d.Content == "" {
		return json.Marshal(d.Text)
	}
	return json.Marshal(map[string]string{"text": d.Text, "content": d.Content})
}

// OpenAIDelta holds the per-chunk delta in an OpenAI stream.
type OpenAIDelta struct {
	Role             string                  `json:"role"`
	Content          any                     `json:"content"`
	ReasoningContent string                  `json:"reasoning_content"`
	ReasonResult     string                  `json:"reason_result"`
	Reasoning        string                  `json:"reasoning"`
	ReasoningDetails []OpenAIReasoningDetail `json:"reasoning_details,omitempty"`
	ToolCalls        []OpenAIToolCallStream  `json:"tool_calls"`
}

// OpenAIToolCallStream holds a streaming tool call fragment.
type OpenAIToolCallStream struct {
	Index    *int                  `json:"index"`
	ID       string                `json:"id,omitempty"`
	Type     string                `json:"type,omitempty"`
	Function *OpenAIFunctionStream `json:"function,omitempty"`
}

// OpenAIFunctionStream holds a streaming function call fragment.
type OpenAIFunctionStream struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

// Claude System Prompt block
type ClaudeSystemBlock struct {
	Type         string         `json:"type"`
	Text         string         `json:"text"`
	CacheControl jsontext.Value `json:"cache_control,omitempty"`
}

// ClaudeContentBlock represents one content block in a Claude message.
type ClaudeContentBlock struct {
	Type      string             `json:"type"`
	Text      string             `json:"text,omitempty"`
	Thinking  string             `json:"thinking,omitempty"`
	Source    *ClaudeImageSource `json:"source,omitempty"`
	ID        string             `json:"id,omitempty"`
	Name      string             `json:"name,omitempty"`
	Input     jsontext.Value     `json:"input,omitempty"`
	ToolUseID string             `json:"tool_use_id,omitempty"`
	Content   jsontext.Value     `json:"content,omitempty"`
	// CacheControl is Anthropic's per-block prompt-cache breakpoint. The
	// Claude→OpenAI converter carries it through only for the OpenRouter
	// Anthropic lane, where the marker must reach the filter so the breakpoints
	// survive to the Anthropic-backed model (upstream OmniRoute #19755 parity).
	CacheControl jsontext.Value `json:"cache_control,omitempty"`
}

// ClaudeImageSource holds base64 image data.
type ClaudeImageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

// ClaudeMessage is a single message in a Claude request.
type ClaudeMessage struct {
	Role    string         `json:"role"`
	Content jsontext.Value `json:"content"`
}

// ClaudeTool describes a tool in a Claude request.
type ClaudeTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema jsontext.Value `json:"input_schema,omitempty"`
	// Strict is not an Anthropic-native field; it is carried through translation
	// so a client instruction survives a Claude<->OpenAI hop (parity with
	// decolua/9router#4607). Pointer + omitempty keeps "unset" distinguishable
	// from an explicit false, which is a real client instruction. A non-boolean
	// value is dropped rather than fatal — see UnmarshalStrict.
	Strict *bool `json:"strict,omitempty"`
	// CacheControl is Anthropic's per-tool prompt-cache breakpoint, preserved
	// for the OpenRouter Anthropic lane alongside the content-block markers
	// (upstream OmniRoute #19755 parity).
	CacheControl jsontext.Value `json:"cache_control,omitempty"`
}

// UnmarshalStrict decodes a tool strict flag, reporting whether one was
// actually present. Upstream reads it behind a `typeof === "boolean"` guard,
// so a non-boolean is ignored, not an error; a plain *bool would instead fail
// the whole request body on `"strict":"yes"`.
func UnmarshalStrict(data []byte) (*bool, error) {
	var v bool
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, nil //nolint:nilerr // non-boolean means "unset"
	}
	return &v, nil
}

// claudeToolJSON mirrors ClaudeTool with the strict field left raw, so a
// non-boolean value can be dropped instead of aborting the decode.
type claudeToolJSON struct {
	Name         string         `json:"name"`
	Description  string         `json:"description,omitempty"`
	InputSchema  jsontext.Value `json:"input_schema,omitempty"`
	Strict       jsontext.Value `json:"strict,omitempty"`
	CacheControl jsontext.Value `json:"cache_control,omitempty"`
}

// UnmarshalJSON decodes a Claude tool, dropping a non-boolean strict.
func (t *ClaudeTool) UnmarshalJSON(data []byte) error {
	var raw claudeToolJSON
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	t.Name, t.Description, t.InputSchema = raw.Name, raw.Description, raw.InputSchema
	t.CacheControl = raw.CacheControl
	if len(raw.Strict) > 0 {
		strict, err := UnmarshalStrict(raw.Strict)
		if err != nil {
			return err
		}
		t.Strict = strict
	}
	return nil
}

// ClaudeToolChoice represents the tool_choice field.
type ClaudeToolChoice struct {
	Type string `json:"type"`
	// DisableParallelToolUse is Claude's single-tool-call policy: the model may
	// emit at most one tool call per turn. It is the counterpart of OpenAI's
	// parallel_tool_calls:false (parity with decolua/9router#4581). Plain bool
	// with omitempty: only an explicit true is worth putting on the wire.
	DisableParallelToolUse bool   `json:"disable_parallel_tool_use,omitempty"`
	Name                   string `json:"name,omitempty"`
}

// ClaudeThinking represents the thinking configuration in a Claude request.
type ClaudeThinking struct {
	Type   string `json:"type"`
	Budget int    `json:"budget_tokens,omitempty"`
}

type ClaudeOutputConfig struct {
	Effort string `json:"effort,omitempty"`
}

// ClaudeRequest is the full Claude /v1/messages request body.
//
// The three optional controls a Claude client may send in any JSON type are
// held as raw values and validated on conversion: a string-encoded
// "max_tokens": "4096" used to fail the unmarshal of the whole body, and 0 or
// a negative budget used to reach the upstream (CLIProxyAPI 36c837c6 #8214
// prior art — not decolua parity).
type ClaudeRequest struct {
	Model        string              `json:"model"`
	Messages     []ClaudeMessage     `json:"messages"`
	System       jsontext.Value      `json:"system,omitempty"`
	Temperature  *float64            `json:"temperature,omitempty"`
	MaxTokens    jsontext.Value      `json:"max_tokens,omitempty"`
	TopP         jsontext.Value      `json:"top_p,omitempty"`
	StopSequence jsontext.Value      `json:"stop_sequences,omitempty"`
	Thinking     *ClaudeThinking     `json:"thinking,omitempty"`
	OutputConfig *ClaudeOutputConfig `json:"output_config,omitempty"`
	Tools        []ClaudeTool        `json:"tools,omitempty"`
	ToolChoice   *jsontext.Value     `json:"tool_choice,omitempty"`
	Stream       bool                `json:"stream,omitempty"`
}

// OpenAIRequest is the translated OpenAI-compatible request body.
type OpenAIRequest struct {
	Model               string          `json:"model"`
	Messages            []OpenAIMessage `json:"messages"`
	Temperature         *float64        `json:"temperature,omitempty"`
	MaxTokens           *int            `json:"max_tokens,omitempty"`
	MaxCompletionTokens *int            `json:"max_completion_tokens,omitempty"`
	Tools               []OpenAITool    `json:"tools,omitempty"`
	ToolChoice          any             `json:"tool_choice,omitempty"`
	// ParallelToolCalls carries OpenAI's single-tool-call policy. Pointer so an
	// absent field stays absent while an explicit false still serialises.
	ParallelToolCalls *bool    `json:"parallel_tool_calls,omitempty"`
	TopP              *float64 `json:"top_p,omitempty"`
	// Stop is OpenAI's string-or-array stop field, so it stays untyped.
	Stop any `json:"stop,omitempty"`
	// ResponseFormat is OpenAI's response_format in whatever shape the client
	// sent, so it stays raw JSON. N is OpenAI's choices-per-prompt count.
	// Both change the completion while leaving the prompt byte-identical, so
	// the semantic cache key folds them; omitempty keeps an absent field out
	// of any re-encoded body.
	ResponseFormat  jsontext.Value `json:"response_format,omitempty"`
	N               *int           `json:"n,omitempty"`
	ReasoningEffort string         `json:"reasoning_effort,omitempty"`
	Stream          bool           `json:"stream,omitempty"`
}

// OpenAIMessage is a single message in OpenAI format.
type OpenAIMessage struct {
	Role             string           `json:"role"`
	Content          any              `json:"content,omitempty"` // string or []OpenAIContentBlock
	ReasoningContent string           `json:"reasoning_content,omitempty"`
	ToolCalls        []OpenAIToolCall `json:"tool_calls,omitempty"`
	ToolCallID       string           `json:"tool_call_id,omitempty"` // used for tool role messages
}

// OpenAIContentBlock holds one content block (text or image_url).
type OpenAIContentBlock struct {
	Type     string          `json:"type"`
	Text     string          `json:"text,omitempty"`
	ImageUrl *OpenAIImageUrl `json:"image_url,omitempty"`
	File     *OpenAIFile     `json:"file,omitempty"`
	// CacheControl is Anthropic's per-block prompt-cache breakpoint. The
	// Claude→OpenAI converter carries it through only for the OpenRouter
	// Anthropic lane so the marker survives the filter; every other lane
	// strips it (upstream OmniRoute #19755 parity).
	CacheControl jsontext.Value `json:"cache_control,omitempty"`
}

// OpenAIFile holds inline file/document data (e.g. data:application/pdf;base64,...).
type OpenAIFile struct {
	FileData string `json:"file_data"`
}

// OpenAIImageUrl holds a data URL for inline images.
type OpenAIImageUrl struct {
	URL string `json:"url"`
}

// OpenAIToolCall represents a tool call in OpenAI format.
type OpenAIToolCall struct {
	ID       string             `json:"id"`
	Type     string             `json:"type"`
	Function OpenAIFunctionCall `json:"function"`
}

// OpenAIFunctionCall holds a function call in OpenAI format.
type OpenAIFunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// OpenAITool describes a tool definition in OpenAI format.
type OpenAITool struct {
	Type     string         `json:"type"`
	Function OpenAIFunction `json:"function"`
	// CacheControl is Anthropic's per-tool prompt-cache breakpoint, preserved
	// for the OpenRouter Anthropic lane (upstream OmniRoute #19755 parity).
	CacheControl jsontext.Value `json:"cache_control,omitempty"`
}

// OpenAIFunction holds the function definition for an OpenAI tool.
type OpenAIFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  jsontext.Value `json:"parameters,omitempty"`
	// Strict preserves an explicit client strict mode in both directions
	// (parity with decolua/9router#4607/#4543/#4573). Pointer + omitempty keeps
	// "unset" distinguishable from an explicit false.
	Strict *bool `json:"strict,omitempty"`
}
