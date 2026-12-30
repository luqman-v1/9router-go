package pricing

import "testing"

// The split exists so the client-facing cost_details and the ledger total
// read one calculation (issue #2688): the total must stay bit-identical to
// CalculateCost's historical arithmetic, and the sides must sum to it.
func TestCalculateCostBreakdownSidesAndTotal(t *testing.T) {
	p := ModelPricing{
		InputPer1M:         2.5,
		OutputPer1M:        10,
		CachedPer1M:        1.25,
		ReasoningPer1M:     15,
		CacheCreationPer1M: 2.5,
	}
	cases := []TokenCounts{
		{PromptTokens: 1000, CompletionTokens: 2000},
		{PromptTokens: 1000, CompletionTokens: 2000, CachedTokens: 400},
		{PromptTokens: 1000, CompletionTokens: 2000, CachedTokens: 400, CacheCreationTokens: 100},
		{PromptTokens: 1000, CompletionTokens: 2000, CacheCreationTokens: 100, CacheCreation1hTokens: 50},
		{PromptTokens: 1000, CompletionTokens: 2000, ReasoningTokens: 300},
		{},
	}
	for i, tc := range cases {
		bd, total := CalculateCostBreakdown(tc, p)
		if got := CalculateCost(tc, p); got != total {
			t.Errorf("case %d: CalculateCost = %v, breakdown total = %v — one formula, one total", i, got, total)
		}
		if bd.PromptCost < 0 || bd.CompletionCost < 0 {
			t.Errorf("case %d: negative side %v", i, bd)
		}
	}
	if bd, _ := CalculateCostBreakdown(cases[2], p); bd.PromptCost <= 0 || bd.CompletionCost <= 0 {
		t.Errorf("priced turn must split across both sides, got %v", bd)
	}
	if bd, _ := CalculateCostBreakdown(cases[4], p); bd.CompletionCost <= bd.PromptCost {
		// 300 reasoning tokens at 15/1M + 2000 at 10/1M outweigh a 600-token
		// input side at 2.5/1M.
		t.Errorf("reasoning belongs on the output side, got %v", bd)
	}
}

// An unpriced model reports ok=false so the caller omits the cost fields
// rather than inventing zeros.
func TestEstimateCostBreakdownUnpricedModel(t *testing.T) {
	if _, _, ok := EstimateCostBreakdown("openai", "no-such-priced-model", TokenCounts{PromptTokens: 100}); ok {
		t.Errorf("unpriced model must report ok=false")
	}
	bd, total, ok := EstimateCostBreakdown("openai", "gpt-4o", TokenCounts{PromptTokens: 1000, CompletionTokens: 2000})
	if !ok {
		t.Fatalf("gpt-4o is priced by the canonical table")
	}
	if total <= 0 || bd.PromptCost <= 0 || bd.CompletionCost <= 0 {
		t.Errorf("priced turn carries a real split, got %v total %v", bd, total)
	}
}
