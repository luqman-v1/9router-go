package pricing

import "strings"

// LongContextPricing is the per-million-token rate for a model prompt longer
// than Threshold tokens. It mirrors upstream's per-tier `cost` entry; all
// fields are $/1M and use the same zero-rate fallbacks as ModelPricing.
type LongContextPricing struct {
	Threshold          int
	InputPer1M         float64
	OutputPer1M        float64
	CachedPer1M        float64
	ReasoningPer1M     float64
	CacheCreationPer1M float64
}

// ModelPricing holds the per-million-token rates for a model, in $/1M.
type ModelPricing struct {
	InputPer1M         float64
	OutputPer1M        float64
	CachedPer1M        float64
	ReasoningPer1M     float64
	CacheCreationPer1M float64
	// LongContext is the tier above LongContextPricing.Threshold. nil means
	// the model has no long-context tier.
	LongContext *LongContextPricing
}

// TokenCounts is what the cost formula reads. PromptTokens is cache-INCLUSIVE:
// cached and cache-creation are subsets of it, so they are subtracted before the
// input rate applies and then charged at their own, cheaper, rate.
type TokenCounts struct {
	PromptTokens        int
	CompletionTokens    int
	CachedTokens        int
	CacheCreationTokens int
	// CacheCreation1hTokens is the share of CacheCreationTokens written with
	// the 1-hour ttl, which costs 2x input instead of the 1.25x the 5-minute
	// window pays. It is a subset of the total, never an addition: a caller
	// that does not know the split leaves it at zero and the whole write is
	// billed at the 5-minute rate.
	CacheCreation1hTokens int
	ReasoningTokens       int
}

// freeModelNamespaces are model-id prefixes billed at zero. The namespace is
// checked before the canonical table, because the vendor-prefix strip in
// GetPricingForModel would otherwise turn "cline-free/deepseek-v4.1-flash" into
// a priced "deepseek-v4.1-flash". Upstream: FREE_MODEL_NAMESPACES in
// open-sse/providers/pricing.js (v0.5.91).
var (
	freeModelNamespaces = []string{"cline-free/"}
	// KnownFreeModels holds model IDs billed at zero that lack a standard
	// -free suffix. Canonical list shared with suggested-models filtering.
	//
	// This list answers "what does it cost", not "which gate serves it". The
	// lane decision lives in providers.openCodeFreeTierModels, and an id can sit
	// in one list without the other: big-pickle is billed at zero here and still
	// routed on the keyed paid lane (#410). That divergence is deliberate and
	// recorded in internal/providers/model_formats_pricing_divergence_test.go,
	// which fails when a new id starts disagreeing silently.
	KnownFreeModels = []string{"big-pickle"}
)

// zeroPricing is what a free-namespace model costs.
var zeroPricing = ModelPricing{}

// IsFreeModel reports whether a model id sits in a namespace or is a known model billed at zero.
func IsFreeModel(model string) bool {
	lower := strings.ToLower(model)
	for _, ns := range freeModelNamespaces {
		if strings.HasPrefix(lower, ns) {
			return true
		}
	}
	for _, id := range KnownFreeModels {
		if lower == id {
			return true
		}
	}
	return false
}

// CatalogPricingLookup is installed by internal/providers to expose the
// models.dev-synced list prices without an import cycle (providers already
// imports this package). It is nil in unit tests that do not boot providers.
var CatalogPricingLookup func(provider, model string) (ModelPricing, bool)

// GetPricingForModel resolves the rates for a model, mirroring upstream's
// four-step chain (open-sse/providers/pricing.js getPricingForModel):
//
//  1. the provider's own table, so a gateway can price a model differently
//  2. a free namespace, which must not fall through to a paid rate
//  3. the canonical table, tried with and without the vendor prefix stripped
//  4. the ordered pattern table
//
// It reports false when nothing prices the model. Upstream records a cost of 0
// in that case rather than inventing a rate, and so does CalculateCost.
// GetPricingForModel resolves the rates for a model, mirroring upstream's
// chain: an operator price first (LookupUserPricing), then the exact id, then
// the same resolution on a suffix-stripped base so a catalog-only variant
// ([1m], -review) still prices the model it is derived from.
func GetPricingForModel(provider, model string) (ModelPricing, bool) {
	if model == "" {
		return ModelPricing{}, false
	}
	if p, ok := resolvePricingExact(provider, model); ok {
		return p, true
	}
	stripped := stripPricingSuffix(provider, model)
	if stripped != model && stripped != "" {
		if p, ok := resolvePricingExact(provider, stripped); ok {
			return p, true
		}
	}
	return ModelPricing{}, false
}

// resolvePricingExact reports the rates a model id maps to with no suffix
// substitution. The operator's price layer wins over every other source, the
// synced catalog included (OmniRoute catalogUserPricing.ts: source `user`
// beats models.dev / LiteLLM / defaults, and GET /v1/models reports it). Then
// the provider table, the synced catalog, the free namespace, the canonical
// table, and the pattern table, in that order.
func resolvePricingExact(provider, model string) (ModelPricing, bool) {
	// The operator's price layer wins over every other source, the synced
	// catalog included (OmniRoute catalogUserPricing.ts: source `user`
	// beats models.dev / LiteLLM / defaults, and GET /v1/models reports it).
	if p, ok := LookupUserPricing(provider, model); ok {
		return p, true
	}
	if byModel, ok := providerPricing[strings.ToLower(provider)]; ok {
		if p, ok := byModel[model]; ok {
			return p, true
		}
	}

	if CatalogPricingLookup != nil {
		if p, ok := CatalogPricingLookup(provider, model); ok {
			return p, true
		}
	}

	if IsFreeModel(model) {
		return zeroPricing, true
	}

	base := model
	if idx := strings.LastIndex(base, "/"); idx != -1 {
		base = base[idx+1:]
	}
	if p, ok := modelPricing[base]; ok {
		return p, true
	}
	if p, ok := modelPricing[model]; ok {
		return p, true
	}

	for _, row := range patternPricing {
		if matchPricingPattern(row.pattern, base) || matchPricingPattern(row.pattern, model) {
			return row.pricing, true
		}
	}
	return ModelPricing{}, false
}

// stripPricingSuffix removes a catalog-only suffix from a model id so the
// static table can price the underlying model. Upstream's getPricingForModel
// tries the id as given and then its base, so a price that exists for the base
// must also apply to the variant the client sent.
//
//   - a trailing "[1m]" is the long-context variant and is always dropped
//     before the lookup (case-insensitive, surrounding whitespace trimmed)
//   - on the codex/cx provider a trailing "-review" is dropped, but not from
//     "codex-auto-review" (the CLI's own virtual model, not derived from a
//     base) and not from any id containing "/" (the vendor names a different
//     provider's review lane)
//   - "-free"/":free"/"cline-free/" are never stripped: they are the free
//     namespace and must not inherit a paid rate
//
// The result is the id to try next; it equals the input when nothing was
// stripped.
func stripPricingSuffix(provider, model string) string {
	trimmed := strings.TrimSpace(model)
	// "[1m]" is the long-context variant; strip it case-insensitively and
	// re-strip after "-review" so "gpt-6-sol[1m]-review" prices as gpt-6-sol.
	stripExt := func(id string) string {
		if len(id) >= 4 && strings.EqualFold(id[len(id)-4:], "[1m]") {
			return strings.TrimSpace(id[:len(id)-4])
		}
		return id
	}
	base := stripExt(trimmed)
	if !strings.EqualFold(provider, "codex") && !strings.EqualFold(provider, "cx") {
		return base
	}
	if strings.Contains(base, "/") || base == "codex-auto-review" {
		return base
	}
	base = strings.TrimSuffix(base, "-review")
	return stripExt(base)
}

// matchPricingPattern mirrors upstream matchPattern: `*` stands for any run of
// characters including `/`, the whole string must match, and the comparison is
// case-insensitive.
// matchPricingPattern reports whether a model id matches a pricing pattern with
// '*' wildcards.
//
// It walks the pattern's segments in place. This runs twice per request on the
// pricing path (streaming and recorded usage), and the strings.Split version
// used to allocate a slice plus a lowered copy of every segment on each call:
// ~4MB of the request path in the measured rig.
func matchPricingPattern(pattern, model string) bool {
	star := strings.IndexByte(pattern, '*')
	if star < 0 {
		return strings.EqualFold(pattern, model)
	}
	if star > 0 {
		if len(model) < star || !strings.EqualFold(model[:star], pattern[:star]) {
			return false
		}
		model = model[star:]
	}
	// Everything after the first star: either more segments, or the trailing
	// one, which is a suffix.
	seg := pattern[star:]
	for {
		next := strings.IndexByte(seg[1:], '*')
		if next < 0 {
			break
		}
		frag := seg[1 : next+1]
		if frag == "" {
			// An empty middle segment matches at the front, exactly where the
			// split version's Index("", rest) found it.
			seg = seg[next+1:]
			continue
		}
		idx := indexFold(model, frag)
		if idx < 0 {
			return false
		}
		model = model[idx+len(frag):]
		seg = seg[next+1:]
	}
	last := seg[1:]
	return len(model) >= len(last) && strings.EqualFold(model[len(model)-len(last):], last)
}

// indexFold finds the first case-insensitive occurrence of substr in s without
// allocating, where strings.Index(strings.ToLower(s), strings.ToLower(substr))
// would build two lowered copies. Patterns and model ids are short ASCII in
// practice, so the quadratic scan never leaves the first few bytes.
func indexFold(s, substr string) int {
	n := len(substr)
	if n == 0 {
		return 0
	}
	for i := 0; i+n <= len(s); i++ {
		if strings.EqualFold(s[i:i+n], substr) {
			return i
		}
	}
	return -1
}

// CalculateCost is the Go port of upstream calculateCostFromTokens. prompt_tokens
// is cache-inclusive, so cached and cache-creation are taken out of it before the
// input rate applies and then charged separately; a rate left at zero in the
// table falls back the way upstream does (cached → input, reasoning → output,
// cache_creation → input).
//
// A model with a long-context tier bills a prompt longer than its threshold
// at the tier's rates instead; see longContextPricing.
// longContextPricing returns the tier that prices a prompt of tokens.PromptTokens,
// or nil when the model has no long-context tier or the prompt is at or below
// its threshold. The threshold is exclusive: exactly at it stays on the standard
// rate. A partial tier fills its missing rates from the standard ones the way
// upstream's `{ ...pricing, ...longContext }` merge does.
func longContextPricing(tokens TokenCounts, p ModelPricing) ModelPricing {
	lc := p.LongContext
	if lc == nil || lc.Threshold <= 0 || tokens.PromptTokens <= lc.Threshold {
		return p
	}
	merged := p
	merged.InputPer1M = lc.InputPer1M
	merged.OutputPer1M = lc.OutputPer1M
	if lc.CachedPer1M != 0 {
		merged.CachedPer1M = lc.CachedPer1M
	} else if p.CachedPer1M > 0 {
		merged.CachedPer1M = p.CachedPer1M
	}
	if lc.ReasoningPer1M != 0 {
		merged.ReasoningPer1M = lc.ReasoningPer1M
	} else if p.ReasoningPer1M > 0 {
		merged.ReasoningPer1M = p.ReasoningPer1M
	}
	if lc.CacheCreationPer1M != 0 {
		merged.CacheCreationPer1M = lc.CacheCreationPer1M
	} else if p.CacheCreationPer1M > 0 {
		merged.CacheCreationPer1M = p.CacheCreationPer1M
	}
	return merged
}

// CostBreakdown splits a request's cost the way the formula computes it: the
// input side (non-cached prompt at the input rate, cached reads and cache
// writes at their own rates) and the output side (completions and reasoning
// at the output rate). The wire's cost_details carries the two sides; the
// ledger carries the total.
type CostBreakdown struct {
	PromptCost     float64
	CompletionCost float64
}

// CalculateCostBreakdown is CalculateCost's arithmetic, split into the two
// sides the client-facing cost_details reports. The total accumulates in
// CalculateCost's historical order, so the ledger's number is bit-identical
// to what it recorded before the split existed; the sides are their own
// terms' sums.
func CalculateCostBreakdown(tokens TokenCounts, p ModelPricing) (CostBreakdown, float64) {
	p = longContextPricing(tokens, p)
	nonCachedInput := tokens.PromptTokens - tokens.CachedTokens - tokens.CacheCreationTokens
	if nonCachedInput < 0 {
		nonCachedInput = 0
	}

	inputTerm := float64(nonCachedInput) / 1_000_000 * p.InputPer1M
	cachedTerm := 0.0
	if tokens.CachedTokens > 0 {
		rate := p.CachedPer1M
		if rate == 0 {
			rate = p.InputPer1M
		}
		cachedTerm = float64(tokens.CachedTokens) / 1_000_000 * rate
	}
	outputTerm := float64(tokens.CompletionTokens) / 1_000_000 * p.OutputPer1M
	reasoningTerm := 0.0
	if tokens.ReasoningTokens > 0 {
		rate := p.ReasoningPer1M
		if rate == 0 {
			rate = p.OutputPer1M
		}
		reasoningTerm = float64(tokens.ReasoningTokens) / 1_000_000 * rate
	}
	write5mTerm, writeRestTerm := 0.0, 0.0
	if tokens.CacheCreationTokens > 0 {
		rate := p.CacheCreationPer1M
		if rate == 0 {
			rate = p.InputPer1M
		}
		hourly := tokens.CacheCreation1hTokens
		if hourly > tokens.CacheCreationTokens {
			hourly = tokens.CacheCreationTokens
		}
		if hourly > 0 {
			// 2x input over 1.25x input is exactly 1.6x the 5-minute rate.
			write5mTerm = float64(hourly) / 1_000_000 * rate * 8 / 5
		}
		writeRestTerm = float64(tokens.CacheCreationTokens-hourly) / 1_000_000 * rate
	}

	total := inputTerm
	total += cachedTerm
	total += outputTerm
	total += reasoningTerm
	total += write5mTerm
	total += writeRestTerm
	return CostBreakdown{
		PromptCost:     inputTerm + cachedTerm + write5mTerm + writeRestTerm,
		CompletionCost: outputTerm + reasoningTerm,
	}, total
}

func CalculateCost(tokens TokenCounts, p ModelPricing) float64 {
	_, total := CalculateCostBreakdown(tokens, p)
	return total
}

// EstimateCostBreakdown resolves the rates for a model and prices a request
// against them, with the input/output split. ok is false when nothing prices
// the model: the caller omits the cost fields rather than inventing a rate —
// upstream records no invented rate either, and a fabricated one is worse
// than a visible gap.
func EstimateCostBreakdown(provider, model string, tokens TokenCounts) (CostBreakdown, float64, bool) {
	p, ok := GetPricingForModel(provider, model)
	if !ok {
		return CostBreakdown{}, 0, false
	}
	bd, total := CalculateCostBreakdown(tokens, p)
	return bd, total, true
}

// EstimateCost resolves the rates for a model and prices a request against them.
// A model the tables do not price costs 0 — upstream records no invented rate
// either, and a fabricated one is worse than a visible gap in the Usage totals.
func EstimateCost(provider, model string, tokens TokenCounts) float64 {
	p, ok := GetPricingForModel(provider, model)
	if !ok {
		return 0
	}
	return CalculateCost(tokens, p)
}

// GetPricing returns the rates for a model (exposed for external use / testing).
func GetPricing(provider, model string) (ModelPricing, bool) {
	return GetPricingForModel(provider, model)
}
