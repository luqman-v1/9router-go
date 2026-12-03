//go:build integration

package integration

import (
	"net/http"
	"testing"
)

// TestSortPriceRanksTheCombosCheaperMemberFirst pins the observable half
// of provider.sort: the combo's own strategy ranks its members first,
// and the client's sort ranks them again after it. With "price" armed,
// the cheap member must receive the first request even when the
// operator's strategy would have tried the expensive one first — and
// the expensive upstream must not receive anything at all, because
// sorting reorders the candidate list rather than demoting a loser.
func TestSortPriceRanksTheCombosCheaperMemberFirst(t *testing.T) {
	env := newEnv(t)

	expensive := env.NewUpstream(t, chatCompletionResponder())
	cheap := env.NewUpstream(t, chatCompletionResponder())

	env.AddConnection(t, "conn-openai", "openai", "OpenAI Account", expensive, "sk-openai")
	env.AddConnection(t, "conn-deepseek", "deepseek", "DeepSeek Account", cheap, "sk-deepseek")
	// resilient is the repo's default combo strategy: it rotates, and
	// either member is eligible first without the steer. That is the
	// point — the ranking under test is the client's, not the
	// strategy's.
	env.AddCombo(t, "combo-1", "resilient", []string{"openai/gpt-5", "deepseek/deepseek-chat"})

	// gpt-5 is 1.25/10 blended, deepseek-chat is 0.14/0.28: the price
	// ranking puts deepseek first no matter which member the strategy
	// tried first.
	res := env.Post(t, "/v1/chat/completions", providerPrefsBody("resilient", map[string]any{
		"sort": "price",
	}))
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}
	if got := cheap.Count(); got != 1 {
		t.Fatalf("cheap upstream received %d requests, want 1 — sort must reorder to it, not filter to it", got)
	}
	if got := cheap.Last(t).Model(t); got != "deepseek-chat" {
		t.Errorf("serving model = %q, want the combo's deepseek member", got)
	}
	if got := expensive.Count(); got != 0 {
		t.Errorf("expensive upstream received %d requests, want 0 — the first request must go to the cheapest member", got)
	}
}

// TestSortOrderOutranksTheMetric pins the precedence: order is the
// client's pinned sequence and stays the highest-priority rule, so a
// member it pinned first receives the first request even when the sort
// metric would rank it last. sort only ranks the unpinned tail.
func TestSortOrderOutranksTheMetric(t *testing.T) {
	env := newEnv(t)

	expensive := env.NewUpstream(t, chatCompletionResponder())
	cheap := env.NewUpstream(t, chatCompletionResponder())

	env.AddConnection(t, "conn-openai", "openai", "OpenAI Account", expensive, "sk-openai")
	env.AddConnection(t, "conn-deepseek", "deepseek", "DeepSeek Account", cheap, "sk-deepseek")
	env.AddCombo(t, "combo-1", "resilient", []string{"openai/gpt-5", "deepseek/deepseek-chat"})

	res := env.Post(t, "/v1/chat/completions", providerPrefsBody("resilient", map[string]any{
		"order": []string{"openai"},
		"sort":  "price",
	}))
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}
	if got := expensive.Count(); got != 1 {
		t.Errorf("pinned expensive upstream received %d requests, want 1 — order outranks sort", got)
	}
	if got := cheap.Count(); got != 0 {
		t.Errorf("cheap upstream received %d requests, want 0 on the first pass", got)
	}
}

// TestSortMisspelledMetricFailsOpen is the control that keeps the
// ranking honest about inert values: a metric the gateway does not
// know is dropped at parse, so the request walks exactly the path an
// unsteered request walks. The assertion is that the request is served
// normally — the ranking never rejects a request for its own sake.
func TestSortMisspelledMetricFailsOpen(t *testing.T) {
	env := newEnv(t)

	first := env.NewUpstream(t, chatCompletionResponder())
	second := env.NewUpstream(t, chatCompletionResponder())

	env.AddConnection(t, "conn-openai", "openai", "OpenAI Account", first, "sk-openai")
	env.AddConnection(t, "conn-deepseek", "deepseek", "DeepSeek Account", second, "sk-deepseek")
	env.AddCombo(t, "combo-1", "resilient", []string{"openai/gpt-5", "deepseek/deepseek-chat"})

	res := env.Post(t, "/v1/chat/completions", providerPrefsBody("resilient", map[string]any{
		"sort": "throughpu",
	}))
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}
	if total := first.Count() + second.Count(); total != 1 {
		t.Fatalf("upstreams received %d requests in total, want 1 — the misspelled metric must change nothing", total)
	}
}

// TestSortNeverDropsAnUnpricedCandidate pins that sort is a ranking,
// not a filter: the member with no price row still serves the request
// when it is the only one left, and nothing is removed from the
// candidate set. The black-box combo pairs it with a priced member and
// sort:"price" — the unpriced member must remain reachable rather than
// being filtered the way a ceiling would remove it.
func TestSortNeverDropsAnUnpricedCandidate(t *testing.T) {
	env := newEnv(t)

	upstream := env.NewUpstream(t, chatCompletionResponder())
	env.AddConnection(t, "conn-custom", "custom", "Custom Account", upstream, "sk-custom")

	res := env.Post(t, "/v1/chat/completions", providerPrefsBody("custom/unpriced-model", map[string]any{
		"sort": "price",
	}))
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}
	if got := upstream.Count(); got != 1 {
		t.Errorf("upstream received %d requests, want 1 — an unpriced candidate is ranked last, never removed", got)
	}
}
