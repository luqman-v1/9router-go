package translator

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
)

// cacheWriteSources is every container shape a provider-reported cache-write
// count arrives in. Anthropic reports a flat `cache_creation_input_tokens`; the
// same count arrives nested under prompt/input token details once usage has
// been translated into OpenAI shape, and several gateways (OpenRouter, Devin
// Desktop, the codex-chatgpt-web bridge) spell it `cache_write_tokens`. Reading
// only the flat Anthropic key dropped the value on every OpenAI-shaped path, so
// the dashboard showed "Cache Write: N/A" for a model that reports a real count
// natively. Mirrors pickCacheCreationTokens() in OmniRoute
// open-sse/utils/pickCacheCreationTokens.ts (main 332e93b95).
type cacheWriteSources struct {
	flat        *int
	namedWrite  *int
	aliasWrite  *int
	nestedAlias bool
	inPrompt    *bool
}

// cacheWriteSource reads the write counters out of one usage record. A field
// that is absent stays nil: the distinction between "not reported" and
// "reported as zero" is what keeps the dashboard from showing a real zero as
// N/A, and the reverse. The raw reader sets presence separately, because the
// struct alone cannot tell an absent flat key from an explicit zero.
func cacheWriteSource(usage *OpenAIUsage) cacheWriteSources {
	if usage == nil {
		return cacheWriteSources{}
	}
	src := cacheWriteSources{}
	if usage.CacheCreationInputTokens != 0 {
		src.flat = new(usage.CacheCreationInputTokens)
	}
	if d := usage.PromptTokensDetails; d != nil {
		if d.CacheCreationTokens != 0 {
			src.namedWrite = new(d.CacheCreationTokens)
		}
		// Gateways built on new-api nest the flat key's spelling.
		if src.namedWrite == nil && d.CacheCreationInputTokens != 0 {
			src.namedWrite = new(d.CacheCreationInputTokens)
		}
		if src.aliasWrite == nil && d.CacheWriteTokens != 0 {
			src.aliasWrite = new(d.CacheWriteTokens)
			src.nestedAlias = true
		}
		if d.CacheCreationInPrompt != nil {
			src.inPrompt = d.CacheCreationInPrompt
		}
	}
	if d := usage.InputTokensDetails; d != nil {
		if src.namedWrite == nil && d.CacheCreationTokens != 0 {
			src.namedWrite = new(d.CacheCreationTokens)
		}
		if src.namedWrite == nil && d.CacheCreationInputTokens != 0 {
			src.namedWrite = new(d.CacheCreationInputTokens)
		}
		if src.inPrompt == nil && d.CacheCreationInPrompt != nil {
			src.inPrompt = d.CacheCreationInPrompt
		}
		if src.aliasWrite == nil && d.CacheWriteTokens != 0 {
			src.aliasWrite = new(d.CacheWriteTokens)
			src.nestedAlias = true
		}
	}
	// The top-level alias is the last resort, matching the upstream precedence.
	if src.aliasWrite == nil && usage.CacheWriteTokens != 0 {
		src.aliasWrite = new(usage.CacheWriteTokens)
	}
	return src
}

// cacheCreationTokens resolves the prompt cache-CREATION (write) count from any
// container shape, or nil when no provider reported one. An explicit zero is a
// reported value and resolves to 0, never to nil.
func cacheCreationTokens(usage *OpenAIUsage) *int {
	src := cacheWriteSource(usage)
	for _, candidate := range []*int{src.flat, src.namedWrite, src.aliasWrite} {
		if candidate != nil {
			return candidate
		}
	}
	return nil
}

// cacheCreationInPrompt reports whether the write is already counted inside the
// prompt total. Only the nested details carry that contract: a top-level
// `cache_write_tokens` alias has no verified inclusion semantics, so it stays
// unmarked rather than being assumed either way.
func cacheCreationInPrompt(usage *OpenAIUsage) *bool {
	src := cacheWriteSource(usage)
	if src.inPrompt != nil {
		return src.inPrompt
	}
	// A flat key or a named nested write states no contract of its own.
	if src.flat != nil || src.namedWrite != nil {
		return nil
	}
	// Only a nested alias is treated as having a known inclusive total per
	// issue #1729 and OmniRoute resolveCacheCreationInPrompt(). Caveat: if a
	// future gateway nests cache_write_tokens with an exclusive prompt total,
	// it must state cache_creation_in_prompt: false explicitly or the
	// Responses boundary fold will be skipped.
	if src.nestedAlias {
		return new(true)
	}
	return nil
}

// normalizeResponsesContextUsage folds a cache write back into the context size
// a Responses client reads, exactly once.
//
// Responses clients use input_tokens as the full context size. The internal
// Claude-to-Chat billing contract can exclude cache writes and mark that fact
// explicitly (`cache_creation_in_prompt: false`); the write is added back only
// at the Responses boundary. The result is marked inclusive so a second pass
// cannot add it twice. Mirrors normalizeResponsesContextUsage() in OmniRoute
// open-sse/utils/normalizeResponsesContextUsage.ts (main 332e93b95).
func normalizeResponsesContextUsage(usage *ResponsesUsage) *ResponsesUsage {
	if usage == nil || usage.InputTokensDetails == nil {
		return usage
	}
	details := usage.InputTokensDetails
	if details.CacheCreationInPrompt == nil || *details.CacheCreationInPrompt {
		return usage
	}
	creation := details.CacheCreationTokens
	if creation <= 0 || usage.InputTokens <= 0 {
		return usage
	}
	total := usage.TotalTokens
	if total <= 0 {
		total = usage.InputTokens + usage.OutputTokens
	}
	usage.InputTokens += creation
	usage.TotalTokens = total + creation
	usage.InputTokensDetails = &ResponsesInputDetails{
		CachedTokens:               details.CachedTokens,
		CacheCreationTokens:        creation,
		CacheCreationInPrompt:      new(true),
		CacheWriteTokens:           details.CacheWriteTokens,
		CacheCreation5mInputTokens: details.CacheCreation5mInputTokens,
		CacheCreation1hInputTokens: details.CacheCreation1hInputTokens,
	}
	return usage
}

// cacheWriteSourceJSON is the wire form cacheWriteSource reads. It exists so the
// resolver can be exercised against the exact persisted token payload without a
// second parser drifting from the struct tags.
type cacheWriteSourceJSON struct {
	CacheCreationInputTokens *int `json:"cache_creation_input_tokens"`
	CacheWriteTokens         *int `json:"cache_write_tokens"`
	PromptTokensDetails      *struct {
		CachedTokens             int   `json:"cached_tokens"`
		CacheCreationTokens      *int  `json:"cache_creation_tokens"`
		CacheCreationInputTokens *int  `json:"cache_creation_input_tokens"`
		CacheWriteTokens         *int  `json:"cache_write_tokens"`
		CacheCreationInPrompt    *bool `json:"cache_creation_in_prompt"`
	} `json:"prompt_tokens_details"`
	InputTokensDetails *struct {
		CachedTokens             int   `json:"cached_tokens"`
		CacheCreationTokens      *int  `json:"cache_creation_tokens"`
		CacheCreationInputTokens *int  `json:"cache_creation_input_tokens"`
		CacheWriteTokens         *int  `json:"cache_write_tokens"`
		CacheCreationInPrompt    *bool `json:"cache_creation_in_prompt"`
	} `json:"input_tokens_details"`
}

// cacheCreationTokensFromUsage resolves the cache-write count from a raw usage
// object using the same precedence as cacheCreationTokens. The bool separates
// "reported as zero" from "not reported".
func cacheCreationTokensFromUsage(raw jsontext.Value) (int, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return 0, false
	}
	var u cacheWriteSourceJSON
	if json.Unmarshal(raw, &u) != nil {
		return 0, false
	}
	usage := &OpenAIUsage{}
	reported := u.CacheCreationInputTokens != nil || u.CacheWriteTokens != nil
	if u.CacheCreationInputTokens != nil {
		usage.CacheCreationInputTokens = *u.CacheCreationInputTokens
	}
	if u.CacheWriteTokens != nil {
		usage.CacheWriteTokens = *u.CacheWriteTokens
	}
	if d := u.PromptTokensDetails; d != nil {
		reported = reported || d.CacheCreationTokens != nil || d.CacheCreationInputTokens != nil || d.CacheWriteTokens != nil
		usage.PromptTokensDetails = &PromptTokensDetails{
			CachedTokens:          d.CachedTokens,
			CacheCreationInPrompt: d.CacheCreationInPrompt,
		}
		if d.CacheCreationTokens != nil {
			usage.PromptTokensDetails.CacheCreationTokens = *d.CacheCreationTokens
		}
		if d.CacheCreationInputTokens != nil {
			usage.PromptTokensDetails.CacheCreationInputTokens = *d.CacheCreationInputTokens
		}
		if d.CacheWriteTokens != nil {
			usage.PromptTokensDetails.CacheWriteTokens = *d.CacheWriteTokens
		}
	}
	if d := u.InputTokensDetails; d != nil {
		reported = reported || d.CacheCreationTokens != nil || d.CacheCreationInputTokens != nil || d.CacheWriteTokens != nil
		usage.InputTokensDetails = &InputTokensDetails{
			CachedTokens:          d.CachedTokens,
			CacheCreationInPrompt: d.CacheCreationInPrompt,
		}
		if d.CacheCreationTokens != nil {
			usage.InputTokensDetails.CacheCreationTokens = *d.CacheCreationTokens
		}
		if d.CacheCreationInputTokens != nil {
			usage.InputTokensDetails.CacheCreationInputTokens = *d.CacheCreationInputTokens
		}
		if d.CacheWriteTokens != nil {
			usage.InputTokensDetails.CacheWriteTokens = *d.CacheWriteTokens
		}
	}
	if n := cacheCreationTokens(usage); n != nil {
		return *n, true
	}
	// An explicit zero in any container is a reported count; the struct alone
	// cannot tell it from an absent key.
	if reported {
		return 0, true
	}
	return 0, false
}
