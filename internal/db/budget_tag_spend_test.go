package db

import (
	"context"
	"testing"
	"time"

	"9router/proxy/internal/handlerutil"
)

// writeTaggedUsage lands one ledger row through the bundle writer, the path
// the request path uses, so the read tests exercise exactly the shape the
// engine will be served.
func writeTaggedUsage(t *testing.T, r *Repo, clientKey, tags string, cost float64) {
	t.Helper()
	if err := r.WriteUsageBundle(UsageBundleWrite{
		Provider: "deepseek", Model: "deepseek-chat", ConnectionID: "c1",
		APIKey: "sk-upstream", Endpoint: "/v1/chat/completions",
		PromptTokens: 10, CompletionTkns: 5, Cost: cost, Status: "success",
		TotalTokens: 15, Meta: "{}", TokensJSON: "{}",
		ClientKey: clientKey, Tags: tags,
	}); err != nil {
		t.Fatalf("WriteUsageBundle: %v", err)
	}
}

// TestSpendForKeyTagSinceAttributesByTag pins the tag-dimension ledger read:
// only the rows that name the tag count, an untagged row never counts for any
// tag, and another key's rows stay out of the sum.
func TestSpendForKeyTagSinceAttributesByTag(t *testing.T) {
	r := openEphemeralSchemaDB(t)
	ctx := context.Background()
	raw := "sk-tagbud...0001"
	masked := handlerutil.MaskAPIKey(raw)

	writeTaggedUsage(t, r, masked, "team-a", 2.0)
	writeTaggedUsage(t, r, masked, "team-a,team-b", 0.5)
	writeTaggedUsage(t, r, masked, "team-b", 1.0)
	writeTaggedUsage(t, r, masked, "", 9.0)
	writeTaggedUsage(t, r, "sk-other", "team-a", 7.0)

	for _, tc := range []struct {
		tag    string
		micros int64
	}{
		{"team-a", 2_500_000},
		{"team-b", 1_500_000},
		{"missing-tag", 0},
	} {
		s, err := r.SpendForKeyTagSince(ctx, raw, tc.tag, "")
		if err != nil {
			t.Fatalf("SpendForKeyTagSince(%q): %v", tc.tag, err)
		}
		if s.Micros != tc.micros {
			t.Errorf("tag %q spend = %d micros, want %d", tc.tag, s.Micros, tc.micros)
		}
	}
}

// TestSpendForKeyTagSinceNormalizesTheQueryTag pins the read-side
// normalization: the stored column is comma-joined normalized tags, and the
// query tag is normalized through the same shape, so an operator-spelled
// casing cannot silently measure a different tag.
func TestSpendForKeyTagSinceNormalizesTheQueryTag(t *testing.T) {
	r := openEphemeralSchemaDB(t)
	raw := "sk-tagbud...0002"
	writeTaggedUsage(t, r, handlerutil.MaskAPIKey(raw), "team-a", 1.0)

	s, err := r.SpendForKeyTagSince(context.Background(), raw, " Team-A ", "")
	if err != nil {
		t.Fatalf("SpendForKeyTagSince: %v", err)
	}
	if s.Micros != 1_000_000 {
		t.Fatalf("normalized tag spend = %d micros, want 1000000", s.Micros)
	}
}

// TestSpendForKeyTagSinceHonorsTheWindowFloor pins the timestamp floor: the
// same Since argument the key-budget read takes bounds the tag read, which is
// what makes the budgetPeriod windows mean one thing.
func TestSpendForKeyTagSinceHonorsTheWindowFloor(t *testing.T) {
	r := openEphemeralSchemaDB(t)
	raw := "sk-tagbud...0003"
	writeTaggedUsage(t, r, handlerutil.MaskAPIKey(raw), "team-a", 1.0)

	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	s, err := r.SpendForKeyTagSince(context.Background(), raw, "team-a", future)
	if err != nil {
		t.Fatalf("SpendForKeyTagSince: %v", err)
	}
	if s.Micros != 0 || s.Tokens != 0 {
		t.Fatalf("spend past the floor = %+v, want zero", s)
	}
}

// TestApiKeyDefaultTagRoundTrip proves the per-key default tag survives a
// write and a read through the shared column list, and that a fresh key reads
// it empty (no inherited tag).
func TestApiKeyDefaultTagRoundTrip(t *testing.T) {
	r := openEphemeralSchemaDB(t)

	if err := r.CreateApiKey("k-tag", "sk-tagbud...0004", "tag key", "machine-1"); err != nil {
		t.Fatalf("CreateApiKey: %v", err)
	}
	got, err := r.GetApiKeyByID("k-tag")
	if err != nil || got == nil {
		t.Fatalf("GetApiKeyByID: %v (key %v)", err, got)
	}
	if got.DefaultTag != "" {
		t.Fatalf("fresh DefaultTag = %q, want empty", got.DefaultTag)
	}
	if err := r.SetApiKeyDefaultTag("k-tag", "Team-A"); err != nil {
		t.Fatalf("SetApiKeyDefaultTag: %v", err)
	}
	got, err = r.GetApiKeyByID("k-tag")
	if err != nil {
		t.Fatalf("GetApiKeyByID after set: %v", err)
	}
	if got.DefaultTag != "team-a" {
		t.Fatalf("DefaultTag after set = %q, want the normalized team-a", got.DefaultTag)
	}
}

// TestTagBudgetsSettingsParse pins the settings surface: a tagBudgets object
// in the settings row parses into the typed map, an absent one parses as nil,
// and a malformed entry is dropped rather than arming a half-configured
// ceiling.
func TestTagBudgetsSettingsParse(t *testing.T) {
	r := openEphemeralSchemaDB(t)

	s := r.SettingsSharedForRequest(context.Background())
	if s == nil {
		t.Fatal("no settings row resolved")
	}
	if len(s.TagBudgets) != 0 {
		t.Fatalf("default TagBudgets = %+v, want none", s.TagBudgets)
	}

	if err := r.UpdateSettingsRaw(map[string]any{
		"tagBudgets": map[string]any{
			"team-a": map[string]any{"limitMicros": float64(1_000_000), "period": "monthly"},
			"broken": "not-an-object",
			"empty":  map[string]any{},
		},
	}); err != nil {
		t.Fatalf("UpdateSettingsRaw: %v", err)
	}
	s = r.SettingsSharedForRequest(context.Background())
	if s == nil {
		t.Fatal("no settings row after write")
	}
	if len(s.TagBudgets) != 1 {
		t.Fatalf("parsed TagBudgets = %+v, want exactly one armed entry", s.TagBudgets)
	}
	cfg, ok := s.TagBudgets["team-a"]
	if !ok || cfg.LimitMicros != 1_000_000 || cfg.Period != "monthly" {
		t.Fatalf("team-a config = %+v, want 1000000/monthly", cfg)
	}
}
