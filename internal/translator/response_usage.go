package translator

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"strings"
)

// extractReasoningText pulls reasoning out of a Chat delta across the three
// shapes vendors use: reasoning_content, reason_result, and reasoning_details,
// plus thinking parts embedded in array-shaped delta.content (Mistral).
func extractReasoningText(delta OpenAIDelta) string {
	if delta.ReasoningContent != "" {
		return delta.ReasoningContent
	}
	if delta.ReasonResult != "" {
		return delta.ReasonResult
	}
	if delta.Reasoning != "" {
		return delta.Reasoning
	}
	if len(delta.ReasoningDetails) > 0 {
		var b strings.Builder
		for _, detail := range delta.ReasoningDetails {
			switch {
			case detail.Text != "":
				b.WriteString(detail.Text)
			case detail.Content != "":
				b.WriteString(detail.Content)
			}
		}
		if s := b.String(); s != "" {
			return s
		}
	}
	// Only when no legacy reasoning field is present: Mistral streams
	// thinking parts inside delta.content arrays.
	if arr, ok := delta.Content.([]any); ok {
		_, think := extractContentParts(arr)
		return think
	}
	return ""
}

func formatSSE(event map[string]any) string {
	eventType, _ := event["type"].(string)
	payload, err := json.Marshal(event)
	if err != nil {
		return fmt.Sprintf("event: %s\ndata: {}\n\n", eventType)
	}
	return fmt.Sprintf("event: %s\ndata: %s\n\n", eventType, string(payload))
}

// CachedTokensFromJSON reads cached prompt tokens from every persisted and
// provider-facing compatibility shape. It returns the first explicit numeric
// value in precedence order and never treats JSON null as a value.
func CachedTokensFromJSON(raw []byte) int {
	if len(raw) == 0 {
		return 0
	}
	var usage struct {
		CachedTokens         *float64 `json:"cached_tokens"`
		CacheReadInputTokens *float64 `json:"cache_read_input_tokens"`
		// Ollama's native shape: prompt_eval_cached_count is a cache-read
		// SUBSET of prompt_eval_count, which Ollama reports cache-INCLUSIVE
		// — the same convention OpenAI and Gemini use. It is not subtracted
		// from the prompt total here; recording it is what lets the cache
		// analytics and the pricing tables see a real cache hit rate.
		PromptEvalCachedCount *float64 `json:"prompt_eval_cached_count"`
		PromptTokensDetails   *struct {
			CachedTokens *float64 `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
		InputTokensDetails *struct {
			CachedTokens *float64 `json:"cached_tokens"`
		} `json:"input_tokens_details"`
	}
	if json.Unmarshal(raw, &usage) != nil {
		return 0
	}
	var promptCached *float64
	if usage.PromptTokensDetails != nil {
		promptCached = usage.PromptTokensDetails.CachedTokens
	}
	var inputCached *float64
	if usage.InputTokensDetails != nil {
		inputCached = usage.InputTokensDetails.CachedTokens
	}
	for _, candidate := range []*float64{
		usage.CachedTokens,
		usage.CacheReadInputTokens,
		promptCached,
		inputCached,
		usage.PromptEvalCachedCount,
	} {
		if candidate != nil && *candidate >= 0 {
			return int(*candidate)
		}
	}
	return 0
}

// ResolveTokensCounts extracts prompt and completion token counts following the
// upstream usage stats precedence:
// prompt: tokens.prompt_tokens || tokens.input_tokens || rowPrompt || 0
// completion: tokens.completion_tokens || tokens.output_tokens || rowCompletion || 0
func ResolveTokensCounts(raw []byte, rowPrompt, rowCompletion int) (int64, int64) {
	prompt := int64(rowPrompt)
	completion := int64(rowCompletion)
	if len(raw) == 0 {
		return prompt, completion
	}
	var usage struct {
		PromptTokens     *float64 `json:"prompt_tokens"`
		InputTokens      *float64 `json:"input_tokens"`
		CompletionTokens *float64 `json:"completion_tokens"`
		OutputTokens     *float64 `json:"output_tokens"`
	}
	if json.Unmarshal(raw, &usage) != nil {
		return prompt, completion
	}
	if usage.PromptTokens != nil && *usage.PromptTokens > 0 {
		prompt = int64(*usage.PromptTokens)
	} else if usage.InputTokens != nil && *usage.InputTokens > 0 {
		prompt = int64(*usage.InputTokens)
	}
	if usage.CompletionTokens != nil && *usage.CompletionTokens > 0 {
		completion = int64(*usage.CompletionTokens)
	} else if usage.OutputTokens != nil && *usage.OutputTokens > 0 {
		completion = int64(*usage.OutputTokens)
	}
	return prompt, completion
}

// NormalizeClaudeUsage converts a fresh Claude usage record to the canonical
// OpenAI shape. The source marker makes repeated calls safe.
func NormalizeClaudeUsage(usage *OpenAIUsage) *OpenAIUsage {
	if usage == nil || usage.PromptCacheIncluded {
		return usage
	}
	usage.PromptTokens += usage.GetCachedTokens() + usage.CacheCreationInputTokens
	usage.PromptCacheIncluded = true
	return usage
}

// ParseClaudeUsage extracts usage from a Claude-format response body. Claude
// prompt cache counters are separate from input_tokens, so canonical OpenAI
// prompt_tokens must include cache reads and creation.
func ParseClaudeUsage(body []byte) *OpenAIUsage {
	var raw struct {
		Usage jsontext.Value `json:"usage"`
	}
	if json.Unmarshal(body, &raw) != nil || len(raw.Usage) == 0 || string(raw.Usage) == "null" {
		return nil
	}
	var keys map[string]jsontext.Value
	if json.Unmarshal(raw.Usage, &keys) != nil {
		return nil
	}
	if _, ok := keys["input_tokens"]; !ok {
		return nil
	}
	var u struct {
		InputTokens              int                  `json:"input_tokens"`
		OutputTokens             int                  `json:"output_tokens"`
		CacheCreationInputTokens int                  `json:"cache_creation_input_tokens"`
		CacheCreation            *claudeCacheCreation `json:"cache_creation"`
	}
	if err := json.Unmarshal(raw.Usage, &u); err != nil {
		return nil
	}
	cacheCreate := u.CacheCreationInputTokens
	// A gateway that reports the write nested rather than flat still has to
	// have it counted before NormalizeClaudeUsage folds the write into prompt_tokens.
	if n, ok := cacheCreationTokensFromUsage(raw.Usage); ok {
		cacheCreate = n
	}
	usage := NormalizeClaudeUsage(&OpenAIUsage{
		PromptTokens:             u.InputTokens,
		CompletionTokens:         u.OutputTokens,
		CachedTokens:             CachedTokensFromJSON(raw.Usage),
		CacheCreationInputTokens: cacheCreate,
	})
	u.CacheCreation.apply(usage)
	return usage
}

// ParseResponseUsage extracts usage from an OpenAI or Claude response body.
func ParseResponseUsage(body []byte) *OpenAIUsage {
	if u := ParseClaudeUsage(body); u != nil {
		return u
	}
	var raw struct {
		Usage jsontext.Value `json:"usage"`
	}
	if json.Unmarshal(body, &raw) != nil || len(raw.Usage) == 0 || string(raw.Usage) == "null" {
		return nil
	}
	var usage OpenAIUsage
	if json.Unmarshal(raw.Usage, &usage) != nil {
		return nil
	}
	usage.CachedTokens = CachedTokensFromJSON(raw.Usage)
	// Resolve the write from the nested spellings too, so an OpenAI-shaped
	// payload that carries only `prompt_tokens_details.cache_creation_tokens`
	// (or the `cache_write_tokens` alias) is still billed and charted.
	if n, ok := cacheCreationTokensFromUsage(raw.Usage); ok {
		usage.CacheCreationInputTokens = n
	}
	usage.PromptCacheIncluded = true
	return &usage
}

// AccumulateClaudeStreamUsage parses usage from Claude SSE chunks (message_start, message_delta).
// It returns a NEW OpenAIUsage on a recognised event (a copy of curr with the
// event's fields applied), and curr unchanged otherwise. The new pointer is what
// lets callers tell "this chunk changed the usage" apart from a no-op by identity.
func AccumulateClaudeStreamUsage(curr *OpenAIUsage, chunk []byte) *OpenAIUsage {
	var raw struct {
		Type    string `json:"type"`
		Message *struct {
			Usage jsontext.Value `json:"usage"`
		} `json:"message"`
		Usage *struct {
			OutputTokens             int `json:"output_tokens"`
			InputTokens              int `json:"input_tokens"`
			CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
			CacheReadInputTokens     int `json:"cache_read_input_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(chunk, &raw) != nil {
		return curr
	}
	if raw.Type != "message_start" && raw.Type != "message_delta" {
		return curr
	}
	next := OpenAIUsage{PromptCacheIncluded: true}
	if curr != nil {
		next = *curr
		next.PromptCacheIncluded = true
	}
	switch raw.Type {
	case "message_start":
		if raw.Message != nil && len(raw.Message.Usage) > 0 && string(raw.Message.Usage) != "null" {
			var u struct {
				InputTokens              int                  `json:"input_tokens"`
				CacheCreationInputTokens int                  `json:"cache_creation_input_tokens"`
				CacheReadInputTokens     int                  `json:"cache_read_input_tokens"`
				CacheCreation            *claudeCacheCreation `json:"cache_creation"`
			}
			if json.Unmarshal(raw.Message.Usage, &u) == nil {
				cacheCreate := u.CacheCreationInputTokens
				if n, ok := cacheCreationTokensFromUsage(raw.Message.Usage); ok {
					cacheCreate = n
				}
				next.CachedTokens = u.CacheReadInputTokens
				next.CacheCreationInputTokens = cacheCreate
				next.PromptTokens = u.InputTokens + u.CacheReadInputTokens + cacheCreate
				u.CacheCreation.apply(&next)
			}
		}
	case "message_delta":
		if raw.Usage != nil {
			next.CompletionTokens = raw.Usage.OutputTokens
			// Alibaba Token Plan and the Alibaba-compatible gateways report
			// message_start.input_tokens as the cache-INCLUSIVE total with no
			// cache breakdown, then message_delta.input_tokens as the
			// NON-CACHED portion beside the cache fields. The generic rule
			// above keeps the start's total and silently drops the cache
			// counts, so every cached token is billed at the full input rate.
			// Adopt the delta's breakdown and rebuild the total from its
			// parts, never letting it fall below the total the start already
			// stated (upstream mergeUsage's preferNextInput, decolua/9router
			// dbe446d05). Re-running it is a no-op: the cache counts the guard
			// reads are the ones this branch just wrote.
			if next.CachedTokens == 0 && next.CacheCreationInputTokens == 0 &&
				(raw.Usage.CacheReadInputTokens > 0 || raw.Usage.CacheCreationInputTokens > 0) {
				parts := raw.Usage.InputTokens + raw.Usage.CacheReadInputTokens + raw.Usage.CacheCreationInputTokens
				next.CachedTokens = raw.Usage.CacheReadInputTokens
				next.CacheCreationInputTokens = raw.Usage.CacheCreationInputTokens
				if parts > next.PromptTokens {
					next.PromptTokens = parts
				}
			}
		}
	}
	return &next
}

// ParseOllamaUsage extracts usage from an Ollama native response body, whose
// counters sit at the TOP level rather than under `usage`.
//
// It returns nil for a body that is not an Ollama completion: the `done` flag is
// what distinguishes the final chunk from the intermediate NDJSON lines, and a
// false positive here would fabricate a usage record for an OpenAI-shaped body.
func ParseOllamaUsage(body []byte) *OpenAIUsage {
	var raw struct {
		Done                  bool `json:"done"`
		PromptEvalCount       *int `json:"prompt_eval_count"`
		EvalCount             *int `json:"eval_count"`
		PromptEvalCachedCount *int `json:"prompt_eval_cached_count"`
	}
	if json.Unmarshal(body, &raw) != nil || !raw.Done {
		return nil
	}
	if raw.PromptEvalCount == nil && raw.EvalCount == nil {
		// `done` also ends a turn that published no counters at all. Nothing
		// to account for.
		return nil
	}
	prompt, completion := 0, 0
	if raw.PromptEvalCount != nil {
		prompt = *raw.PromptEvalCount
	}
	if raw.EvalCount != nil {
		completion = *raw.EvalCount
	}
	usage := &OpenAIUsage{
		PromptTokens:        prompt,
		CompletionTokens:    completion,
		PromptCacheIncluded: true,
	}
	if raw.PromptEvalCachedCount != nil {
		usage.CachedTokens = *raw.PromptEvalCachedCount
	}
	return usage
}
