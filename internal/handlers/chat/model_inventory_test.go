package chat

import (
	"testing"

	"9router/proxy/internal/db"
)

func inventoryProvider(t *testing.T, inv []ModelVisibilityProvider, key string) ModelVisibilityProvider {
	t.Helper()
	for _, p := range inv {
		if p.Provider == key {
			return p
		}
	}
	t.Fatalf("provider %q missing from inventory: %+v", key, inv)
	return ModelVisibilityProvider{}
}

func inventoryEntry(t *testing.T, p ModelVisibilityProvider, id string) ModelVisibilityEntry {
	t.Helper()
	for _, m := range p.Models {
		if m.ID == id {
			return m
		}
	}
	t.Fatalf("model %q missing from provider %q: %+v", id, p.Provider, p.Models)
	return ModelVisibilityEntry{}
}

func TestModelInventory_ReportsDisabledStateAndCustomRows(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("clear connections: %v", err)
	}
	for _, scope := range []string{"disabledModels", "customModels"} {
		if _, err := database.Exec(`DELETE FROM kv WHERE scope = ?`, scope); err != nil {
			t.Fatalf("clear %s: %v", scope, err)
		}
	}

	if _, err := database.Exec(
		`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		 ('conn-ds', 'deepseek', 'apikey', 'DeepSeek', 1, 1, '{"apiKey":"sk-test"}', '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
	); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	// The provider page stores the list under the registry alias ("ds").
	if _, err := database.Exec(
		`INSERT INTO kv (scope, key, value) VALUES ('disabledModels', 'ds', '["deepseek-chat"]')`,
	); err != nil {
		t.Fatalf("seed disabledModels: %v", err)
	}
	if _, err := database.Exec(
		`INSERT INTO kv (scope, key, value) VALUES ('customModels', 'ds|house-model|llm', ?)`,
		`{"providerAlias":"ds","id":"house-model","type":"llm","name":"House Model"}`,
	); err != nil {
		t.Fatalf("seed customModels: %v", err)
	}

	inv := NewChatHandler(db.NewRepo(database)).ModelInventory()
	ds := inventoryProvider(t, inv, "ds")
	if !ds.Connected || !ds.Active {
		t.Errorf("deepseek must report connected+active, got connected=%v active=%v", ds.Connected, ds.Active)
	}

	disabled := inventoryEntry(t, ds, "deepseek-chat")
	if !disabled.Disabled {
		t.Errorf("deepseek-chat must report disabled, got %+v", disabled)
	}
	enabled := inventoryEntry(t, ds, "deepseek-reasoner")
	if enabled.Disabled {
		t.Errorf("deepseek-reasoner must report enabled, got %+v", enabled)
	}
	custom := inventoryEntry(t, ds, "house-model")
	if !custom.Custom || custom.Name != "House Model" {
		t.Errorf("custom row must carry its name and flag, got %+v", custom)
	}
}

func TestModelInventory_DisabledIDSurvivesAnAbsentCatalogEntry(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("clear connections: %v", err)
	}
	if _, err := database.Exec(`DELETE FROM kv WHERE scope = 'disabledModels'`); err != nil {
		t.Fatalf("clear disabledModels: %v", err)
	}

	if _, err := database.Exec(
		`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		 ('conn-ds', 'deepseek', 'apikey', 'DeepSeek', 1, 1, '{"apiKey":"sk-test"}', '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
	); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	// A live-catalog id the static snapshot predates, switched off earlier. It
	// must stay on the page so the operator can switch it back on.
	if _, err := database.Exec(
		`INSERT INTO kv (scope, key, value) VALUES ('disabledModels', 'ds', '["live-only-model"]')`,
	); err != nil {
		t.Fatalf("seed disabledModels: %v", err)
	}

	inv := NewChatHandler(db.NewRepo(database)).ModelInventory()
	ds := inventoryProvider(t, inv, "ds")
	entry := inventoryEntry(t, ds, "live-only-model")
	if !entry.Disabled {
		t.Errorf("disabled id absent from the catalog must still be listed as disabled, got %+v", entry)
	}
}

// TestModelInventory_PinnedEnabledModelsReplaceTheCatalog pins that the page
// shows the model set the connection actually publishes. A connection with an
// explicit enabledModels list does not consult the static catalog, so offering
// the rest of the catalog here would be toggles that change nothing.
func TestModelInventory_PinnedEnabledModelsReplaceTheCatalog(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("clear connections: %v", err)
	}
	if _, err := database.Exec(`DELETE FROM kv WHERE scope = 'disabledModels'`); err != nil {
		t.Fatalf("clear disabledModels: %v", err)
	}

	if _, err := database.Exec(
		`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		 ('conn-ds', 'deepseek', 'apikey', 'DeepSeek', 1, 1, '{"apiKey":"sk-test","providerSpecificData":{"enabledModels":["deepseek-chat"]}}', '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
	); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	inv := NewChatHandler(db.NewRepo(database)).ModelInventory()
	ds := inventoryProvider(t, inv, "ds")
	if len(ds.Models) != 1 || ds.Models[0].ID != "deepseek-chat" {
		t.Fatalf("pinned connection must publish only its pin, got %+v", ds.Models)
	}
}

// TestModelInventory_StorageAliasDiffersFromPublishedPrefix pins the split the
// provider detail page already makes: freebuff stores its disabledModels row
// under the display alias "fb", while /v1/models publishes its models as
// "freebuff". A toggle on this page must read back a row written under either
// spelling, and the group must be keyed by the alias the write uses.
func TestModelInventory_StorageAliasDiffersFromPublishedPrefix(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("clear connections: %v", err)
	}
	if _, err := database.Exec(`DELETE FROM kv WHERE scope = 'disabledModels'`); err != nil {
		t.Fatalf("clear disabledModels: %v", err)
	}

	if _, err := database.Exec(
		`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		 ('conn-fb', 'freebuff', 'oauth', 'Freebuff', 1, 1, '{}', '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
	); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	// Filed under the published prefix rather than the storage alias; the
	// index aliases both to one set, and the page must resolve it either way.
	if _, err := database.Exec(
		`INSERT INTO kv (scope, key, value) VALUES ('disabledModels', 'freebuff', '["fb-model"]')`,
	); err != nil {
		t.Fatalf("seed disabledModels: %v", err)
	}

	inv := NewChatHandler(db.NewRepo(database)).ModelInventory()
	fb := inventoryProvider(t, inv, "fb")
	if fb.ID != "freebuff" {
		t.Errorf("provider id = %q, want freebuff", fb.ID)
	}
	entry := inventoryEntry(t, fb, "fb-model")
	if !entry.Disabled {
		t.Errorf("disabled id stored under the published prefix must report disabled, got %+v", entry)
	}
}
