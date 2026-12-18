package db

import (
	"context"
	"testing"
	"time"

	"9router/proxy/internal/handlerutil"
)

// writeModelUsage lands one ledger row through the bundle writer, the path
// the request path uses, so the per-model read tests exercise exactly the
// shape the engine will be served.
func writeModelUsage(t *testing.T, r *Repo, clientKey, model string, cost float64) {
	t.Helper()
	if err := r.WriteUsageBundle(UsageBundleWrite{
		Provider: "deepseek", Model: model, ConnectionID: "c1",
		APIKey: "sk-upstream", Endpoint: "/v1/chat/completions",
		PromptTokens: 10, CompletionTkns: 5, Cost: cost, Status: "success",
		TotalTokens: 15, Meta: "{}", TokensJSON: "{}",
		ClientKey: clientKey,
	}); err != nil {
		t.Fatalf("WriteUsageBundle: %v", err)
	}
}

// TestSpendForModelSinceAttributesByModel pins the per-model ledger read
// (issue #2718): only the rows that name one of the model's ledger spellings
// count, another model's rows stay out of the sum, and another key's rows
// never count.
func TestSpendForModelSinceAttributesByModel(t *testing.T) {
	r := openEphemeralSchemaDB(t)
	ctx := context.Background()
	raw := "sk-modelbud...0001"
	masked := handlerutil.MaskAPIKey(raw)

	writeModelUsage(t, r, masked, "deepseek-chat", 2.0)
	writeModelUsage(t, r, masked, "deepseek/deepseek-chat", 0.5)
	writeModelUsage(t, r, masked, "deepseek-reasoner", 1.0)
	writeModelUsage(t, r, "sk-other", "deepseek-chat", 7.0)

	for _, tc := range []struct {
		models []string
		micros int64
	}{
		{[]string{"deepseek-chat", "deepseek/deepseek-chat"}, 2_500_000},
		{[]string{"deepseek-chat"}, 2_000_000},
		{[]string{"gpt-4o", "openai/gpt-4o"}, 0},
	} {
		s, err := r.SpendForModelSince(ctx, raw, tc.models, "")
		if err != nil {
			t.Fatalf("SpendForModelSince(%v): %v", tc.models, err)
		}
		if s.Micros != tc.micros {
			t.Errorf("models %v spend = %d micros, want %d", tc.models, s.Micros, tc.micros)
		}
	}
}

// TestSpendForModelSinceHonorsTheWindowFloor pins the timestamp floor: the
// same Since argument the key-budget read takes bounds the per-model read,
// which is what makes the budgetPeriod windows mean one thing.
func TestSpendForModelSinceHonorsTheWindowFloor(t *testing.T) {
	r := openEphemeralSchemaDB(t)
	raw := "sk-modelbud...0002"
	writeModelUsage(t, r, handlerutil.MaskAPIKey(raw), "deepseek-chat", 1.0)

	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	s, err := r.SpendForModelSince(context.Background(), raw, []string{"deepseek-chat"}, future)
	if err != nil {
		t.Fatalf("SpendForModelSince: %v", err)
	}
	if s.Micros != 0 || s.Tokens != 0 {
		t.Fatalf("spend past the floor = %+v, want zero", s)
	}
}

// TestModelBudgetsSettingsParse pins the settings surface: a modelBudgets
// object in the settings row parses into the typed map, an absent one parses
// as nil, and a malformed entry is dropped rather than arming a
// half-configured ceiling.
func TestModelBudgetsSettingsParse(t *testing.T) {
	r := openEphemeralSchemaDB(t)

	s := r.SettingsSharedForRequest(context.Background())
	if s == nil {
		t.Fatal("no settings row resolved")
	}
	if len(s.ModelBudgets) != 0 {
		t.Fatalf("default ModelBudgets = %+v, want none", s.ModelBudgets)
	}

	if err := r.UpdateSettingsRaw(map[string]any{
		"modelBudgets": map[string]any{
			"deepseek-chat": map[string]any{"limitMicros": float64(1_000_000), "period": "monthly"},
			"broken":        "not-an-object",
			"empty":         map[string]any{},
		},
	}); err != nil {
		t.Fatalf("UpdateSettingsRaw: %v", err)
	}
	s = r.SettingsSharedForRequest(context.Background())
	if s == nil {
		t.Fatal("no settings row after write")
	}
	if len(s.ModelBudgets) != 1 {
		t.Fatalf("parsed ModelBudgets = %+v, want exactly one armed entry", s.ModelBudgets)
	}
	cfg, ok := s.ModelBudgets["deepseek-chat"]
	if !ok || cfg.LimitMicros != 1_000_000 || cfg.Period != "monthly" {
		t.Fatalf("deepseek-chat config = %+v, want 1000000/monthly", cfg)
	}
}
