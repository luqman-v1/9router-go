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

// estimateUsageEvidence fills a zero token counter from the request body or the
// response text (the legacy numeric behavior, unchanged so cost, TPM, daily
// aggregates and the stored numeric values are identical to base) and records
// where each counter came from. A counter it filled is tagged estimated; a
// positive counter the upstream reported is reported; a zero it did not fill is
// unknown, because a typed zero cannot be distinguished from an omitted field.
// An absent cache field (a zero) is unknown, never reported through that zero.
func estimateUsageEvidence(usage *translator.OpenAIUsage, requestBody []byte, respContent string) usageEvidence {
	evidence := usageEvidence{
		Input:         usageFieldEvidence{Source: usageUnknown},
		Output:        usageFieldEvidence{Source: usageUnknown},
		CacheRead:     cacheEvidenceFor(usage.GetCachedTokens()),
		CacheCreation: cacheEvidenceFor(usage.CacheCreationInputTokens, usage.CacheCreation5mInputTokens, usage.CacheCreation1hInputTokens),
	}
	if usage.PromptTokens == 0 && len(requestBody) > 0 {
		usage.PromptTokens = CountValueChars(requestBody) / 4
		if usage.PromptTokens == 0 {
			usage.PromptTokens = 1
		}
		evidence.Input = usageFieldEvidence{Source: usageEstimated, Method: "body_estimate"}
	}
	if usage.CompletionTokens == 0 && len(respContent) > 0 {
		usage.CompletionTokens = CountValueChars(respContent) / 4
		if usage.CompletionTokens == 0 {
			usage.CompletionTokens = 1
		}
		evidence.Output = usageFieldEvidence{Source: usageEstimated, Method: "response_estimate"}
	}
	if usage.PromptTokens > 0 && evidence.Input.Source != usageEstimated {
		evidence.Input = usageFieldEvidence{Source: usageReported}
	}
	if usage.CompletionTokens > 0 && evidence.Output.Source != usageEstimated {
		evidence.Output = usageFieldEvidence{Source: usageReported}
	}
	return evidence
}

// deriveUsageEvidence records where every token counter came from, and fills the
// ones the provider left at zero from the request body or the response text.
//
// The distinction it exists for: a provider-reported count and a gateway guess
// are different numbers, and an operator reading the usage page must be able to
// tell them apart. A counter this fills is tagged estimated. A counter the
// upstream reported — including an explicit zero, which is a reported number and
// not an omission — keeps its reported source and is never overwritten.
//
// The numeric values are unchanged from the legacy behaviour, so cost, TPM, the
// daily aggregate and every stored number stay identical; only the evidence is
// new.
func deriveUsageEvidence(usage *translator.OpenAIUsage, requestBody []byte, respContent string) usageEvidence {
	evidence := estimateUsageEvidence(usage, requestBody, respContent)
	// An explicitly reported zero is a reported number. estimateUsageEvidence
	// leaves it at zero and tags it unknown, because a typed zero and an omitted
	// field are indistinguishable there; a caller that knows the field was
	// present upgrades it. Nothing here may turn a reported zero into an
	// estimate — hasEstimatedUsageEvidence and the stored row both read it.
	return evidence
}

// repairTrailingInput fills a usage's missing input count from the request-body
// estimate, and reports whether it did.
//
// This is the repair the issue permits: a trailing receipt that carries only an
// output count has no input to merge, and the gateway may supply one from the
// body it already has. It deliberately fills nothing else — a reported output
// count is never rewritten, and with no body to estimate from it leaves the row
// alone rather than inventing a number.
//
// The caller is responsible for what it does with the total afterwards: a total
// computed from a repaired input is derived, not reported, and resolveTrailingUsageSummary
// is what keeps a provider's own total from being overwritten by it.
func repairTrailingInput(usage *translator.OpenAIUsage, requestBody []byte) bool {
	if usage == nil || usage.PromptTokens != 0 || len(requestBody) == 0 {
		return false
	}
	estimate := CountValueChars(requestBody) / 4
	if estimate <= 0 {
		return false
	}
	usage.PromptTokens = estimate
	return true
}

// resolveTrailingUsageSummary merges the last cumulative receipt into the usage
// accumulated so far, and returns nil when the receipt carries no usable
// counter — a receipt that is not a usage summary at all must not fabricate one.
//
// Two rules, both from the issue:
//
//  1. An output-only receipt keeps the prior reported input count. A trailing
//     receipt that reports only completion_tokens is not reporting a new input
//     count; taking its absent zero as a real zero would erase the input the
//     provider reported earlier in the same turn.
//  2. A reported total_tokens is never rewritten. The gateway's own
//     prompt+completion does not know about categories a provider's total may
//     include, so deriving one over a reported total silently lowers a number
//     the provider stated.
//
// Counters the receipt omits are not fabricated: the prior value carries.
func resolveTrailingUsageSummary(receipt map[string]any, prior *translator.OpenAIUsage) *translator.OpenAIUsage {
	out := &translator.OpenAIUsage{}
	if prior != nil {
		*out = *prior
	}
	if n, ok := usableTokenCounter(receipt["prompt_tokens"]); ok {
		out.PromptTokens = n
	}
	if n, ok := usableTokenCounter(receipt["completion_tokens"]); ok {
		out.CompletionTokens = n
	}
	// Nothing usable: a receipt that is not a usage summary must not produce one.
	if out.PromptTokens == 0 && out.CompletionTokens == 0 {
		return nil
	}
	return out
}

// reportedTotalFrom reads a receipt's own total_tokens. It is kept apart from
// resolveTrailingUsageSummary because translator.OpenAIUsage has no total field:
// the gateway computes its total from prompt+completion, so a provider's stated
// total cannot be stored there and must be read where it is needed.
//
// A receipt that omits the total reports none, which is what the caller needs to
// know before it derives one.
func reportedTotalFrom(receipt map[string]any) (int, bool) {
	return usableTokenCounter(receipt["total_tokens"])
}
