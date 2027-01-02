package chat

import (
	"bytes"
	json "encoding/json/v2"

	"9router/proxy/internal/guardrails"
)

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

func redactStoredDetailBytes(row []byte) ([]byte, bool) {
	// A row can contain both PII and a credential the PII pass does not
	// recognize. Keep scanning after the PII pass rewrites a value.
	redacted, piiChanged := redactStoredPIIRow(row)
	if piiChanged {
		row = redacted
	}
	if !guardrails.HasSecretShape(stripJSONMember(row, "apiKey")) {
		return row, piiChanged
	}
	var generic map[string]any
	if err := json.Unmarshal(row, &generic); err != nil {
		return row, piiChanged
	}
	mutated, _ := storedSecretEngine.ScanJSON(generic)
	compacted := compactOversizedImages(mutated)
	out, err := json.Marshal(compacted)
	if err != nil {
		return row, false
	}
	return out, true
}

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
