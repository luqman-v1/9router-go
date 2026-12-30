package db

import (
	"context"
	"testing"
)

// #2959: SetKVContext is the ctx-bearing twin of SetKV, but it skipped the
// kv-scope invalidation SetKV/SetKVMany/DeleteKV all perform. A write through
// it to the customModels scope left the derived extra-body snapshot stale
// until some other write path or a restart bumped the generation.
func TestSetKVContextInvalidatesExtraBodyCache(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(database)

	const kvKey = "openrouter|anthropic/claude-x:free|llm"
	row := `{"providerAlias":"openrouter","id":"anthropic/claude-x:free","type":"llm",` +
		`"extraBody":{"top_p":0.5}}`
	if err := repo.SetKVContext(context.Background(), customModelsScope, kvKey, row); err != nil {
		t.Fatalf("SetKVContext seed: %v", err)
	}

	// Prime the snapshot.
	extra := repo.CustomModelExtraBody("openrouter", "anthropic/claude-x:free")
	if string(extra["top_p"]) != "0.5" {
		t.Fatalf("primed CustomModelExtraBody = %v, want the seeded top_p", extra)
	}

	// Write the changed value through the ctx-bearing writer.
	cleared := `{"providerAlias":"openrouter","id":"anthropic/claude-x:free","type":"llm"}`
	if err := repo.SetKVContext(context.Background(), customModelsScope, kvKey, cleared); err != nil {
		t.Fatalf("SetKVContext clear: %v", err)
	}

	// Without an intervening SetKV the read must reflect the write.
	if extra := repo.CustomModelExtraBody("openrouter", "anthropic/claude-x:free"); extra != nil {
		t.Fatalf("after SetKVContext clear CustomModelExtraBody = %v, want nil (stale cache)", extra)
	}
}
