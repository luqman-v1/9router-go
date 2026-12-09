//go:build integration

package integration

import (
	"net/http"
	"strings"
	"testing"
)

// ptrTo is the pointer form the optional ceiling axes need: an axis the test
// leaves out must be absent, which reads as "no cap on this axis" rather
// than a ceiling of zero.
func ptrTo(v float64) *float64 { return &v }

// maxPricePrefs renders the OpenRouter price-ceiling object, in USD per
// million tokens, so the test names the axis it is exercising at the call
// site instead of through an unlabelled float.
func maxPricePrefs(prompt, completion *float64) map[string]any {
	ceiling := map[string]any{}
	if prompt != nil {
		ceiling["prompt"] = *prompt
	}
	if completion != nil {
		ceiling["completion"] = *completion
	}
	return ceiling
}

// TestMaxPriceFiltersTheCombosExpensiveMember pins the ceiling as a filter
// over a combo's candidate list: the member over the cap must not receive a
// request at all — not a failed attempt followed by a fallback, which is
// what the expensive model would otherwise look like from the client side.
func TestMaxPriceFiltersTheCombosExpensiveMember(t *testing.T) {
	env := newEnv(t)

	overCap := env.NewUpstream(t, chatCompletionResponder())
	underCap := env.NewUpstream(t, chatCompletionResponder())

	env.AddConnection(t, "conn-openai", "openai", "OpenAI Account", overCap, "sk-openai")
	env.AddConnection(t, "conn-deepseek", "deepseek", "DeepSeek Account", underCap, "sk-deepseek")
	env.AddCombo(t, "combo-1", "resilient", []string{"openai/gpt-5", "deepseek/deepseek-chat"})

	// gpt-5 is 1.25/10, deepseek-chat is 0.14/0.28: a $1 input ceiling
	// leaves only the deepseek member.
	res := env.Post(t, "/v1/chat/completions", providerPrefsBody("resilient", map[string]any{
		"max_price": maxPricePrefs(ptrTo(1.0), nil),
	}))
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}
	if got := overCap.Count(); got != 0 {
		t.Errorf("over-cap upstream received %d requests, want 0 — the ceiling must remove the member, not demote it", got)
	}
	if got := underCap.Count(); got != 1 {
		t.Fatalf("under-cap upstream received %d requests, want 1", got)
	}
	if got := underCap.Last(t).Model(t); got != "deepseek-chat" {
		t.Errorf("serving model = %q, want the combo's deepseek member", got)
	}
}

// TestMaxPriceRejectsAnExpensiveSingleModel pins the single-model half: a
// request whose one model is over its own ceiling is a 400 naming the cap,
// never a silent route to the model the client called too expensive.
func TestMaxPriceRejectsAnExpensiveSingleModel(t *testing.T) {
	env := newEnv(t)

	upstream := env.NewUpstream(t, chatCompletionResponder())
	env.AddConnection(t, "conn-openai", "openai", "OpenAI Account", upstream, "sk-openai")

	res := env.Post(t, "/v1/chat/completions", providerPrefsBody("openai/gpt-5", map[string]any{
		"max_price": maxPricePrefs(ptrTo(1.0), nil),
	}))
	if res.Status != http.StatusBadRequest {
		t.Fatalf("POST /v1/chat/completions = %d, want 400 (body: %s)", res.Status, truncate(res.Body))
	}
	if msg := res.ErrorMessage(t); msg == "" {
		t.Error("error message is empty, want the price-ceiling reason")
	} else if !strings.Contains(msg, "max_price") {
		t.Errorf("error message %q does not name the ceiling", msg)
	}
	if got := upstream.Count(); got != 0 {
		t.Errorf("over-cap upstream received %d requests, want 0", got)
	}
}

// TestMaxPriceAcceptsASingleModelUnderTheCeiling is the control that keeps
// the test above honest: the same lane, the same model, a ceiling it fits
// under must still be served normally.
func TestMaxPriceAcceptsASingleModelUnderTheCeiling(t *testing.T) {
	env := newEnv(t)

	upstream := env.NewUpstream(t, chatCompletionResponder())
	env.AddConnection(t, "conn-openai", "openai", "OpenAI Account", upstream, "sk-openai")

	res := env.Post(t, "/v1/chat/completions", providerPrefsBody("openai/gpt-5", map[string]any{
		"max_price": maxPricePrefs(ptrTo(2.0), ptrTo(20.0)),
	}))
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}
	if got := upstream.Count(); got != 1 {
		t.Errorf("upstream received %d requests, want 1", got)
	}
	if got := upstream.Last(t).Model(t); got != "gpt-5" {
		t.Errorf("serving model = %q, want gpt-5", got)
	}
}

// TestMaxPriceRefusesAModelItCannotPrice pins the fail-closed half: the
// gateway has no price row for the llama id, so a request under a ceiling
// that cannot be checked is refused rather than waved through. A ceiling
// that skipped unpriced candidates would be a ceiling only when prices exist.
func TestMaxPriceRefusesAModelItCannotPrice(t *testing.T) {
	env := newEnv(t)

	upstream := env.NewUpstream(t, chatCompletionResponder())
	env.AddConnection(t, "conn-groq", "groq", "Groq Account", upstream, "sk-groq")

	res := env.Post(t, "/v1/chat/completions", providerPrefsBody("groq/llama-3.3-70b-versatile", map[string]any{
		"max_price": maxPricePrefs(ptrTo(100.0), nil),
	}))
	if res.Status != http.StatusBadRequest {
		t.Fatalf("POST /v1/chat/completions = %d, want 400 (body: %s)", res.Status, truncate(res.Body))
	}
	if got := upstream.Count(); got != 0 {
		t.Errorf("unpriced upstream received %d requests, want 0 — a ceiling that cannot be checked is not a ceiling", got)
	}
}

// TestMaxPriceEmptyObjectCostsNothing is the inert case: an object with no
// axis in it must leave the request on exactly its historical path, which
// same-model serving through an unarmed object proves.
func TestMaxPriceEmptyObjectCostsNothing(t *testing.T) {
	env := newEnv(t)

	upstream := env.NewUpstream(t, chatCompletionResponder())
	env.AddConnection(t, "conn-groq", "groq", "Groq Account", upstream, "sk-groq")

	res := env.Post(t, "/v1/chat/completions", providerPrefsBody("groq/llama-3.3-70b-versatile", map[string]any{
		"max_price": map[string]any{},
	}))
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions with an empty ceiling = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}
	if got := upstream.Count(); got != 1 {
		t.Errorf("upstream received %d requests, want 1", got)
	}
}
