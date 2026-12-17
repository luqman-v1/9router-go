//go:build integration

package integration

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
)

// tagBudgetEnv boots a gateway with one deepseek connection that declares the
// tag (a tagged request routes only to connections carrying it, issue #2677)
// and a $1 monthly ceiling on tag "team-a", the shape every test below reads
// against.
func tagBudgetEnv(t *testing.T) *Env {
	t.Helper()
	env := newEnv(t)
	upstream := env.NewUpstream(t, chatCompletionResponder())
	if err := env.Repo.CreateProviderConnectionFull(context.Background(), "conn-tag-budget", "deepseek", "apikey",
		"DeepSeek Tag Budget", nil,
		fmt.Sprintf(`{"apiKey":"sk-upstream","baseUrl":%q,"providerSpecificData":{"tags":["team-a"]}}`, upstream.URL+"/chat/completions")); err != nil {
		t.Fatalf("create tagged connection: %v", err)
	}
	if err := env.Repo.UpdateSettingsRaw(map[string]any{
		"tagBudgets": map[string]any{
			"team-a": map[string]any{"limitMicros": 1_000_000, "period": "monthly"},
		},
	}); err != nil {
		t.Fatalf("seed tagBudgets settings: %v", err)
	}
	return env
}

func tagBudgetBody() map[string]any {
	body := ChatBody("deepseek/deepseek-chat", false)
	body["metadata"] = map[string]any{"tags": []any{"team-a"}}
	return body
}

// TestTagBudgetRefusesExhaustedTag drives the real router: a request tagged
// into a cost center whose spend has reached its ceiling is answered 402 with
// the key budget's header vocabulary before any upstream call is made.
func TestTagBudgetRefusesExhaustedTag(t *testing.T) {
	env := tagBudgetEnv(t)

	if err := env.Repo.CreateApiKey("tag-budget-key", "sk-tagbud...0001", "Tag Budget Key", ""); err != nil {
		t.Fatalf("seed api key: %v", err)
	}
	// One turn already recorded for tag team-a that costs $2 — the tag is
	// over its $1 ceiling before this request.
	if err := env.Repo.WriteUsageBundle(db.UsageBundleWrite{
		Provider: "deepseek", Model: "deepseek-chat", ConnectionID: "conn-tag-budget",
		APIKey: "sk-upstream", Endpoint: "/v1/chat/completions",
		PromptTokens: 1000, CompletionTkns: 500, Cost: 2.0, Status: "success",
		TotalTokens: 1500, Meta: "{}", TokensJSON: "{}",
		ClientKey: handlerutil.MaskAPIKey("sk-tagbud...0001"), Tags: "team-a",
	}); err != nil {
		t.Fatalf("seed usage history: %v", err)
	}

	res := env.Post(t, "/v1/chat/completions", tagBudgetBody(), WithAPIKey("sk-tagbud...0001"))
	if res.Status != http.StatusPaymentRequired {
		t.Fatalf("status = %d, want 402 (body: %s)", res.Status, truncate(res.Body))
	}
	if got := res.Header.Get("X-Budget-Limit"); got != "1.00" {
		t.Errorf("X-Budget-Limit = %q, want 1.00", got)
	}
	if got := res.Header.Get("X-Budget-Spent"); got != "2.00" {
		t.Errorf("X-Budget-Spent = %q, want 2.00", got)
	}
}

// TestTagBudgetChargesSpendToTheRequestTags is the attribution half: a
// served tagged turn lands in the ledger under its tag, so the NEXT request
// measures against real spend, and no other tag can see it.
func TestTagBudgetChargesSpendToTheRequestTags(t *testing.T) {
	env := tagBudgetEnv(t)

	if err := env.Repo.CreateApiKey("tag-attrib-key", "sk-tagbud...0002", "Tag Attribution Key", ""); err != nil {
		t.Fatalf("seed api key: %v", err)
	}
	res := env.Post(t, "/v1/chat/completions", tagBudgetBody(), WithAPIKey("sk-tagbud...0002"))
	if res.Status != http.StatusOK {
		t.Fatalf("first tagged request status = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}

	ctx := context.Background()
	spent, err := env.Repo.SpendForKeyTagSince(ctx, "sk-tagbud...0002", "team-a", "")
	if err != nil {
		t.Fatalf("SpendForKeyTagSince: %v", err)
	}
	if spent.Tokens <= 0 {
		t.Fatalf("served turn attributed %d tokens to team-a, want the turn's tokens on the tag", spent.Tokens)
	}
	untagged, err := env.Repo.SpendForKeyTagSince(ctx, "sk-tagbud...0002", "team-z", "")
	if err != nil {
		t.Fatalf("SpendForKeyTagSince(other tag): %v", err)
	}
	if untagged.Tokens != 0 || untagged.Micros != 0 {
		t.Fatalf("tag team-z measured %+v, want zero — spend leaked across tags", untagged)
	}
}

// TestTagBudgetInheritsTheKeyDefaultTag pins LiteLLM's inheritance: a key
// with a default tag carries every request it makes under that tag, so a
// request with no metadata.tags of its own still measures — and still
// refuses — against the key's cost center.
func TestTagBudgetInheritsTheKeyDefaultTag(t *testing.T) {
	env := tagBudgetEnv(t)

	if err := env.Repo.CreateApiKey("tag-inherit-key", "sk-tagbud...0003", "Tag Inherit Key", ""); err != nil {
		t.Fatalf("seed api key: %v", err)
	}
	if err := env.Repo.SetApiKeyDefaultTag("tag-inherit-key", "team-a"); err != nil {
		t.Fatalf("SetApiKeyDefaultTag: %v", err)
	}
	if err := env.Repo.WriteUsageBundle(db.UsageBundleWrite{
		Provider: "deepseek", Model: "deepseek-chat", ConnectionID: "conn-tag-budget",
		APIKey: "sk-upstream", Endpoint: "/v1/chat/completions",
		PromptTokens: 1000, CompletionTkns: 500, Cost: 2.0, Status: "success",
		TotalTokens: 1500, Meta: "{}", TokensJSON: "{}",
		ClientKey: handlerutil.MaskAPIKey("sk-tagbud...0003"), Tags: "team-a",
	}); err != nil {
		t.Fatalf("seed usage history: %v", err)
	}

	// No metadata.tags on the request: the key's default tag still gates it.
	res := env.Post(t, "/v1/chat/completions", ChatBody("deepseek/deepseek-chat", false), WithAPIKey("sk-tagbud...0003"))
	if res.Status != http.StatusPaymentRequired {
		t.Fatalf("status = %d, want 402 via the key's default tag (body: %s)", res.Status, truncate(res.Body))
	}
}

// TestTagBudgetLeavesUntaggedRequestsAlone pins the backward-compat
// contract: with tag budgets configured, a request that carries no tags and
// a key with no default tag is served exactly as before.
func TestTagBudgetLeavesUntaggedRequestsAlone(t *testing.T) {
	env := tagBudgetEnv(t)

	if err := env.Repo.CreateApiKey("tag-plain-key", "sk-tagbud...0004", "Tag Plain Key", ""); err != nil {
		t.Fatalf("seed api key: %v", err)
	}
	res := env.Post(t, "/v1/chat/completions", ChatBody("deepseek/deepseek-chat", false), WithAPIKey("sk-tagbud...0004"))
	if res.Status != http.StatusOK {
		t.Fatalf("untagged request status = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}
}
