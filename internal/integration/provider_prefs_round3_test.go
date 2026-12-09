//go:build integration

package integration

import (
	"net/http"
	"strings"
	"testing"

	json "encoding/json/v2"

	"9router/proxy/internal/db"
)

// imageBody is a chat request whose current turn carries an image, which is
// what arms the capacity adapter pool.
func imageBody(model string) map[string]any {
	return map[string]any{
		"model":  model,
		"stream": false,
		"messages": []map[string]any{
			{
				"role": "user",
				"content": []map[string]any{
					{"type": "text", "text": "what is in this picture?"},
					{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,AAAA"}},
				},
			},
		},
	}
}

// TestProviderPreferencesCoverTheCapacityAdapter pins the fail-closed half
// of the contract for the adapter pool: when no combo member can serve the
// request's modality the pool injects a capable model from another
// provider, and that injected entry is an escape hatch an `ignore`d
// provider would otherwise walk through. The excluded pool provider must
// receive nothing; the combo's own members serve the turn.
func TestProviderPreferencesCoverTheCapacityAdapter(t *testing.T) {
	env := newEnv(t)

	own := env.NewUpstream(t, chatCompletionResponder())
	pool := env.NewUpstream(t, chatCompletionResponder())

	env.AddConnection(t, "conn-deepseek", "deepseek", "Text Only Account", own, "sk-own")
	env.AddConnection(t, "conn-pool", "openai", "Pool Vision Account", pool, "sk-pool")
	env.AddCombo(t, "combo-1", "text-only-duo", []string{"deepseek/deepseek-chat", "groq/llama-3.3-70b-versatile"})
	// Arm the vision pool (the default entry enables the pool with an empty
	// list, which injects nothing) with a vision-capable model on a
	// provider outside the combo, on a plain OpenAI-compatible executor.
	if err := env.Repo.UpdateSettingsRaw(map[string]any{
		"capacityAdapter": map[string]any{
			"vision": map[string]any{"enabled": true, "models": []string{"openai/gpt-4o"}},
		},
	}); err != nil {
		t.Fatalf("arm capacity adapter pool: %v", err)
	}

	// Steer the pool's provider away and send a request only the pool can
	// serve. The adapter still injects it, and the filter must drop it.
	res := env.Post(t, "/v1/chat/completions", withPrefs(imageBody("text-only-duo"),
		map[string]any{"ignore": []string{"openai"}}))
	if res.Status != http.StatusOK {
		t.Fatalf("POST with the pool provider excluded = %d, want 200 from the combo's own members (body: %s)",
			res.Status, truncate(res.Body))
	}
	if got := pool.Count(); got != 0 {
		t.Errorf("excluded pool upstream received %d requests, want 0 — the adapter injection bypassed the steer", got)
	}
	if got := own.Count(); got != 1 {
		t.Errorf("combo member upstream received %d requests, want 1", got)
	}

	// The same request with no steer still uses the pool: the filter is the
	// steer's, not the feature's, so an unsteered request is unchanged.
	res = env.Post(t, "/v1/chat/completions", imageBody("text-only-duo"))
	if res.Status != http.StatusOK {
		t.Fatalf("unsteered image POST = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}
	if got := pool.Count(); got != 1 {
		t.Errorf("unsteered request did not use the capacity pool: pool received %d, want 1", got)
	}
}

// TestProviderPreferencesOrderBeatsTheComboStrategy pins the ordering half
// against the strategy: a round-robin combo is free to rank its members by
// its own rotation, and the request-level order must still be the
// highest-priority rule — the ordered provider is tried first on every
// request, not just when the rotation happens to agree.
func TestProviderPreferencesOrderBeatsTheComboStrategy(t *testing.T) {
	env := newEnv(t)

	deepseek := env.NewUpstream(t, chatCompletionResponder())
	groq := env.NewUpstream(t, chatCompletionResponder())
	env.AddConnection(t, "conn-deepseek", "deepseek", "DeepSeek Account", deepseek, "sk-deepseek")
	env.AddConnection(t, "conn-groq", "groq", "Groq Account", groq, "sk-groq")

	// Round-robin directly (AddCombo hardcodes fallback): the strategy's
	// own ranking is applied before the steer's reorder.
	encoded, err := json.Marshal([]string{"deepseek/deepseek-chat", "groq/llama-3.3-70b-versatile"})
	if err != nil {
		t.Fatalf("encode combo models: %v", err)
	}
	if err := env.Repo.CreateCombo("combo-1", "rotating", "llm", string(encoded), "round-robin", ""); err != nil {
		t.Fatalf("create round-robin combo: %v", err)
	}

	for i := 0; i < 3; i++ {
		res := env.Post(t, "/v1/chat/completions", providerPrefsBody("rotating", map[string]any{"order": []string{"groq"}}))
		if res.Status != http.StatusOK {
			t.Fatalf("POST %d = %d, want 200 (body: %s)", i, res.Status, truncate(res.Body))
		}
	}
	if got := groq.Count(); got != 3 {
		t.Errorf("ordered provider received %d requests over 3 turns, want 3 — the strategy's rotation overrode the request order", got)
	}
	if got := deepseek.Count(); got != 0 {
		t.Errorf("non-listed provider received %d requests, want 0 while the ordered provider was healthy", got)
	}
}

// TestProviderPreferencesOnTheResponsesLane covers the lane the earlier
// rounds left untested: the provider object must steer the Responses route
// and must not survive into the body forwarded upstream.
func TestProviderPreferencesOnTheResponsesLane(t *testing.T) {
	env := newEnv(t)

	excluded := env.NewUpstream(t, chatCompletionResponder())
	kept := env.NewUpstream(t, chatCompletionResponder())
	env.AddConnection(t, "conn-deepseek", "deepseek", "DeepSeek Account", excluded, "sk-deepseek")
	env.AddConnection(t, "conn-groq", "groq", "Groq Account", kept, "sk-groq")
	env.AddCombo(t, "combo-1", "resilient", []string{"deepseek/deepseek-chat", "groq/llama-3.3-70b-versatile"})

	body := map[string]any{
		"model":    "resilient",
		"stream":   false,
		"input":    "Summarize the Go memory model.",
		"provider": map[string]any{"ignore": []string{"deepseek"}},
	}
	res := env.Post(t, "/v1/responses", body)
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/responses with a steer = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}
	if got := excluded.Count(); got != 0 {
		t.Errorf("excluded upstream received %d requests on the responses lane, want 0", got)
	}
	if got := kept.Count(); got != 1 {
		t.Fatalf("kept upstream received %d requests, want 1", got)
	}
	sent := string(kept.Last(t).Body)
	if strings.Contains(sent, "provider") {
		t.Errorf("forwarded body carries the client-only provider field: %s", truncate([]byte(sent)))
	}

	// And the fail-closed half on this lane: a steer that excludes the only
	// provider is a 400, never a silent route to the excluded one.
	res = env.Post(t, "/v1/responses", map[string]any{
		"model":    "deepseek/deepseek-chat",
		"stream":   false,
		"input":    "hi",
		"provider": map[string]any{"only": []string{"groq"}},
	})
	if res.Status != http.StatusBadRequest {
		t.Fatalf("responses POST with an excluded single provider = %d, want 400 (body: %s)", res.Status, truncate(res.Body))
	}
}

// withPrefs attaches a provider object to a body map.
func withPrefs(body map[string]any, prefs map[string]any) map[string]any {
	body["provider"] = prefs
	return body
}

// TestProviderPreferencesCoverFallbackCombos pins the last escape hatch: a
// configured fallback combo runs after the primary exhausts, and its
// freshly flattened members never passed the request's steer. An excluded
// provider must not become reachable through that recursion.
func TestProviderPreferencesCoverFallbackCombos(t *testing.T) {
	env := newEnv(t)

	primary := env.NewUpstream(t, JSONResponder(http.StatusServiceUnavailable,
		`{"error":{"message":"primary down","type":"server_error"}}`))
	fallback := env.NewUpstream(t, chatCompletionResponder())

	env.AddConnection(t, "conn-deepseek", "deepseek", "Primary Account", primary, "sk-deepseek")
	env.AddConnection(t, "conn-openai", "openai", "Fallback Account", fallback, "sk-openai")
	env.AddCombo(t, "combo-p", "primary-combo", []string{"deepseek/deepseek-chat"})
	env.AddCombo(t, "combo-f", "fallback-combo", []string{"openai/gpt-4o"})
	if err := env.Repo.SetComboStrategy("primary-combo", db.ComboStrategy{
		Strategy:       "fallback",
		FallbackCombos: []string{"fallback-combo"},
	}); err != nil {
		t.Fatalf("set combo strategy: %v", err)
	}

	// Control: unsteered, the primary fails and the fallback serves.
	res := env.Post(t, "/v1/chat/completions", ChatBody("primary-combo", false))
	if res.Status != http.StatusOK {
		t.Fatalf("unsteered request = %d, want 200 from the fallback combo (body: %s)", res.Status, truncate(res.Body))
	}
	if got := fallback.Count(); got != 1 {
		t.Fatalf("fallback upstream received %d requests, want 1", got)
	}

	// Steered: the fallback's only provider is excluded, so the fallback
	// combo is skipped and the request ends in the primary's failure —
	// never served by the excluded provider. The terminal status is the
	// combo's failure mapping (the primary's 503 can surface as 429 once
	// the loop marks its provider unavailable); the invariant is that it
	// is a failure, not the excluded provider's answer.
	res = env.Post(t, "/v1/chat/completions", providerPrefsBody("primary-combo",
		map[string]any{"ignore": []string{"openai"}}))
	if res.Status == http.StatusOK {
		t.Fatalf("steered request was served (200) — the fallback combo bypassed the steer (body: %s)", truncate(res.Body))
	}
	if got := fallback.Count(); got != 1 {
		t.Errorf("excluded fallback upstream received %d requests total, want 1 — the fallback combo bypassed the steer", got)
	}
}
