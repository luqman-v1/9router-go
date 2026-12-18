package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/models"
)

func modelsAPIKeyForTest(raw string) *models.APIKey {
	return &models.APIKey{ID: "k1", Key: raw, IsActive: 1}
}

// seedModelBudgetLedger writes one served row under the masked client key so
// the gate's ledger read has spend to measure.
func seedModelBudgetLedger(t *testing.T, repo *db.Repo, raw, model string, cost float64) {
	t.Helper()
	if err := repo.WriteUsageBundle(db.UsageBundleWrite{
		Provider: "deepseek", Model: model, ConnectionID: "c1",
		APIKey: "sk-upstream", Endpoint: "/v1/chat/completions",
		PromptTokens: 10, CompletionTkns: 5, Cost: cost, Status: "success",
		TotalTokens: 15, Meta: "{}", TokensJSON: "{}",
		ClientKey: handlerutil.MaskAPIKey(raw),
	}); err != nil {
		t.Fatalf("seed ledger row: %v", err)
	}
}

// seedModelBudgetSettings arms one ceiling per entry through the real
// settings write the dashboard uses.
func seedModelBudgetSettings(t *testing.T, repo *db.Repo, entries map[string]any) {
	t.Helper()
	if err := repo.UpdateSettingsRaw(map[string]any{"modelBudgets": entries}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
}

// TestModelBudgetGateRefusesExhaustedModel pins the gate's verdict through
// the real settings read and the real ledger (issue #2718): a model whose
// spend has reached its ceiling is refused 402 with the key budget's header
// vocabulary.
func TestModelBudgetGateRefusesExhaustedModel(t *testing.T) {
	_, repo, c := setupFailClosedTestDB(t)
	defer c()

	raw := "sk-mbgate...0001"
	seedModelBudgetLedger(t, repo, raw, "deepseek-chat", 2.0)
	seedModelBudgetSettings(t, repo, map[string]any{
		"deepseek-chat": map[string]any{"limitMicros": float64(1_000_000), "period": "monthly"},
	})

	h := NewChatHandler(repo)
	key := modelsAPIKeyForTest(raw)
	ctx := tagBudgetGateCtx(context.Background(), nil, key)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	rec := httptest.NewRecorder()

	info := &shared.ModelInfo{Provider: "deepseek", Model: "deepseek-chat"}
	if !h.enforceModelBudget(rec, req, ctx, info, "deepseek-chat") {
		t.Fatal("model at its ceiling must refuse the request")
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

// TestModelBudgetGateMatchesTheLiteLLMRule pins entry matching: an entry for
// a bare model covers the provider-prefixed spelling a client sent, a glob
// entry covers its family, and an exact entry outranks a glob one.
func TestModelBudgetGateMatchesTheLiteLLMRule(t *testing.T) {
	_, repo, c := setupFailClosedTestDB(t)
	defer c()

	raw := "sk-mbgate...0002"
	seedModelBudgetLedger(t, repo, raw, "claude-opus-5", 2.0)
	seedModelBudgetSettings(t, repo, map[string]any{
		"claude-opus-5": map[string]any{"limitMicros": float64(1_000_000), "period": "monthly"},
		"deepseek-*":    map[string]any{"limitMicros": float64(1_000_000), "period": "monthly"},
	})

	h := NewChatHandler(repo)
	key := modelsAPIKeyForTest(raw)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

	// The prefix rule: the client asked for anthropic/claude-opus-5, the
	// resolver stripped the provider, and the bare entry still binds it.
	ctx := tagBudgetGateCtx(context.Background(), nil, key)
	rec := httptest.NewRecorder()
	info := &shared.ModelInfo{Provider: "anthropic", Model: "claude-opus-5"}
	if !h.enforceModelBudget(rec, req, ctx, info, "anthropic/claude-opus-5") {
		t.Fatal("prefixed request must be bound by the bare-model entry")
	}
	if rec.Code != http.StatusPaymentRequired {
		t.Fatalf("status = %d, want 402", rec.Code)
	}

	// The glob rule: an entry naming a family binds a member that has no
	// exact entry of its own.
	seedModelBudgetLedger(t, repo, raw, "deepseek-chat", 2.0)
	ctx = tagBudgetGateCtx(context.Background(), nil, key)
	rec = httptest.NewRecorder()
	info = &shared.ModelInfo{Provider: "deepseek", Model: "deepseek-chat"}
	if !h.enforceModelBudget(rec, req, ctx, info, "deepseek-chat") {
		t.Fatal("glob entry must bind its family's member")
	}
	if rec.Code != http.StatusPaymentRequired {
		t.Fatalf("status = %d, want 402", rec.Code)
	}
}

// TestModelBudgetGateExactEntryOutranksTheGlob pins LiteLLM's specificity
// rule: when an exact entry and a glob both match, the exact one's ceiling is
// the one enforced.
func TestModelBudgetGateExactEntryOutranksTheGlob(t *testing.T) {
	_, repo, c := setupFailClosedTestDB(t)
	defer c()

	raw := "sk-mbgate...0003"
	seedModelBudgetLedger(t, repo, raw, "deepseek-chat", 2.0)
	seedModelBudgetSettings(t, repo, map[string]any{
		"deepseek-chat": map[string]any{"limitMicros": float64(1_000_000), "period": "monthly"},
		"deepseek-*":    map[string]any{"limitMicros": float64(100_000_000), "period": "monthly"},
	})

	h := NewChatHandler(repo)
	key := modelsAPIKeyForTest(raw)
	ctx := tagBudgetGateCtx(context.Background(), nil, key)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	rec := httptest.NewRecorder()

	info := &shared.ModelInfo{Provider: "deepseek", Model: "deepseek-chat"}
	if !h.enforceModelBudget(rec, req, ctx, info, "deepseek-chat") {
		t.Fatal("exact ceiling reached, the request must refuse")
	}
	if got := rec.Header().Get("X-Budget-Limit"); got != "1.00" {
		t.Fatalf("X-Budget-Limit = %q, want the exact entry's 1.00, not the glob's 100.00", got)
	}
}

// TestModelBudgetGateInertWithoutAMatch pins the pass-through shapes: a model
// no entry names, an unconfigured settings row, a keyless caller and a combo
// resolution are all admitted — existing behavior byte-identical for every
// caller that never opted in.
func TestModelBudgetGateInertWithoutAMatch(t *testing.T) {
	_, repo, c := setupFailClosedTestDB(t)
	defer c()

	raw := "sk-mbgate...0004"
	seedModelBudgetLedger(t, repo, raw, "deepseek-chat", 2.0)
	seedModelBudgetSettings(t, repo, map[string]any{
		"gpt-4o": map[string]any{"limitMicros": float64(1_000_000), "period": "monthly"},
	})

	h := NewChatHandler(repo)
	key := modelsAPIKeyForTest(raw)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

	cases := []struct {
		name     string
		ctx      context.Context
		info     *shared.ModelInfo
		model    string
		settings bool
	}{
		{"unconfigured_model", tagBudgetGateCtx(context.Background(), nil, key), &shared.ModelInfo{Provider: "deepseek", Model: "deepseek-chat"}, "deepseek-chat", true},
		{"keyless_caller", tagBudgetGateCtx(context.Background(), nil, nil), &shared.ModelInfo{Provider: "deepseek", Model: "deepseek-chat"}, "deepseek-chat", true},
		{"combo_resolution", tagBudgetGateCtx(context.Background(), nil, key), &shared.ModelInfo{Provider: "deepseek", Model: "deepseek-chat", ComboModels: []string{"deepseek/deepseek-chat"}}, "combo", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !tc.settings {
				seedModelBudgetSettings(t, repo, map[string]any{})
			}
			rec := httptest.NewRecorder()
			if h.enforceModelBudget(rec, req, tc.ctx, tc.info, tc.model) {
				t.Fatalf("%s: gate refused, want admission", tc.name)
			}
			if rec.Code != http.StatusOK {
				t.Fatalf("%s: status = %d, want the untouched 200 recorder", tc.name, rec.Code)
			}
		})
	}

	// A settings row with no model budgets leaves every request alone.
	seedModelBudgetSettings(t, repo, map[string]any{})
	rec := httptest.NewRecorder()
	if h.enforceModelBudget(rec, req, tagBudgetGateCtx(context.Background(), nil, key), &shared.ModelInfo{Provider: "deepseek", Model: "deepseek-chat"}, "deepseek-chat") {
		t.Fatal("empty modelBudgets must be inert")
	}
}
