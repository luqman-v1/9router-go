package pricing

import (
	"math"
	"reflect"
	"testing"
)

// TestClaudeMythosRowsPriceThemselves pins the mythos family to its published
// rates. Without its own rows an id like claude-mythos-5-2 falls through to the
// claude-* pattern (3/15/0.3), under-billing by more than 2x on input.
// Upstream: open-sse/providers/pricing.js MODEL_PRICING, landed in
// decolua/9router@f87e3d0b2.
func TestClaudeMythosRowsPriceThemselves(t *testing.T) {
	tests := []struct {
		model string
		want  ModelPricing
	}{
		{
			model: "claude-mythos-5-2",
			want:  ModelPricing{InputPer1M: 8, OutputPer1M: 40, CachedPer1M: 0.2, ReasoningPer1M: 40, CacheCreationPer1M: 10},
		},
		{
			model: "claude-mythos-5-1",
			want:  ModelPricing{InputPer1M: 10, OutputPer1M: 50, CachedPer1M: 0.25, ReasoningPer1M: 50, CacheCreationPer1M: 12.5},
		},
		{
			model: "claude-mythos-5",
			want:  ModelPricing{InputPer1M: 10, OutputPer1M: 50, CachedPer1M: 1, ReasoningPer1M: 50, CacheCreationPer1M: 12.5},
		},
	}
	for _, tt := range tests {
		t.Run(tt.model, func(t *testing.T) {
			got, ok := GetPricingForModel("anthropic", tt.model)
			if !ok {
				t.Fatalf("%s not priced", tt.model)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("%s = %+v, want %+v (upstream f87e3d0b2)", tt.model, got, tt.want)
			}
		})
	}
}

// TestClaudeCachedReadRatesMatchUpstream pins the cache-read rates upstream
// repriced in decolua/9router@f87e3d0b2: Sonnet 5.5 cache reads drop from
// Sonnet 5's $0.20 to $0.10 and Fable 5.1 from $1.00 to $0.25. claude-sonnet-5
// keeps the old $0.20, so the test names it to keep the change bounded.
func TestClaudeCachedReadRatesMatchUpstream(t *testing.T) {
	tests := []struct {
		model      string
		wantCached float64
	}{
		{"claude-fable-5-1", 0.25},
		{"claude-sonnet-5-5", 0.1},
		{"claude-sonnet-5-5-thinking", 0.1},
		{"claude-sonnet-5-5-high", 0.1},
		{"claude-sonnet-5-5-medium", 0.1},
		{"claude-sonnet-5-5-low", 0.1},
		{"claude-sonnet-5-5-max", 0.1},
		// Sonnet 5 keeps its own $0.20 cache read — only the 5.5 family moved.
		{"claude-sonnet-5", 0.2},
	}
	for _, tt := range tests {
		t.Run(tt.model, func(t *testing.T) {
			got, ok := GetPricingForModel("anthropic", tt.model)
			if !ok {
				t.Fatalf("%s not priced", tt.model)
			}
			if got.CachedPer1M != tt.wantCached {
				t.Errorf("%s cached = %v, want %v (upstream f87e3d0b2)", tt.model, got.CachedPer1M, tt.wantCached)
			}
		})
	}
}

// TestClaudeHaikuLongContextTierFiveX pins the Haiku 5.5 long-context tier:
// a prompt whose cache-inclusive total exceeds 100K bills every rate at 5x
// the standard one (input 0.1->0.5, output 0.5->2.5, cached 0.01->0.05,
// cache creation 0.125->0.625). Upstream: calculateCostFromTokens in
// open-sse/providers/pricing.js, landed in decolua/9router@f87e3d0b2; the
// Go tier wiring and the table row came with #2575.
func TestClaudeHaikuLongContextTierFiveX(t *testing.T) {
	p, ok := GetPricingForModel("anthropic", "claude-haiku-5-5")
	if !ok {
		t.Fatal("claude-haiku-5-5 not priced")
	}
	const prompt, cached, cacheWrite, completion = 100_001, 10_000, 5_000, 1_000
	// prompt is cache-inclusive: 85,001 non-cached at the tier input rate,
	// 10k cached at the tier cached rate, 5k cache write at the tier
	// cache-creation rate, 1k completion at the tier output rate.
	want := 85_001/1e6*0.5 + 10_000/1e6*0.05 + 5_000/1e6*0.625 + 1_000/1e6*2.5
	got := CalculateCost(TokenCounts{
		PromptTokens:        prompt,
		CompletionTokens:    completion,
		CachedTokens:        cached,
		CacheCreationTokens: cacheWrite,
	}, p)
	if math.Abs(got-want) > 1e-9 {
		t.Errorf("cost = %v, want %v (>100K tier, every rate at 5x)", got, want)
	}
	// The same request one token under the threshold bills at the standard
	// rates: 85,000 non-cached at 0.1, 10k at 0.01, 5k at 0.125, 1k at 0.5.
	wantStandard := 85_000/1e6*0.1 + 10_000/1e6*0.01 + 5_000/1e6*0.125 + 1_000/1e6*0.5
	gotStandard := CalculateCost(TokenCounts{
		PromptTokens:        100_000,
		CompletionTokens:    completion,
		CachedTokens:        cached,
		CacheCreationTokens: cacheWrite,
	}, p)
	if math.Abs(gotStandard-wantStandard) > 1e-9 {
		t.Errorf("standard cost = %v, want %v (at threshold stays on base rates)", gotStandard, wantStandard)
	}
}
