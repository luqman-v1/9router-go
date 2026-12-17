package chat

import (
	"bytes"
	json "encoding/json/v2"

	"9router/proxy/internal/guardrails"
)

// requestDetailRow is the stored request-detail row. The top level is typed so
// the success path marshals it without building a 20-key map[string]any, cloning
// that map for the secret gate and marshaling it twice: the measured rig put
// that construction plus the two marshals at ~29MB of the request path (the
// mapassign and bytes.Clone sites, 15% of everything the request allocated).
//
// The key set is exactly the one the map carried — including the keys whose
// values are usually empty — so the stored row is unchanged apart from field
// order, which the dashboard does not depend on. The two dynamic values keep
// their shapes: tokens' optional keys and the message list are built the same
// way they always were, so a later edit that adds a token count or changes the
// message shape does not have to touch this struct.
type requestDetailRow struct {
	ID             string `json:"id"`
	Provider       string `json:"provider"`
	Model          string `json:"model"`
	RequestedModel string `json:"requestedModel"`
	ConnectionID   string `json:"connectionId"`
	ConnName       string `json:"connName"`
	ConnEmail      string `json:"connEmail"`
	Account        string `json:"account"`
	// APIKey is the masked connection key. It is a fixed literal-free field, so
	// the secret gate can splice it out of the bytes it reads.
	APIKey      string                `json:"apiKey"`
	Combo       string                `json:"combo"`
	Protocol    string                `json:"protocol"`
	CacheSource string                `json:"cacheSource"`
	Status      string                `json:"status"`
	Timestamp   string                `json:"timestamp"`
	StartedAt   string                `json:"startedAt"`
	EndedAt     string                `json:"endedAt"`
	Latency     requestDetailLatency  `json:"latency"`
	Tokens      requestDetailTokens   `json:"tokens"`
	Cost        float64               `json:"cost"`
	Request     requestDetailMessages `json:"request"`
	Response    requestDetailResponse `json:"response"`
	Anomalies   any                   `json:"anomalies,omitempty"`
	Attempts    any                   `json:"attempts,omitempty"`
	// Decision carries the request's recorded routing factors (issue #2709).
	// Recorded once at dispatch/log time; the explain endpoint replays them
	// verbatim and must never recompute them.
	Decision any `json:"routeDecision,omitempty"`
}

// requestDetailLatency is the row's latency object: two keys, always present.
type requestDetailLatency struct {
	Ttft  int64 `json:"ttft"`
	Total int64 `json:"total"`
}

// requestDetailTokens is the row's tokens object. The five base keys are always
// present, at zero included, exactly as the map literal emitted them; the rest
// are present only when the upstream or the compressor reported them, which is
// what the map's conditional inserts gave.
//
// NOTE: json/v2's omitempty does NOT drop a zero int — it keeps the member,
// unlike encoding/json v1 — so an optional numeric key must carry omitzero. A
// struct here replaced a 5-to-11-entry map that was built and marshaled on every
// logged request: 768 B/op and 11 allocs for the pair against 576 B/op and 3
// allocs for the structs.
type requestDetailTokens struct {
	PromptTokens          int `json:"prompt_tokens"`
	CompletionTokens      int `json:"completion_tokens"`
	CachedTokens          int `json:"cached_tokens"`
	CacheCreationInTokens int `json:"cache_creation_input_tokens"`
	ReasoningTokens       int `json:"reasoning_tokens"`
	CacheCreation5mIn     int `json:"cache_creation_5m_input_tokens,omitzero"`
	CacheCreation1hIn     int `json:"cache_creation_1h_input_tokens,omitzero"`
	OriginalInputTokens   int `json:"original_input_tokens,omitzero"`
	CompressedInputTokens int `json:"compressed_input_tokens,omitzero"`
	SavedTokens           int `json:"saved_tokens,omitzero"`
	SavedPercent          int `json:"saved_percent,omitzero"`
}

type requestDetailMessages struct {
	Messages []loggedMessage `json:"messages"`
}

// loggedMessage is one entry of the row's logged messages. The map[string]string
// it replaced allocated a map per message — 7200 B/op and 61 allocs for a
// twenty-message request, against 1344 B/op and 21 allocs for the struct — and
// marshals to the same object either way.
type loggedMessage struct {
	Role      string `json:"role"`
	Content   string `json:"content"`
	ToolCalls string `json:"tool_calls,omitempty"`
}

type requestDetailResponse struct {
	// Content is a string, or the image reference object an oversized inline
	// image compacts to — the same value the map-based row stored either way.
	Content any `json:"content"`
}

// redactStoredDetailBytes runs the stored-secret gate over a marshaled detail
// row and returns the rewritten bytes when a credential is found.
//
// The gate scans wire bytes, and the row carries two of its own false
// positives: the masked apiKey value starts with sk-, and the field NAME
// "apiKey" contains the gate's pikey literal. So the member is removed from the
// copy the gate reads, exactly as the map-based path used to omit the key — a
// masked key cannot hold an unmasked secret, and without the removal every
// logged row pays the whole detector walk. A value that needed JSON escaping
// makes the splice decline, which costs the walk and never a leak: the walk
// masks a real credential either way.
func redactStoredDetailBytes(row []byte) ([]byte, bool) {
	if redacted, changed := redactStoredPIIRow(row); changed {
		return redacted, true
	}
	if !guardrails.HasSecretShape(stripJSONMember(row, "apiKey")) {
		return row, false
	}
	var generic map[string]any
	if err := json.Unmarshal(row, &generic); err != nil {
		return row, false
	}
	mutated, _ := storedSecretEngine.ScanJSON(generic)
	compacted := compactOversizedImages(mutated)
	out, err := json.Marshal(compacted)
	if err != nil {
		return row, false
	}
	return out, true
}

// stripJSONMember removes one object member whose value is a plain JSON string,
// so a later scan of the bytes sees neither the member's key nor its value. It
// returns the input unchanged for every other shape, which makes the scan that
// follows an over-approximation — the safe direction: a miss costs the walk.
func stripJSONMember(b []byte, key string) []byte {
	needle := []byte(`"` + key + `":`)
	i := bytes.Index(b, needle)
	if i < 0 {
		return b
	}
	j := i + len(needle)
	if j >= len(b) || b[j] != '"' {
		return b
	}
	// The value must hold no escape: a backslash would make the first quote we
	// find the wrong one, and a mangled object is worse than no splice.
	for k := j + 1; k < len(b); k++ {
		switch b[k] {
		case '\\':
			return b
		case '"':
			end := k + 1
			// Swallow one adjacent comma so the object stays valid, whichever
			// side of the member it sits on.
			if end < len(b) && b[end] == ',' {
				end++
			} else if i > 0 && b[i-1] == ',' {
				i--
			}
			out := make([]byte, 0, len(b)-(end-i))
			out = append(out, b[:i]...)
			return append(out, b[end:]...)
		}
	}
	return b
}
