package chat

import (
	"context"
	json "encoding/json/v2"
	"testing"

	"9router/proxy/internal/db"
)

// TestResolveModel_ComboOutranksModelAlias is the red-first proof for the
// OmniRoute alias-resolver precedence (src/lib/modelAliasResolver.ts):
// resolveModelAliasWithSeedFallback consults getComboByName BEFORE the alias
// table, because "Combo routing takes precedence over individual model
// aliases". A bare name that is both a stored combo and a model alias must
// therefore resolve as the combo.
//
// On origin/main this fails: resolveModel consults the modelAliases row first,
// so the alias hijacks the combo's own name.
func TestResolveModel_ComboOutranksModelAlias(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	h := NewChatHandler(repo)

	// A stored combo named "free-tier", and a model alias of the same name
	// pointing somewhere else entirely. The name guard refuses creating either
	// once the other exists, so this state is reachable only through an import,
	// a backup restore or a hand-edited row — which is exactly the case a
	// client hits with no way to work around it.
	comboModels, _ := json.Marshal([]string{"deepseek/deepseek-chat"})
	database.Exec(`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt) VALUES (?, ?, ?, ?, ?, ?)`,
		"combo-free", "free-tier", "fallback", string(comboModels), "2026-07-19T00:00:00Z", "2026-07-19T00:00:00Z")
	if err := repo.SetKV("modelAliases", "free-tier", `"oc/some-other-model"`); err != nil {
		t.Fatalf("SetKV modelAliases: %v", err)
	}

	info, err := h.resolveModel(context.Background(), "free-tier")
	if err != nil {
		t.Fatalf("resolveModel: %v", err)
	}
	if info == nil {
		t.Fatal("expected a resolution for a stored combo name")
	}
	if len(info.ComboModels) == 0 {
		t.Fatalf("resolved to a single model %s/%s, want the combo: the model alias hijacked the combo's name",
			info.Provider, info.Model)
	}
	if info.ComboModels[0] != "deepseek/deepseek-chat" {
		t.Fatalf("combo leaf = %q, want deepseek/deepseek-chat", info.ComboModels[0])
	}
}

// TestResolveModel_AliasStillResolvesWithoutACombo pins the other half of the
// reorder: a name that is only a model alias still resolves as the alias, so
// moving the combo check ahead of it costs the plain alias path nothing.
func TestResolveModel_AliasStillResolvesWithoutACombo(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	h := NewChatHandler(repo)

	if err := repo.SetKV("modelAliases", "my-chat", `"deepseek/deepseek-chat"`); err != nil {
		t.Fatalf("SetKV modelAliases: %v", err)
	}

	info, err := h.resolveModel(context.Background(), "my-chat")
	if err != nil {
		t.Fatalf("resolveModel: %v", err)
	}
	if info == nil {
		t.Fatal("expected a resolution for a stored model alias")
	}
	if len(info.ComboModels) != 0 {
		t.Fatalf("resolved to a combo %v, want the single aliased model", info.ComboModels)
	}
	if info.Provider != "deepseek" || info.Model != "deepseek-chat" {
		t.Fatalf("resolved to %s/%s, want deepseek/deepseek-chat", info.Provider, info.Model)
	}
}
