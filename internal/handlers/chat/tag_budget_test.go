package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/models"
)

// tagBudgetGateCtx assembles the context the gate reads on a real request:
// the request-settings holder, the parsed routing tags and the authenticated
// key, in the same wiring the handlers install.
func tagBudgetGateCtx(ctx context.Context, tags []string, key *models.APIKey) context.Context {
	ctx = db.WithRequestSettings(ctx)
	if len(tags) > 0 {
		ctx = withRoutingTags(ctx, requestRoutingTags{tags: tags})
	}
	if key != nil {
		ctx = context.WithValue(ctx, middleware.ApiKeyContextKey, key)
	}
	return ctx
}

// TestEffectiveTagBudgetTagsMergesKeyDefault pins the inheritance rule: the
// request's parsed tags and the key's default tag form one set, normalized
// through the one parser (trimmed, lowercased, deduped first-seen), so a key
// tag cannot double-charge because the request also spelled it.
func TestEffectiveTagBudgetTagsMergesKeyDefault(t *testing.T) {
	ctx := tagBudgetGateCtx(context.Background(),
		[]string{"req-a", "team-a"},
		&models.APIKey{ID: "k1", Key: "sk-tb...m1", DefaultTag: " Team-A "})
	got := effectiveTagBudgetTags(ctx)
	if len(got) != 2 || got[0] != "req-a" || got[1] != "team-a" {
		t.Fatalf("merged tags = %v, want [req-a team-a]", got)
	}

	// A key with no default leaves the request tags alone; an untagged
	// request with a default inherits it; neither present means no tags.
	ctx = tagBudgetGateCtx(context.Background(), []string{"req-a"}, &models.APIKey{ID: "k1"})
	if got = effectiveTagBudgetTags(ctx); len(got) != 1 || got[0] != "req-a" {
		t.Fatalf("no-default tags = %v, want [req-a]", got)
	}
	ctx = tagBudgetGateCtx(context.Background(), nil, &models.APIKey{ID: "k1", DefaultTag: "team-b"})
	if got = effectiveTagBudgetTags(ctx); len(got) != 1 || got[0] != "team-b" {
		t.Fatalf("inherited tags = %v, want [team-b]", got)
	}
	ctx = tagBudgetGateCtx(context.Background(), nil, &models.APIKey{ID: "k1"})
	if got = effectiveTagBudgetTags(ctx); len(got) != 0 {
		t.Fatalf("untagged, no default = %v, want none", got)
	}
}

// TestTagBudgetGateRefusesExhaustedTag pins the gate's verdict through the
// real settings read and the real ledger: a tag whose spend has reached its
// configured ceiling is refused 402 with the key budget's header vocabulary,
// and a refusal names the tag.
func TestTagBudgetGateRefusesExhaustedTag(t *testing.T) {
	_, repo, c := setupFailClosedTestDB(t)
	defer c()

	raw := "sk-tbgate...0001"
	masked := handlerutil.MaskAPIKey(raw)
	if err := repo.WriteUsageBundle(db.UsageBundleWrite{
		Provider: "deepseek", Model: "deepseek-chat", ConnectionID: "c1",
		APIKey: "sk-upstream", Endpoint: "/v1/chat/completions",
		PromptTokens: 10, CompletionTkns: 5, Cost: 2.0, Status: "success",
		TotalTokens: 15, Meta: "{}", TokensJSON: "{}",
		ClientKey: masked, Tags: "team-a",
	}); err != nil {
		t.Fatalf("seed ledger row: %v", err)
	}
	if err := repo.UpdateSettingsRaw(map[string]any{
		"tagBudgets": map[string]any{
			"team-a": map[string]any{"limitMicros": float64(1_000_000), "period": "monthly"},
		},
	}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}

	h := NewChatHandler(repo)
	key := &models.APIKey{ID: "k1", Key: raw, IsActive: 1}
	ctx := tagBudgetGateCtx(context.Background(), []string{"team-a"}, key)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	rec := httptest.NewRecorder()

	if !h.enforceTagBudget(rec, req, ctx) {
		t.Fatal("tag at its ceiling must refuse the request")
	}
	if rec.Code != http.StatusPaymentRequired {
		t.Fatalf("status = %d, want 402", rec.Code)
	}
	if got := rec.Header().Get("X-Budget-Limit"); got != "1.00" {
		t.Errorf("X-Budget-Limit = %q, want 1.00", got)
	}
	if got := rec.Header().Get("X-Budget-Spent"); got != "2.00" {
		t.Errorf("X-Budget-Spent = %q, want 2.00", got)
	}
}

// TestTagBudgetGateInertWithoutAMatch pins the pass-through shapes: a tag no
// budget names, an untagged request and a keyless caller are all admitted —
// existing behavior byte-identical for every caller that never opted in.
func TestTagBudgetGateInertWithoutAMatch(t *testing.T) {
	_, repo, c := setupFailClosedTestDB(t)
	defer c()

	if err := repo.UpdateSettingsRaw(map[string]any{
		"tagBudgets": map[string]any{
			"team-a": map[string]any{"limitMicros": float64(1_000_000), "period": "monthly"},
		},
	}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	h := NewChatHandler(repo)
	key := &models.APIKey{ID: "k1", Key: "sk-tbgate...0002", IsActive: 1}

	cases := []struct {
		name string
		tags []string
		key  *models.APIKey
	}{
		{"unconfigured_tag", []string{"other-tag"}, key},
		{"untagged_request", nil, key},
		{"keyless_caller", []string{"team-a"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := tagBudgetGateCtx(context.Background(), tc.tags, tc.key)
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			rec := httptest.NewRecorder()
			if h.enforceTagBudget(rec, req, ctx) {
				t.Fatalf("%s: gate refused, want admission", tc.name)
			}
			if rec.Code != http.StatusOK {
				t.Fatalf("%s: status = %d, want the untouched 200 recorder", tc.name, rec.Code)
			}
		})
	}
}
