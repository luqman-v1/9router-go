package executor

import (
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"math"
	"strconv"
)

// normalizeFlatCacheHitPayload patches one OpenAI Chat SSE data payload so the
// client-facing usage block carries the cached count in the nested
// prompt_tokens_details.cached_tokens shape. DeepSeek reports the hit count as
// flat prompt_cache_hit_tokens and MiniMax/Bedrock as flat
// cache_read_input_tokens; without the mapping an OpenAI-SDK client never sees
// the cache hit. Prior art: OmniRoute open-sse/handlers/responseSanitizer/
// cacheHitTokens.ts at main@332e93b95 (not a decolua parity claim — decolua
// master has no non-Qoder outbound flat-alias mapping).
//
// Chat-only: the caller adds this patcher only when
// translator.ClientFormatFrom(ctx) is ClientFormatChat, so a native Responses
// relay (passthroughResponses, Translate=false) is never re-encoded.
//
// Outbound-only: the relay's onChunk callback parses the ORIGINAL read for
// accounting (translator.ParseResponseUsage / ParseResponsesUsage /
// AccumulateClaudeStreamUsage), which this patcher never touches, so stored
// usage and billing inputs are unchanged. An explicit nested cached_tokens
// (including 0) wins; unrelated fields keep their raw JSON bytes (no float64
// re-encoding); counts must be nonnegative integers.
//
// Qoder lanes rebuild every frame in qoderCanonicalUsage, so no Qoder frame
// reaches this patcher; native Gemini/Antigravity/OpenCode/DeepSeek-Web lanes
// have their own relays and are untouched.
func normalizeFlatCacheHitPayload(payload []byte) []byte {
	if !bytes.Contains(payload, []byte(`"usage"`)) ||
		(!bytes.Contains(payload, []byte(`prompt_cache_hit_tokens`)) &&
			!bytes.Contains(payload, []byte(`cache_read_input_tokens`))) {
		return payload
	}
	var chunk map[string]jsontext.Value
	if json.Unmarshal(payload, &chunk) != nil {
		return payload
	}
	rawUsage, ok := chunk["usage"]
	if !ok {
		return payload
	}
	var usage map[string]jsontext.Value
	if json.Unmarshal(rawUsage, &usage) != nil {
		return payload
	}
	rawHit, hasHit := usage["prompt_cache_hit_tokens"]
	rawRead, hasRead := usage["cache_read_input_tokens"]
	if !hasHit && !hasRead {
		return payload
	}
	hit, hitOK := rawCacheCount(rawHit, hasHit)
	read, readOK := rawCacheCount(rawRead, hasRead)
	if (hasHit && !hitOK) || (hasRead && !readOK) {
		return payload
	}
	// Pinned sanitizer precedence (cacheHitTokens.ts): a truthy
	// prompt_cache_hit wins; a nonzero cache_read is consulted only when
	// the hit is falsy; a lone zero cache_read adds no nested count.
	cached, ok := pickCacheHit(hit, hasHit, read, hasRead)
	if !ok {
		return payload
	}
	// Decode prompt_tokens_details once. An existing value that is not a
	// JSON object (null, string, number, ...) or is malformed is left
	// untouched, matching the sanitizer's toRecord() guard.
	var details map[string]jsontext.Value
	if rawDetails, exists := usage["prompt_tokens_details"]; exists {
		if json.Unmarshal(rawDetails, &details) != nil || details == nil {
			return payload
		}
		if _, nested := details["cached_tokens"]; nested {
			return payload
		}
	}
	if details == nil {
		details = map[string]jsontext.Value{}
	}
	nested, err := json.Marshal(cached)
	if err != nil {
		return payload
	}
	details["cached_tokens"] = nested
	usage["prompt_tokens_details"], err = json.Marshal(details)
	if err != nil {
		return payload
	}
	chunk["usage"], err = json.Marshal(usage)
	if err != nil {
		return payload
	}
	out, err := json.Marshal(chunk)
	if err != nil {
		return payload
	}
	return out
}

// rawCacheCount decodes one raw alias field. The bool is false when the field
// is absent or is not a nonnegative integral count.
func rawCacheCount(raw jsontext.Value, present bool) (int, bool) {
	if !present {
		return 0, false
	}
	s := string(bytes.TrimSpace(raw))
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 || n > math.MaxInt32 {
		return 0, false
	}
	return int(n), true
}

// pickCacheHit applies the pinned alias precedence.
func pickCacheHit(hit int, hasHit bool, read int, hasRead bool) (int, bool) {
	if hasHit && hit != 0 {
		return hit, true
	}
	if hasRead && read != 0 {
		return read, true
	}
	if hasHit {
		// A present prompt_cache_hit is a value even when 0.
		return hit, true
	}
	return 0, false
}
