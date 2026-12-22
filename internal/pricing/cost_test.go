package pricing

import (
	"math"
	"reflect"
	"strings"
	"testing"
)

// TestGetPricingForModel_Parity pins the resolver against the values upstream
// itself returns, rather than against a hand-written subset: the whole point of
// the port is that the numbers in tables.go are the numbers upstream bills.
func TestGetPricingForModel_Parity(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		model    string
		want     ModelPricing
		found    bool
	}{
		{
			name: "canonical model", provider: "anthropic", model: "claude-sonnet-4-5-20250929",
			want:  ModelPricing{InputPer1M: 3, OutputPer1M: 15, CachedPer1M: 0.3, ReasoningPer1M: 15, CacheCreationPer1M: 3.75},
			found: true,
		},
		{
			name: "openai model", provider: "openai", model: "gpt-4o",
			want:  ModelPricing{InputPer1M: 2.5, OutputPer1M: 10, CachedPer1M: 1.25, ReasoningPer1M: 15, CacheCreationPer1M: 2.5},
			found: true,
		},
		{
			name: "codex gpt-5.6", provider: "openai", model: "gpt-5.6-sol",
			want:  ModelPricing{InputPer1M: 5, OutputPer1M: 30, CachedPer1M: 0.5, ReasoningPer1M: 30, CacheCreationPer1M: 5},
			found: true,
		},
		{
			name: "mistral large", provider: "mistral", model: "mistral-large-latest",
			want:  ModelPricing{InputPer1M: 2, OutputPer1M: 6},
			found: true,
		},
		{
			name: "mistral codestral", provider: "mistral", model: "codestral-latest",
			want:  ModelPricing{InputPer1M: 0.3, OutputPer1M: 0.9},
			found: true,
		},
		{
			name: "mistral medium", provider: "mistral", model: "mistral-medium-latest",
			want:  ModelPricing{InputPer1M: 2.7, OutputPer1M: 8.1},
			found: true,
		},
		{
			name: "mistral embed", provider: "mistral", model: "mistral-embed",
			want:  ModelPricing{InputPer1M: 0.1, OutputPer1M: 0},
			found: true,
		},
		{
			name: "gemini-4 pattern (carbon)", provider: "commandcode", model: "google/gemini-4-carbon",
			want:  ModelPricing{InputPer1M: 2, OutputPer1M: 10, CachedPer1M: 0.1, ReasoningPer1M: 10, CacheCreationPer1M: 0.1875},
			found: true,
		},
		{
			name: "gemini-4 pattern (carbon tier)", provider: "antigravity", model: "gemini-4-carbon-medium",
			want:  ModelPricing{InputPer1M: 2, OutputPer1M: 10, CachedPer1M: 0.1, ReasoningPer1M: 10, CacheCreationPer1M: 0.1875},
			found: true,
		},
		{
			name: "gemini-4 argon explicit pricing", provider: "vertex", model: "gemini-4-argon",
			want:  ModelPricing{InputPer1M: 2, OutputPer1M: 10, CachedPer1M: 0.1, ReasoningPer1M: 10, CacheCreationPer1M: 0.1875},
			found: true,
		},
		{
			name: "claude-fable-5-2 canonical", provider: "anthropic", model: "claude-fable-5-2",
			want:  ModelPricing{InputPer1M: 8, OutputPer1M: 40, CachedPer1M: 0.2, ReasoningPer1M: 40, CacheCreationPer1M: 10},
			found: true,
		},
		{
			// Upstream repriced the cache read from $1.00 to $0.25 in
			// decolua/9router@f87e3d0b2 (open-sse/providers/pricing.js).
			name: "claude-fable-5-1 canonical", provider: "anthropic", model: "claude-fable-5-1",
			want:  ModelPricing{InputPer1M: 10, OutputPer1M: 50, CachedPer1M: 0.25, ReasoningPer1M: 50, CacheCreationPer1M: 12.5},
			found: true,
		},
		{
			name: "claude-haiku-5-5 canonical", provider: "anthropic", model: "claude-haiku-5-5",
			want: ModelPricing{
				InputPer1M: 0.1, OutputPer1M: 0.5, CachedPer1M: 0.01, ReasoningPer1M: 0.5, CacheCreationPer1M: 0.125,
				// decolua/9router@f87e3d0b2 pricing.js; models.dev uses the same 100k threshold.
				LongContext: &LongContextPricing{Threshold: 100_000, InputPer1M: 0.5, OutputPer1M: 2.5, CachedPer1M: 0.05, ReasoningPer1M: 2.5, CacheCreationPer1M: 0.625},
			},
			found: true,
		},
		{
			name: "gpt-6.1-terra canonical", provider: "openai", model: "gpt-6.1-terra",
			want: ModelPricing{
				InputPer1M: 1, OutputPer1M: 5, CachedPer1M: 0.05, ReasoningPer1M: 5, CacheCreationPer1M: 1.25,
				// models.dev/api.json, developers.openai.com/api/docs/pricing
				LongContext: &LongContextPricing{Threshold: 272_000, InputPer1M: 2, OutputPer1M: 7.5, CachedPer1M: 0.1, ReasoningPer1M: 7.5, CacheCreationPer1M: 2.5},
			},
			found: true,
		},
		{
			// The vendor prefix is stripped before the canonical lookup.
			name: "vendor-prefixed id", provider: "cline", model: "deepseek/deepseek-v4.1-flash",
			want:  ModelPricing{InputPer1M: 0.14, OutputPer1M: 0.28, CachedPer1M: 0.0028, ReasoningPer1M: 0.28, CacheCreationPer1M: 0.14},
			found: true,
		},
		{
			name: "a free namespace never inherits a paid rate", provider: "cline", model: "cline-free/deepseek-v4.1-flash",
			want: zeroPricing, found: true,
		},
		{
			// Nothing prices it upstream either, so nothing invents a rate here.
			name: "an unpriced model", provider: "x", model: "totally-unknown-model",
			found: false,
		},
		{
			name: "an empty model", provider: "openai", model: "",
			found: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, found := GetPricingForModel(tt.provider, tt.model)
			if found != tt.found {
				t.Fatalf("found = %v, want %v (got %+v)", found, tt.found, got)
			}
			if !tt.found {
				return
			}
			// DeepEqual so a long-context tier pointer is compared by value,
			// not by address.
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("pricing = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// TestCalculateCost_Parity pins the cost formula on the same token mix for
// every case. The expected numbers are what upstream's
// calculateCostFromTokens returns for prompt 1M, completion 1M, cached 250k,
// reasoning 100k, cache_creation 50k.
func TestCalculateCost_Parity(t *testing.T) {
	tokens := TokenCounts{
		PromptTokens:        1_000_000,
		CompletionTokens:    1_000_000,
		CachedTokens:        250_000,
		CacheCreationTokens: 50_000,
		ReasoningTokens:     100_000,
	}

	tests := []struct {
		name     string
		provider string
		model    string
		want     float64
	}{
		{name: "anthropic sonnet", provider: "anthropic", model: "claude-sonnet-4-5-20250929", want: 18.8625},
		{name: "openai gpt-4o", provider: "openai", model: "gpt-4o", want: 13.6875},
		{name: "codex gpt-5.6-sol", provider: "openai", model: "gpt-5.6-sol", want: 36.875},
		{name: "vendor-prefixed deepseek", provider: "cline", model: "deepseek/deepseek-v4.1-flash", want: 0.4137},
		{name: "free namespace", provider: "cline", model: "cline-free/deepseek-v4.1-flash", want: 0},
		{name: "unpriced model", provider: "x", model: "totally-unknown-model", want: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := EstimateCost(tt.provider, tt.model, tokens)
			if math.Abs(got-tt.want) > 1e-9 {
				t.Errorf("cost = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestCalculateCost_CacheIsASubsetOfPrompt covers the convention the formula
// assumes: prompt_tokens is cache-inclusive, so a provider that bills 1M prompt
// tokens of which 900k were cache reads must not charge 1M at the full input
// rate. It also covers the zero-rate fallbacks.
func TestCalculateCost_CacheIsASubsetOfPrompt(t *testing.T) {
	t.Run("cached tokens are taken out of the input rate", func(t *testing.T) {
		// 1M prompt, all of it a cache read. At the input rate this would be $10;
		// at the cache rate it is $1. The subset subtraction is the whole point,
		// so both rates are set explicitly.
		p := ModelPricing{InputPer1M: 10, OutputPer1M: 0, CachedPer1M: 1}
		got := CalculateCost(TokenCounts{PromptTokens: 1_000_000, CachedTokens: 1_000_000}, p)
		if got != 1 {
			t.Errorf("cost = %v, want 1 — the whole prompt was a cache read", got)
		}
	})

	t.Run("cached falls back to the input rate", func(t *testing.T) {
		p := ModelPricing{InputPer1M: 2, OutputPer1M: 0}
		got := CalculateCost(TokenCounts{PromptTokens: 0, CachedTokens: 1_000_000}, p)
		if got != 2 {
			t.Errorf("cost = %v, want 2", got)
		}
	})

	t.Run("reasoning falls back to the output rate", func(t *testing.T) {
		p := ModelPricing{InputPer1M: 0, OutputPer1M: 4}
		got := CalculateCost(TokenCounts{PromptTokens: 0, ReasoningTokens: 500_000}, p)
		if got != 2 {
			t.Errorf("cost = %v, want 2", got)
		}
	})

	t.Run("cache creation falls back to the input rate", func(t *testing.T) {
		p := ModelPricing{InputPer1M: 6, OutputPer1M: 0}
		got := CalculateCost(TokenCounts{PromptTokens: 0, CacheCreationTokens: 1_000_000}, p)
		if got != 6 {
			t.Errorf("cost = %v, want 6", got)
		}
	})

	t.Run("a negative remainder floors at zero", func(t *testing.T) {
		// Some upstreams report a cache count larger than prompt_tokens. The
		// input portion must not go negative; the cache read is still charged.
		p := ModelPricing{InputPer1M: 3, CachedPer1M: 0}
		got := CalculateCost(TokenCounts{PromptTokens: 10, CachedTokens: 40}, p)
		want := 40.0 / 1_000_000 * 3
		if math.Abs(got-want) > 1e-12 {
			t.Errorf("cost = %v, want %v (cache reads only)", got, want)
		}
	})
}

func TestEstimateCost_ZeroTokens(t *testing.T) {
	if cost := EstimateCost("openai", "gpt-4o", TokenCounts{}); cost != 0 {
		t.Errorf("cost = %v, want 0", cost)
	}
}

// TestMatchPricingPattern covers the glob rule: `*` has to cross a `/`, because
// the tables are written against vendor-prefixed ids.
func TestMatchPricingPattern(t *testing.T) {
	tests := []struct {
		pattern string
		model   string
		want    bool
	}{
		{pattern: "*-codex-xhigh", model: "gpt-5.3-codex-xhigh", want: true},
		{pattern: "*-codex", model: "gpt-5.3-codex", want: true},
		{pattern: "*-codex", model: "gpt-5.3-codex-spark", want: false},
		{pattern: "codex-*", model: "codex-mini", want: true},
		{pattern: "gpt-4*", model: "gpt-4o", want: true},
		{pattern: "gpt-4o", model: "GPT-4O", want: true}, // case-insensitive
		{pattern: "*gpt-4", model: "vendor/scoped/gpt-4", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.pattern+"|"+tt.model, func(t *testing.T) {
			if got := matchPricingPattern(tt.pattern, tt.model); got != tt.want {
				t.Errorf("matchPricingPattern(%q, %q) = %v, want %v", tt.pattern, tt.model, got, tt.want)
			}
		})
	}
}

// matchPricingPatternSplit is the implementation this function replaced, kept
// only to prove the in-place walk answers identically.
func matchPricingPatternSplit(pattern, model string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return strings.EqualFold(parts[0], model)
	}
	rest := model
	if !strings.HasPrefix(strings.ToLower(rest), strings.ToLower(parts[0])) {
		return false
	}
	rest = rest[len(parts[0]):]
	for i := 1; i < len(parts)-1; i++ {
		idx := strings.Index(strings.ToLower(rest), strings.ToLower(parts[i]))
		if idx < 0 {
			return false
		}
		rest = rest[idx+len(parts[i]):]
	}
	return strings.HasSuffix(strings.ToLower(rest), strings.ToLower(parts[len(parts)-1]))
}

// TestMatchPricingPatternAgreesWithTheSplitVersion is the differential proof:
// every pattern shape the pricing table can hold — multi-star, empty segments,
// leading and trailing stars, mixed case — answered the same way by both
// implementations. A rewritten matcher that only passes its own table of
// examples is not a proof.
func TestMatchPricingPatternAgreesWithTheSplitVersion(t *testing.T) {
	patterns := []string{
		"*", "**", "***", "", "a*", "*b", "a*b", "a**b", "*a*", "a*b*c", "a*b*",
		"*-codex", "*-codex-xhigh", "gpt-4*", "GPT-4*", "*gpt-4", "gpt-4o",
		"vendor/*/x*", "claude-*-sonnet-*", "*-*-*-*-*", "a*b*c*d",
	}
	models := []string{
		"", "a", "b", "ab", "ba", "aabbcc", "gpt-4o", "GPT-4O", "gpt-5.3-codex",
		"gpt-5.3-codex-spark", "GPT-5.3-Codex", "vendor/scoped/gpt-4",
		"claude-3-5-sonnet-20241022", "a1b2c3", "xbx", "codex-mini", "CODE-X",
	}
	for _, pattern := range patterns {
		for _, model := range models {
			want := matchPricingPatternSplit(pattern, model)
			if got := matchPricingPattern(pattern, model); got != want {
				t.Errorf("matchPricingPattern(%q, %q) = %v, split version = %v",
					pattern, model, got, want)
			}
		}
	}
}

// TestMatchPricingPatternDoesNotAllocate pins the point of the rewrite: this
// runs twice per request on the pricing path, and the split version allocated a
// slice plus a lowered copy per segment on every call.
func TestMatchPricingPatternDoesNotAllocate(t *testing.T) {
	// The mixed-case model is deliberate: the split version lowered both the
	// model and every segment, and a lowercase-only input hid that cost.
	for _, pair := range [][2]string{
		{"*-codex", "GPT-5.3-Codex"},
		{"gpt-4*", "GPT-4o-mini"},
		{"a*b*c", "A-1-B-2-C"},
	} {
		pattern, model := pair[0], pair[1]
		allocs := testing.AllocsPerRun(500, func() {
			_ = matchPricingPattern(pattern, model)
		})
		if allocs > 0 {
			t.Errorf("matchPricingPattern(%q, %q) allocated %.1f times per call, want 0",
				pattern, model, allocs)
		}
	}
}

// TestPricingTablesPopulated guards the generated file: an empty table would
// still compile and would silently price everything at zero.
func TestPricingTablesPopulated(t *testing.T) {
	if len(modelPricing) < 100 {
		t.Errorf("modelPricing has %d entries, expected the full upstream table", len(modelPricing))
	}
	if len(patternPricing) < 40 {
		t.Errorf("patternPricing has %d rows, expected the full upstream table", len(patternPricing))
	}
	providerEntries := 0
	for _, models := range providerPricing {
		providerEntries += len(models)
	}
	if providerEntries < 100 {
		t.Errorf("providerPricing has %d entries, expected the full upstream table", providerEntries)
	}
}

func TestCommandCodePricing_OMPParity(t *testing.T) {
	cases := []struct {
		model string
		in    float64
		out   float64
		cache float64
	}{
		{"claude-sonnet-5", 2.0, 10.0, 0.2},
		{"deepseek/deepseek-v4-pro", 0.66, 1.98, 0.022},
		{"Qwen/Qwen3.8-Flash", 0.16, 0.47, 0.016},
		{"typesafe/jev", 0.042, 0.0, 0.0},
	}

	for _, c := range cases {
		p, ok := GetPricingForModel("commandcode", c.model)
		if !ok {
			t.Fatalf("model %s missing from commandcode pricing", c.model)
		}
		if p.InputPer1M != c.in || p.OutputPer1M != c.out || p.CachedPer1M != c.cache {
			t.Errorf("%s rates = (in:%v, out:%v, cache:%v), want (%v, %v, %v)",
				c.model, p.InputPer1M, p.OutputPer1M, p.CachedPer1M, c.in, c.out, c.cache)
		}
	}

	// Alias cmc resolves same rates
	p, ok := GetPricingForModel("cmc", "claude-sonnet-5")
	if !ok || p.InputPer1M != 2.0 {
		t.Errorf("cmc alias failed to resolve pricing")
	}
}

// TestCalculateCost_OneHourCacheWritePricesHigher pins the per-window split: a
// 1h write costs 2x input against the 5m window's 1.25x, so moving the same
// total between the two windows must change the bill by exactly 1.6x on that
// share — and an unreported split must keep pricing the whole write at 5m.
func TestCalculateCost_OneHourCacheWritePricesHigher(t *testing.T) {
	p, ok := GetPricing("anthropic", "claude-opus-5-5")
	if !ok {
		t.Fatal("opus pricing missing")
	}
	const write = 1_000_000
	allFive := CalculateCost(TokenCounts{CacheCreationTokens: write}, p)
	allHour := CalculateCost(TokenCounts{CacheCreationTokens: write, CacheCreation1hTokens: write}, p)

	if want := allFive * 8 / 5; math.Abs(allHour-want) > 1e-9 {
		t.Errorf("1h write = %v, want %v (1.6x of %v)", allHour, want, allFive)
	}
	// A split larger than the total cannot bill more than the total.
	over := CalculateCost(TokenCounts{CacheCreationTokens: write, CacheCreation1hTokens: write * 3}, p)
	if math.Abs(over-allHour) > 1e-9 {
		t.Errorf("clamped 1h = %v, want %v", over, allHour)
	}
}

// TestGetPricingForModel_SuffixFallback pins the catalog-only suffix fallback:
// the id as given first, then the id with its pricing suffix stripped.
func TestGetPricingForModel_SuffixFallback(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		model    string
		want     ModelPricing
		found    bool
	}{
		{
			// gpt-6.2-sol[1m] is not in the table; the base is.
			name: "codex [1m] suffix strips to the base", provider: "codex", model: "gpt-6.2-sol[1m]",
			want:  modelpricingFor("gpt-6.2-sol"),
			found: true,
		},
		{
			name: "cx [1m] suffix strips to the base", provider: "cx", model: "gpt-6.2-astra[1m]",
			want:  modelpricingFor("gpt-6.2-astra"),
			found: true,
		},
		{
			// case-insensitive on both the suffix and the provider
			name: "suffix is case-insensitive", provider: "CODEX", model: "gpt-6.3-astra[1M]",
			want:  modelpricingFor("gpt-6.3-astra"),
			found: true,
		},
		{
			// gpt-6-luna[1m] is a catalog variant; the base carries the tier.
			name: "luna [1m] strips to the base", provider: "codex", model: "gpt-6-luna[1m]",
			want:  modelpricingFor("gpt-6-luna"),
			found: true,
		},
		{
			name: "codex -review strips to the base", provider: "codex", model: "gpt-6.2-sol-review",
			want:  modelpricingFor("gpt-6.2-sol"),
			found: true,
		},
		{
			// codex-auto-review is a virtual model: the suffix must NOT be
			// stripped (its base "codex" would price it as gpt-5.x), so it
			// resolves through the codex-* pattern at the codex rate.
			name: "codex-auto-review keeps its review suffix", provider: "codex", model: "codex-auto-review",
			want:  ModelPricing{InputPer1M: 1.75, OutputPer1M: 14, CachedPer1M: 0.175, ReasoningPer1M: 14, CacheCreationPer1M: 1.75},
			found: true,
		},
		{
			// a vendor prefix names another provider's review lane
			name: "prefixed review is not stripped", provider: "codex", model: "vendor/gpt-6.2-sol-review",
			want:  ModelPricing{},
			found: false,
		},
		{
			name: "free namespace never inherits a paid rate", provider: "cline", model: "cline-free/gpt-6.2-sol-review",
			want: zeroPricing, found: true,
		},
		{
			name: "a model with no fallback pricing is unpriced", provider: "codex", model: "gpt-6.2-sol-review-unknown",
			found: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, found := GetPricingForModel(tt.provider, tt.model)
			if found != tt.found {
				t.Fatalf("found = %v, want %v (got %+v)", found, tt.found, got)
			}
			if !tt.found {
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("pricing = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// modelpricingFor resolves a base id through the exact path so the expected
// value is the table entry itself, not a hand-copied literal that can drift
// from tables.go.
func modelpricingFor(model string) ModelPricing {
	p, ok := resolvePricingExact("openai", model)
	if !ok {
		panic("missing pricing for " + model)
	}
	return p
}

// TestStripPricingSuffix covers the helper in isolation: what it strips, what it
// refuses to strip, and that it leaves the input alone when nothing applies.
func TestStripPricingSuffix(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		model    string
		want     string
	}{
		{"codex [1m]", "codex", "gpt-6-sol[1m]", "gpt-6-sol"},
		{"cx [1m]", "cx", "gpt-6-sol[1m]", "gpt-6-sol"},
		{"codex review", "codex", "gpt-6-sol-review", "gpt-6-sol"},
		{"codex [1m] then review", "codex", "gpt-6-sol[1m]-review", "gpt-6-sol"},
		{"codex auto-review untouched", "codex", "codex-auto-review", "codex-auto-review"},
		{"prefixed review untouched", "codex", "vendor/gpt-6-sol-review", "vendor/gpt-6-sol-review"},
		{"non-codex review untouched", "openai", "gpt-6-sol-review", "gpt-6-sol-review"},
		{"free suffix untouched", "cline", "cline-free/gpt-6-sol-review", "cline-free/gpt-6-sol-review"},
		{"plain id untouched", "codex", "gpt-6-sol", "gpt-6-sol"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := stripPricingSuffix(tt.provider, tt.model); got != tt.want {
				t.Errorf("stripPricingSuffix(%q, %q) = %q, want %q", tt.provider, tt.model, got, tt.want)
			}
		})
	}
}

// TestGetPricingForModel_NewModelsStaticAndCatalog pins the three new models'
// static rates and the [1m]/-review catalog-lookup fallback.
func TestGetPricingForModel_NewModelsStaticAndCatalog(t *testing.T) {
	static := []struct {
		model string
		want  ModelPricing
	}{
		{"gpt-6.2-sol", ModelPricing{InputPer1M: 2, OutputPer1M: 10, CachedPer1M: 0.1, ReasoningPer1M: 10, CacheCreationPer1M: 2.5, LongContext: &LongContextPricing{Threshold: 272_000, InputPer1M: 4, OutputPer1M: 15, CachedPer1M: 0.2, ReasoningPer1M: 15, CacheCreationPer1M: 5}}},
		{"gpt-6.2-astra", ModelPricing{InputPer1M: 8, OutputPer1M: 40, CachedPer1M: 0.4, ReasoningPer1M: 40, CacheCreationPer1M: 10, LongContext: &LongContextPricing{Threshold: 272_000, InputPer1M: 16, OutputPer1M: 60, CachedPer1M: 0.8, ReasoningPer1M: 60, CacheCreationPer1M: 20}}},
		{"gpt-6.3-astra", ModelPricing{InputPer1M: 8, OutputPer1M: 40, CachedPer1M: 0.4, ReasoningPer1M: 40, CacheCreationPer1M: 10, LongContext: &LongContextPricing{Threshold: 272_000, InputPer1M: 16, OutputPer1M: 60, CachedPer1M: 0.8, ReasoningPer1M: 60, CacheCreationPer1M: 20}}},
	}
	for _, tt := range static {
		t.Run(tt.model, func(t *testing.T) {
			got, ok := GetPricingForModel("openai", tt.model)
			if !ok || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %+v ok=%v want %+v", got, ok, tt.want)
			}
		})
	}

	// catalog lookup: the exact id is missing, but the stripped base exists
	// in the catalog, so the suffix fallback must reach it.
	CatalogPricingLookup = func(provider, model string) (ModelPricing, bool) {
		if provider == "codex" && model == "gpt-6.2-sol" {
			return ModelPricing{InputPer1M: 7, OutputPer1M: 8}, true
		}
		return ModelPricing{}, false
	}
	defer func() { CatalogPricingLookup = nil }()

	got, ok := GetPricingForModel("codex", "gpt-6.2-sol[1m]")
	if !ok || got.InputPer1M != 7 || got.OutputPer1M != 8 {
		t.Errorf("[1m] catalog fallback = %+v ok=%v, want catalog base 7/8", got, ok)
	}
	got, ok = GetPricingForModel("codex", "gpt-6.2-sol-review")
	if !ok || got.InputPer1M != 7 {
		t.Errorf("-review catalog fallback = %+v ok=%v, want catalog base 7", got, ok)
	}
	// codex-auto-review must NOT strip, so the catalog base is not found.
	if got, ok := GetPricingForModel("codex", "codex-auto-review"); ok && got.InputPer1M == 7 {
		t.Errorf("codex-auto-review should not fall back to gpt-6.2-sol, got %+v", got)
	}
}

// TestCalculateCost_LongContextTier pins the threshold and the rate swap on
// static models. Prompt tokens are cache-inclusive, so a prompt of 110k with
// 90k cached bills the cache at the cached rate and the rest at the input rate.
func TestCalculateCost_LongContextTier(t *testing.T) {
	tests := []struct {
		name        string
		model       string
		threshold   int
		wantAbove   float64 // prompt = threshold + 1, no cached tokens
		wantAtBound float64 // prompt = threshold, no cached tokens
	}{
		{
			name: "claude-haiku-5-5 crosses 100k", model: "claude-haiku-5-5",
			threshold:   100_000,
			wantAbove:   100_001 / 1e6 * 0.5,
			wantAtBound: 100_000 / 1e6 * 0.1,
		},
		{
			name: "gpt-6.2-sol crosses 272k", model: "gpt-6.2-sol",
			threshold:   272_000,
			wantAbove:   272_001 / 1e6 * 4,
			wantAtBound: 272_000 / 1e6 * 2,
		},
		{
			name: "gpt-6-luna crosses 272k", model: "gpt-6-luna",
			threshold:   272_000,
			wantAbove:   272_001 / 1e6 * 0.2,
			wantAtBound: 272_000 / 1e6 * 0.1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, ok := GetPricingForModel("openai", tt.model)
			if !ok {
				t.Fatalf("%s not priced", tt.model)
			}
			above := CalculateCost(TokenCounts{PromptTokens: tt.threshold + 1}, p)
			if math.Abs(above-tt.wantAbove) > 1e-9 {
				t.Errorf("prompt %d cost = %v, want %v (tier rate)", tt.threshold+1, above, tt.wantAbove)
			}
			atBound := CalculateCost(TokenCounts{PromptTokens: tt.threshold}, p)
			if math.Abs(atBound-tt.wantAtBound) > 1e-9 {
				t.Errorf("prompt %d cost = %v, want %v (standard rate, threshold is exclusive)", tt.threshold, atBound, tt.wantAtBound)
			}
		})
	}
}

// TestEstimateCost_Codex[1m]UsesLongContextTier proves the suffix fallback
// resolves "gpt-6.2-sol[1m]" to the base and that a 280k prompt bills the
// >272K long-context tier, not the standard rate.
func TestEstimateCost_CodexExtendedContextUsesLongContextTier(t *testing.T) {
	const prompt, completion = 280_000, 1_000
	// The tier applies to the whole prompt once the prompt exceeds the
	// threshold: 280k at the tier input rate (4) plus completion at the tier
	// output rate (15). The base rates (2/10) would be far cheaper.
	want := (prompt/1e6)*4 + (completion/1e6)*15
	got := EstimateCost("codex", "gpt-6.2-sol[1m]", TokenCounts{PromptTokens: prompt, CompletionTokens: completion})
	if math.Abs(got-want) > 1e-9 {
		t.Errorf("EstimateCost = %v, want %v (base resolved, >272K tier applied)", got, want)
	}
	if got <= (prompt/1e6)*2+(completion/1e6)*10 {
		t.Errorf("EstimateCost = %v did not apply the long-context tier", got)
	}
}

// TestCalculateCost_LongContextCacheInclusive pins that a prompt of 110k with
// 90k cached on claude-haiku-5-5 is billed at the tier's cache rate, not the
// standard one, and that the cache is not double-counted outside the prompt.
func TestCalculateCost_LongContextCacheInclusive(t *testing.T) {
	p, ok := GetPricingForModel("anthropic", "claude-haiku-5-5")
	if !ok {
		t.Fatal("claude-haiku-5-5 not priced")
	}
	const prompt, cached = 110_000, 90_000
	// 20k at tier input 0.5 + 90k at tier cached 0.05
	want := 20_000/1e6*0.5 + 90_000/1e6*0.05
	got := CalculateCost(TokenCounts{PromptTokens: prompt, CachedTokens: cached}, p)
	if math.Abs(got-want) > 1e-9 {
		t.Errorf("cost = %v, want %v", got, want)
	}

	// At or below the threshold the same split uses the standard rates.
	// 10k at standard input 0.1 + 90k at standard cached 0.01
	wantStandard := 10_000/1e6*0.1 + 90_000/1e6*0.01
	gotStandard := CalculateCost(TokenCounts{PromptTokens: 100_000, CachedTokens: 90_000}, p)
	if math.Abs(gotStandard-wantStandard) > 1e-9 {
		t.Errorf("standard cost = %v, want %v", gotStandard, wantStandard)
	}
}

// TestCalculateCost_LongContextFallsBackToBaseRates covers a partial tier: a
// tier that omits cache rates inherits the standard cached/cache-creation
// rates, mirroring upstream's `{ ...pricing, ...longContext }` merge.
func TestCalculateCost_LongContextFallsBackToBaseRates(t *testing.T) {
	p := ModelPricing{
		InputPer1M: 5, OutputPer1M: 10, CachedPer1M: 0.5, ReasoningPer1M: 10, CacheCreationPer1M: 1.25,
		LongContext: &LongContextPricing{Threshold: 1000, InputPer1M: 9, OutputPer1M: 20},
	}
	// tier sets input/output only; cached falls back to 0.5, reasoning to 10, cache creation to 1.25
	got := CalculateCost(TokenCounts{PromptTokens: 2000, CompletionTokens: 1000, CachedTokens: 1000, CacheCreationTokens: 500, ReasoningTokens: 500}, p)
	// prompt 2000 cache-inclusive: 500 non-cached@9 + 1000 cached@0.5,
	// output 1000@20, cache write 500@1.25, reasoning 500@10 (tier omits
	// reasoning, so base ReasoningPer1M is used)
	want := 500/1e6*9 + 1000/1e6*0.5 + 1000/1e6*20 + 500/1e6*1.25 + 500/1e6*10
	if math.Abs(got-want) > 1e-9 {
		t.Errorf("cost = %v, want %v (partial tier falls back to base rates)", got, want)
	}
}

// TestCalculateCost_WithoutLongContext pins that a model without a tier bills
// exactly as before: the long-context path must not change existing pricing.
func TestCalculateCost_WithoutLongContext(t *testing.T) {
	p := ModelPricing{InputPer1M: 3, OutputPer1M: 15, CachedPer1M: 0.3, ReasoningPer1M: 15, CacheCreationPer1M: 3.75}
	tokens := TokenCounts{PromptTokens: 1_000_000, CompletionTokens: 1_000_000, CachedTokens: 250_000, CacheCreationTokens: 50_000, ReasoningTokens: 100_000}
	if got, want := CalculateCost(tokens, p), 18.8625; math.Abs(got-want) > 1e-9 {
		t.Errorf("cost = %v, want %v", got, want)
	}
}

// TestDeepSeekV4ProOffPeakPricing pins the refreshed canonical row
// (decolua@1e690018): $0.66 in / $1.98 out / $0.022 cached per 1M tokens.
func TestDeepSeekV4ProOffPeakPricing(t *testing.T) {
	p, ok := GetPricingForModel("nvidia", "deepseek-ai/deepseek-v4-pro")
	if !ok {
		t.Fatal("deepseek-v4-pro missing from the canonical pricing table")
	}
	if p.InputPer1M != 0.66 || p.OutputPer1M != 1.98 || p.CachedPer1M != 0.022 ||
		p.ReasoningPer1M != 1.98 || p.CacheCreationPer1M != 0.66 {
		t.Errorf("deepseek-v4-pro rates = %+v, want in 0.66 / out 1.98 / cached 0.022 / reasoning 1.98 / cache_creation 0.66", p)
	}
}
