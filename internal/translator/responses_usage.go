package translator

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
)

// ParseResponsesUsage reads the usage a Responses-native upstream reports,
// which counts input_tokens/output_tokens instead of the Chat Completions
// prompt_tokens/completion_tokens. Usage logging and cost estimation read the
// Chat shape everywhere, so a Responses body relayed untouched would otherwise
// log zero tokens for every codex, grok-cli or perplexity-agent turn.
func ParseResponsesUsage(body []byte) *OpenAIUsage {
	// The typed envelope only carries the Responses field spellings, so a body
	// is accepted when either half parses. The raw half is what the nested
	// cache-write counters are read off.
	var typed struct {
		Usage    *ResponsesUsage `json:"usage"`
		Response *struct {
			Usage *ResponsesUsage `json:"usage"`
		} `json:"response"`
	}
	var rawEnv struct {
		Usage    jsontext.Value `json:"usage"`
		Response *struct {
			Usage jsontext.Value `json:"usage"`
		} `json:"response"`
	}
	typedOK := json.Unmarshal(body, &typed) == nil
	rawOK := json.Unmarshal(body, &rawEnv) == nil
	if !typedOK && !rawOK {
		return nil
	}

	u := typed.Usage
	if u == nil && typed.Response != nil {
		u = typed.Response.Usage
	}
	raw := rawEnv.Usage
	if len(raw) == 0 || string(raw) == "null" {
		if rawEnv.Response != nil && len(rawEnv.Response.Usage) > 0 && string(rawEnv.Response.Usage) != "null" {
			raw = rawEnv.Response.Usage
		} else {
			raw = nil
		}
	}
	writeCount, writeReported := cacheCreationTokensFromUsage(raw)
	if u == nil {
		// A body carrying only the Chat spellings still has a usage object;
		// rebuilding it from the raw half keeps the write resolvable.
		if len(raw) == 0 || string(raw) == "null" {
			return nil
		}
		u = &ResponsesUsage{}
		if json.Unmarshal(raw, u) != nil {
			return nil
		}
	}
	// Reject a usage object that carries no information at all: every counter
	// zero, no details object, no cache write. This matches base 469edcfa5,
	// which left the struct zero only when nothing was set, and rejects
	// malformed values (`{"usage":5}`, `{"usage":"abc"}`,
	// `{"usage":{"input_tokens":"abc"}}`) that decode to an empty struct.
	// A present details object (even cached_tokens: 0) or a details-only
	// reasoning count is a real report and is kept.
	if u.InputTokens == 0 && u.PromptTokens == 0 && u.OutputTokens == 0 && u.CompletionTokens == 0 &&
		u.CachedTokens == 0 && u.CacheReadInputTokens == 0 &&
		u.InputTokensDetails == nil && u.PromptTokensDetails == nil &&
		u.OutputTokensDetails == nil && u.CompletionTokensDetails == nil && !writeReported {
		return nil
	}

	prompt := u.InputTokens
	if prompt == 0 && u.PromptTokens > 0 {
		prompt = u.PromptTokens
	}
	completion := u.OutputTokens
	if completion == 0 && u.CompletionTokens > 0 {
		completion = u.CompletionTokens
	}

	out := &OpenAIUsage{
		PromptTokens:     prompt,
		CompletionTokens: completion,
		// The figure was counted against the Responses envelope, so the
		// Chat-shaped prompt/completion split already includes the cache.
		PromptCacheIncluded: true,
	}

	cached := 0
	if u.InputTokensDetails != nil {
		// Explicitly present counter: preserve its value even when it is 0,
		// so an explicit cache-miss (cached_tokens: 0) is not confused with
		// an absent counter (nil) downstream.
		cached = u.InputTokensDetails.CachedTokens
	} else if u.PromptTokensDetails != nil {
		cached = u.PromptTokensDetails.CachedTokens
	} else if u.CachedTokens > 0 {
		cached = u.CachedTokens
	} else if u.CacheReadInputTokens > 0 {
		cached = u.CacheReadInputTokens
	}
	if u.InputTokensDetails != nil || u.PromptTokensDetails != nil || cached > 0 {
		out.CachedTokens = cached
		out.PromptTokensDetails = &PromptTokensDetails{CachedTokens: cached}
	}
	// The write can arrive nested under either details object, and a
	// Responses-native upstream is the shape most likely to nest it.
	if writeReported {
		out.CacheCreationInputTokens = writeCount
	}

	// Reasoning tokens are nested under output_tokens on the Responses wire but
	// billed apart from the visible output, so dropping them under-counts every
	// reasoning turn relayed from a Responses-native upstream.
	reasoning := 0
	if u.OutputTokensDetails != nil && u.OutputTokensDetails.ReasoningTokens > 0 {
		reasoning = u.OutputTokensDetails.ReasoningTokens
	} else if u.CompletionTokensDetails != nil && u.CompletionTokensDetails.ReasoningTokens > 0 {
		reasoning = u.CompletionTokensDetails.ReasoningTokens
	}
	if reasoning > 0 {
		out.CompletionTokensDetails = &CompletionTokensDetails{ReasoningTokens: reasoning}
	}
	return out
}
