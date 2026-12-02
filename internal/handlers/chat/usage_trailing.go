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

var usageEvidenceFields = [...]string{"input", "output", "cacheRead", "cacheCreation"}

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

func tokenCounter(v any) (int, bool) {
	if n, ok := usableTokenCounter(v); ok {
		return n, true
	}
	if s, ok := v.(string); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && n >= 0 {
			return n, true
		}
	}
	return 0, false
}

// usageRecord reads a usage object out of a decoded JSON value.
func usageRecord(v any) map[string]any {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	return m
}

// readUsageEvidence returns the stored evidence, accepting both the JSON-safe
// `usage_evidence` key and its camelCase spelling. A malformed entry yields nil
// so the caller re-derives it from the counters.
func readUsageEvidence(v any) *usageEvidence {
	raw, ok := v.(string)
	if ok {
		var decoded any
		if json.Unmarshal([]byte(raw), &decoded) != nil {
			return nil
		}
		v = decoded
	}
	obj := usageRecord(v)
	if obj == nil {
		return nil
	}
	evidence := usageRecord(obj["usage_evidence"])
	if evidence == nil {
		evidence = usageRecord(obj["usageEvidence"])
	}
	if evidence == nil {
		evidence = obj
	}
	out := &usageEvidence{}
	for i, name := range usageEvidenceFields {
		entry := usageRecord(evidence[name])
		if entry == nil {
			return nil
		}
		source, ok := entry["source"].(string)
		if !ok {
			return nil
		}
		var field usageFieldEvidence
		switch usageSource(source) {
		case usageReported, usageEstimated, usageUnknown:
			field.Source = usageSource(source)
		default:
			return nil
		}
		if method, ok := entry["method"].(string); ok {
			field.Method = method
		}
		switch i {
		case 0:
			out.Input = field
		case 1:
			out.Output = field
		case 2:
			out.CacheRead = field
		case 3:
			out.CacheCreation = field
		}
	}
	return out
}

func evidenceFor(values ...any) usageFieldEvidence {
	for _, v := range values {
		if _, ok := usableTokenCounter(v); ok {
			return usageFieldEvidence{Source: usageReported}
		}
	}
	return usageFieldEvidence{Source: usageUnknown}
}

// deriveUsageEvidence classifies each counter from the usage object itself.
func deriveUsageEvidence(v any) usageEvidence {
	if existing := readUsageEvidence(v); existing != nil {
		return *existing
	}
	u := usageRecord(v)
	if u == nil {
		u = map[string]any{}
	}
	estimated := u["estimated"] == true
	input := evidenceFor(u["input"], u["prompt_tokens"], u["input_tokens"], u["promptTokenCount"])
	output := evidenceFor(u["output"], u["completion_tokens"], u["output_tokens"], u["candidatesTokenCount"])
	if estimated {
		if input.Source == usageReported {
			input = usageFieldEvidence{Source: usageEstimated, Method: "legacy_estimate"}
		}
		if output.Source == usageReported {
			output = usageFieldEvidence{Source: usageEstimated, Method: "legacy_estimate"}
		}
	}
	cacheRead, cacheCreation := cacheEvidence(u)
	return usageEvidence{Input: input, Output: output, CacheRead: cacheRead, CacheCreation: cacheCreation}
}

func cacheTiers(u map[string]any) map[string]any {
	if tiers := usageRecord(u["cache_creation"]); tiers != nil {
		return tiers
	}
	if details := usageRecord(u["prompt_tokens_details"]); details != nil {
		if tiers := usageRecord(details["cache_creation"]); tiers != nil {
			return tiers
		}
	}
	if details := usageRecord(u["input_tokens_details"]); details != nil {
		if tiers := usageRecord(details["cache_creation"]); tiers != nil {
			return tiers
		}
	}
	return nil
}

func completeCacheTiers(tiers map[string]any) bool {
	five, okFive := usableTokenCounter(tiers["ephemeral_5m_input_tokens"])
	hour, okHour := usableTokenCounter(tiers["ephemeral_1h_input_tokens"])
	return okFive && okHour && five+hour >= 0
}

func invalidCacheRead(u map[string]any) bool {
	if u["cache_evidence"] == "invalid" {
		return true
	}
	cached, okCached := usableTokenCounter(u["cachedContentTokenCount"])
	prompt, okPrompt := usableTokenCounter(u["promptTokenCount"])
	return okCached && okPrompt && cached > prompt
}

func cacheEvidence(u map[string]any) (usageFieldEvidence, usageFieldEvidence) {
	details := usageRecord(u["prompt_tokens_details"])
	inputDetails := usageRecord(u["input_tokens_details"])
	var cachedIn, cachedOut, creationIn, creationOut any
	if details != nil {
		cachedIn = details["cached_tokens"]
	}
	if inputDetails != nil {
		cachedOut = inputDetails["cached_tokens"]
	}
	if details != nil {
		creationIn = details["cache_creation_tokens"]
		if creationIn == nil {
			creationIn = details["cache_write_tokens"]
		}
	}
	if inputDetails != nil {
		creationOut = inputDetails["cache_creation_tokens"]
		if creationOut == nil {
			creationOut = inputDetails["cache_write_tokens"]
		}
	}
	cacheRead := evidenceFor(u["cacheRead"], u["cache_read_input_tokens"], u["cached_tokens"],
		u["cachedContentTokenCount"], cachedIn, cachedOut)
	if invalidCacheRead(u) {
		cacheRead = usageFieldEvidence{Source: usageUnknown}
	}
	cacheCreation := evidenceFor(u["cacheCreation"], u["cache_creation_input_tokens"], u["cache_write_tokens"],
		creationIn, creationOut)
	if cacheCreation.Source == usageUnknown && completeCacheTiers(cacheTiers(u)) {
		cacheCreation = usageFieldEvidence{Source: usageReported}
	}
	return cacheRead, cacheCreation
}

func hasEstimatedUsageEvidence(v usageEvidence) bool {
	for _, field := range []usageFieldEvidence{v.Input, v.Output, v.CacheRead, v.CacheCreation} {
		if field.Source == usageEstimated {
			return true
		}
	}
	return false
}

// mergeUsageEvidence keeps the prior evidence for a counter the incoming
// snapshot omitted, so a cumulative receipt that repeats only the output side
// does not erase a reported input count.
func mergeUsageEvidence(previous, incoming any) usageEvidence {
	before := deriveUsageEvidence(previous)
	next := deriveUsageEvidence(incoming)
	if next.CacheCreation.Source == usageUnknown {
		prevTiers, inTiers := cacheTiers(usageRecord(previous)), cacheTiers(usageRecord(incoming))
		merged := map[string]any{}
		for k, v := range prevTiers {
			merged[k] = v
		}
		for k, v := range inTiers {
			merged[k] = v
		}
		if completeCacheTiers(merged) {
			next.CacheCreation = usageFieldEvidence{Source: usageReported}
		}
	}
	if inObj := usageRecord(incoming); inObj != nil && inObj["cache_evidence"] == "invalid" {
		// An explicitly invalid snapshot must not inherit a reported cache read.
	} else if next.CacheRead.Source == usageUnknown {
		next.CacheRead = before.CacheRead
	}
	if next.Input.Source == usageUnknown {
		next.Input = before.Input
	}
	if next.Output.Source == usageUnknown {
		next.Output = before.Output
	}
	if next.CacheCreation.Source == usageUnknown {
		next.CacheCreation = before.CacheCreation
	}
	return next
}

// repairTrailingInput fills a missing prompt count on an output-only trailing
// receipt from the request-body estimate. The estimate is tagged as such and a
// reported total is never rewritten, because a reported total may include
// categories this estimate does not know about.
func repairTrailingInput(summary map[string]any, requestBody []byte) {
	completion, hasCompletion := tokenCounter(summary["completion_tokens"])
	if !hasCompletion || completion <= 0 {
		return
	}
	if _, hasPrompt := tokenCounter(summary["prompt_tokens"]); hasPrompt {
		// An explicit prompt count — including a reported zero — is never
		// replaced by an estimate.
		return
	}
	if _, hasInput := tokenCounter(summary["input_tokens"]); hasInput {
		return
	}
	estimated := CountValueChars(requestBody) / 4
	if estimated <= 0 {
		return
	}
	evidence := deriveUsageEvidence(summary)
	evidence.Input = usageFieldEvidence{Source: usageEstimated, Method: "body_estimate"}
	summary["usage_evidence"] = evidence
	summary["estimated"] = true
	summary["prompt_tokens"] = estimated
	if _, hasTotal := usableTokenCounter(summary["total_tokens"]); !hasTotal {
		summary["total_tokens"] = completion + estimated
	}
}

// resolveTrailingUsageSummary merges the last cumulative receipt onto the prior
// one without fabricating counters the provider omitted.
func resolveTrailingUsageSummary(summary, previous any, requestBody []byte) map[string]any {
	current := usageRecord(summary)
	if current == nil {
		return nil
	}
	repairTrailingInput(current, requestBody)
	prev := usageRecord(previous)
	if prev == nil {
		return current
	}
	merged := map[string]any{}
	for k, v := range prev {
		merged[k] = v
	}
	for k, v := range current {
		merged[k] = v
	}
	merged["usage_evidence"] = mergeUsageEvidence(previous, summary)
	// A total the summary reported may cover categories this merge does not
	// know about, so only a summary that omitted it is filled from the parts.
	if _, ok := usableTokenCounter(current["total_tokens"]); !ok {
		prompt, okPrompt := usableTokenCounter(merged["prompt_tokens"])
		completion, okCompletion := usableTokenCounter(merged["completion_tokens"])
		if okPrompt && okCompletion {
			merged["total_tokens"] = prompt + completion
		}
	}
	evidence, _ := merged["usage_evidence"].(usageEvidence)
	if hasEstimatedUsageEvidence(evidence) {
		merged["estimated"] = true
	} else {
		delete(merged, "estimated")
	}
	return merged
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
// response text and records which counters were estimated. A counter the
// upstream reported is never overwritten, and an explicit zero stays reported.
func estimateUsageEvidence(usage *translator.OpenAIUsage, requestBody []byte, respContent string) usageEvidence {
	evidence := usageEvidence{
		Input:         usageFieldEvidence{Source: usageUnknown},
		Output:        usageFieldEvidence{Source: usageUnknown},
		CacheRead:     evidenceFor(usage.GetCachedTokens()),
		CacheCreation: evidenceFor(usage.CacheCreationInputTokens, usage.CacheCreation5mInputTokens, usage.CacheCreation1hInputTokens),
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
