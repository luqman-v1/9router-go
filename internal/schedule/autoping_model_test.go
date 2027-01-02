package schedule

import (
	"context"
	"testing"
)

func TestMergeConfigModelIndependent(t *testing.T) {
	stored := map[string]any{
		"connections": map[string]any{"conn-a": true},
		"model":       "gpt-6-luna",
	}
	merged, err := MergeConfig(stored, map[string]any{
		"connections": map[string]any{"conn-a": false},
	})
	if err != nil {
		t.Fatalf("MergeConfig: %v", err)
	}
	if got := ParseConfig(merged).Model; got != "gpt-6-luna" {
		t.Errorf("model = %q, want gpt-6-luna kept across connections write", got)
	}
	merged, err = MergeConfig(merged, map[string]any{"model": "  claude-haiku-4-5-20251001  "})
	if err != nil {
		t.Fatalf("MergeConfig(model): %v", err)
	}
	if got := ParseConfig(merged).Model; got != "claude-haiku-4-5-20251001" {
		t.Errorf("model = %q, want trimmed override", got)
	}
	merged, err = MergeConfig(merged, map[string]any{"model": ""})
	if err != nil {
		t.Fatalf("MergeConfig(clear): %v", err)
	}
	if _, ok := merged["model"]; ok {
		t.Errorf("empty model still persisted: %v", merged["model"])
	}
}

func TestPingModelForOverride(t *testing.T) {
	if got := PingModelFor("codex", ""); got != CodexPingModel {
		t.Errorf("default codex ping model = %q, want %q", got, CodexPingModel)
	}
	if got := PingModelFor("codex", "gpt-6.2-sol"); got != "gpt-6.2-sol" {
		t.Errorf("override = %q, want gpt-6.2-sol", got)
	}
	ctx := WithPingModel(context.Background(), "  gpt-6-luna ")
	if got := pingModelOverrideFromContext(ctx); got != "gpt-6-luna" {
		t.Errorf("context override = %q, want trimmed gpt-6-luna", got)
	}
}
