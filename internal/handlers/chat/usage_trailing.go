package chat

import (
	json "encoding/json/v2"
	"strconv"
	"strings"

	"9router/proxy/internal/translator"
)

// Usage evidence records where each token counter came from, so a stored row
// distinguishes a provider-reported count from a gateway estimate. The
// protocol-required numeric placeholders stay numeric: evidence travels beside
// them, never in place of them.
type usageSource string

const (
	usageReported  usageSource = "reported"
	usageEstimated usageSource = "estimated"
	usageUnknown   usageSource = "unknown"
)

type usageFieldEvidence struct {
	Source usageSource `json:"source"`
	Method string      `json:"method,omitempty"`
}

// withDefaultSource fills the zero value so a hand-built evidence value always
// marshals a valid source.
func (f usageFieldEvidence) withDefaultSource() usageFieldEvidence {
	if f.Source == "" {
		f.Source = usageUnknown
	}
	return f
}

type usageEvidence struct {
	Input         usageFieldEvidence `json:"input"`
	Output        usageFieldEvidence `json:"output"`
	CacheRead     usageFieldEvidence `json:"cacheRead"`
	CacheCreation usageFieldEvidence `json:"cacheCreation"`
}

// usableTokenCounter reports whether v is a count a provider can have reported:
// a finite number that is zero or positive. A negative or non-finite value is
// not a count, so it must not be read as a reported zero.
func usableTokenCounter(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		if n < 0 {
			return 0, false
		}
		return n, true
	case int64:
		if n < 0 {
			return 0, false
		}
		return int(n), true
	case float64:
		if n < 0 || n != n {
			return 0, false
		}
		return int(n), true
	case string:
		if i, err := strconv.Atoi(strings.TrimSpace(n)); err == nil {
			return i, i >= 0
		}
		f, ferr := strconv.ParseFloat(strings.TrimSpace(n), 64)
		if ferr != nil || f < 0 || f != f {
			return 0, false
		}
		return int(f), true
	}
	return 0, false
}

// cacheEvidenceFor reports a cache counter as reported only when a positive value
// is actually present. An absent cache field arrives as a zero and must stay
// unknown, never reported through that zero.
func cacheEvidenceFor(values ...any) usageFieldEvidence {
	for _, v := range values {
		if n, ok := usableTokenCounter(v); ok && n > 0 {
			return usageFieldEvidence{Source: usageReported}
		}
	}
	return usageFieldEvidence{Source: usageUnknown}
}

func hasEstimatedUsageEvidence(v usageEvidence) bool {
	for _, field := range []usageFieldEvidence{v.Input, v.Output, v.CacheRead, v.CacheCreation} {
		if field.Source == usageEstimated {
			return true
		}
	}
	return false
}

// usageEvidenceJSON renders the evidence as comma-free JSON members, or "" when
// there is nothing to record. joinJSONTail adds the separators.
func usageEvidenceJSON(e usageEvidence) string {
	e.Input = e.Input.withDefaultSource()
	e.Output = e.Output.withDefaultSource()
	e.CacheRead = e.CacheRead.withDefaultSource()
	e.CacheCreation = e.CacheCreation.withDefaultSource()
	payload := struct {
		Evidence  usageEvidence `json:"usage_evidence"`
		Estimated bool          `json:"estimated,omitempty"`
	}{Evidence: e, Estimated: hasEstimatedUsageEvidence(e)}
	b, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	// Strip the enclosing braces: the members are appended to the tokens object.
	return strings.TrimSuffix(strings.TrimPrefix(string(b), "{"), "}")
}

// joinJSONTail renders comma-free JSON object fragments as a comma-prefixed
// tail for a stored tokens object, or "" when no fragment exists.
func joinJSONTail(parts ...string) string {
	var b strings.Builder
	for _, p := range parts {
		if p == "" {
			continue
		}
		b.WriteByte(',')
		b.WriteString(p)
	}
	return b.String()
}

// estimateUsageEvidence records where each stored counter came from. usagePresent
// distinguishes a real upstream receipt (a nonnil *OpenAIUsage) from the no-receipt
// path (nil usage, as the media handlers pass): only the no-receipt path fills a
// missing counter from the request body or response text, because a value-struct
// zero on a receipt is ambiguous and must never be overwritten or claimed reported.
// A counter that is present and positive is reported; an absent cache field is
// unknown, never reported through a zero.
func estimateUsageEvidence(usage *translator.OpenAIUsage, usagePresent bool, requestBody []byte, respContent string) usageEvidence {
	evidence := usageEvidence{
		Input:         usageFieldEvidence{Source: usageUnknown},
		Output:        usageFieldEvidence{Source: usageUnknown},
		CacheRead:     cacheEvidenceFor(usage.GetCachedTokens()),
		CacheCreation: cacheEvidenceFor(usage.CacheCreationInputTokens, usage.CacheCreation5mInputTokens, usage.CacheCreation1hInputTokens),
	}
	if !usagePresent {
		if len(requestBody) > 0 {
			usage.PromptTokens = CountValueChars(requestBody) / 4
			if usage.PromptTokens == 0 {
				usage.PromptTokens = 1
			}
			evidence.Input = usageFieldEvidence{Source: usageEstimated, Method: "body_estimate"}
		}
		if len(respContent) > 0 {
			usage.CompletionTokens = CountValueChars(respContent) / 4
			if usage.CompletionTokens == 0 {
				usage.CompletionTokens = 1
			}
			evidence.Output = usageFieldEvidence{Source: usageEstimated, Method: "response_estimate"}
		}
		return evidence
	}
	// A nonnil receipt is authoritative: a positive count is reported, and an
	// ambiguous zero is left untouched and unknown.
	if usage.PromptTokens > 0 {
		evidence.Input = usageFieldEvidence{Source: usageReported}
	}
	if usage.CompletionTokens > 0 {
		evidence.Output = usageFieldEvidence{Source: usageReported}
	}
	return evidence
}
