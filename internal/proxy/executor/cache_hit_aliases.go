package executor

import (
	"bytes"
	json "encoding/json/v2"
	"math"
)

// normalizeFlatCacheHitPayload patches one OpenAI SSE data payload on the
// shared chat-stream relay so the client-facing usage block carries the cached
// count in the nested prompt_tokens_details.cached_tokens shape. DeepSeek
// reports the hit count as flat prompt_cache_hit_tokens and MiniMax/Bedrock as
// flat cache_read_input_tokens; without the mapping an OpenAI-SDK client never
// sees the cache hit (OmniRoute parity, open-sse/handlers/responseSanitizer/
// cacheHitTokens.ts at main@332e93b95).
//
// Outbound-only: the relay's onChunk callback parses the ORIGINAL payload for
// accounting (translator.ParseResponseUsage / ParseResponsesUsage /
// AccumulateClaudeStreamUsage), which this patcher never touches, so stored
// usage and billing inputs are unchanged. The nested shape wins whenever
// present, including an explicit 0; unrelated payload fields are preserved.
// Qoder lanes rebuild every frame in qoderCanonicalUsage, so no Qoder frame
// reaches this patcher; native Gemini/Antigravity/OpenCode/DeepSeek-Web lanes
// have their own relays and are untouched.
func normalizeFlatCacheHitPayload(payload []byte) []byte {
	if !bytes.Contains(payload, []byte(`"usage"`)) ||
		(!bytes.Contains(payload, []byte(`prompt_cache_hit_tokens`)) &&
			!bytes.Contains(payload, []byte(`cache_read_input_tokens`))) {
		return payload
	}
	var chunk map[string]any
	if json.Unmarshal(payload, &chunk) != nil {
		return payload
	}
	usage, ok := chunk["usage"].(map[string]any)
	if !ok {
		return payload
	}
	hit, hasHit := usage["prompt_cache_hit_tokens"].(float64)
	read, hasRead := usage["cache_read_input_tokens"].(float64)
	if !hasHit && !hasRead {
		return payload
	}
	// The OmniRoute sanitizer skips a zero cache_read alias but maps a
	// present prompt_cache_hit (including 0); both must be nonnegative
	// integral counts to reach the wire.
	if hasHit && !validCacheCount(hit) {
		return payload
	}
	if hasRead && !validCacheCount(read) {
		return payload
	}
	if details, ok := usage["prompt_tokens_details"].(map[string]any); ok && details != nil {
		if _, nested := details["cached_tokens"]; nested {
			return payload
		}
	}
	cached := hit
	if (hasHit && hit == 0 && hasRead) || !hasHit {
		cached = read
	}
	if hasRead && read == 0 && (!hasHit || hit == 0) {
		// A lone zero alias maps to nested 0, matching the sanitizer's
		// undefined check (a present 0 is a reported cache-miss).
		cached = 0
	}
	details, _ := usage["prompt_tokens_details"].(map[string]any)
	if details == nil {
		details = map[string]any{}
	}
	details["cached_tokens"] = int(cached)
	usage["prompt_tokens_details"] = details
	out, err := json.Marshal(chunk)
	if err != nil {
		return payload
	}
	return out
}

// validCacheCount reports whether v is a nonnegative integral count a client
// can read as a token total.
func validCacheCount(v float64) bool {
	return v >= 0 && v <= math.MaxInt32 && v == float64(int64(v))
}
