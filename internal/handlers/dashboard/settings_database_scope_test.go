package dashboard

import (
	"bytes"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/auth"
	"9router/proxy/internal/db"
)

// seedScopedBackup rows: two providers, so a provider-scoped download can be
// told apart from a full one.
func seedScopedBackup(t *testing.T, repo *db.Repo) {
	t.Helper()
	stmts := []string{
		`INSERT INTO providerConnections (id, provider, authType, name, email, priority, isActive, data, createdAt, updatedAt)
		 VALUES ('conn-openai', 'openai', 'apikey', 'OpenAI', 'a@b.c', 1, 1, '{"apiKey":"***"}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		`INSERT INTO providerConnections (id, provider, authType, name, email, priority, isActive, data, createdAt, updatedAt)
		 VALUES ('conn-anthropic', 'anthropic', 'apikey', 'Anthropic', 'd@e.f', 1, 1, '{"apiKey":"***"}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		`INSERT INTO providerNodes (id, type, name, data, createdAt, updatedAt)
		 VALUES ('openai', 'custom', 'OpenAI node', '{"baseUrl":"https://api.openai.com/v1"}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt)
		 VALUES ('combo-1', 'fast', 'fallback', '["gpt"]', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		`INSERT INTO apiKeys (id, key, name, machineId, isActive, createdAt)
		 VALUES ('key-1', 'sk-cli-1', 'cli', 'm1', 1, '2026-01-01T00:00:00Z')`,
		`INSERT INTO proxyPools (id, isActive, testStatus, data, createdAt, updatedAt)
		 VALUES ('pool-1', 1, 'passed', '{"type":"http","proxyUrl":"http://127.0.0.1:8080"}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
	}
	for _, stmt := range stmts {
		if _, err := repo.RawDB().Exec(stmt); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
}

func exportDatabaseRequest(t *testing.T, repo *db.Repo, query string) map[string]any {
	t.Helper()
	router := setupTestRouter(repo)
	req := httptest.NewRequest(http.MethodGet, "/api/settings/database"+query, nil)
	req.Header.Set(cliTokenHeader, auth.CLIToken())
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("export %s failed: %d %s", query, rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	return payload
}

func importDatabasePayload(t *testing.T, repo *db.Repo, payload any) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	router := setupTestRouter(repo)
	req := httptest.NewRequest(http.MethodPost, "/api/settings/database", bytes.NewReader(body))
	req.Header.Set(cliTokenHeader, auth.CLIToken())
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func connectionIDs(t *testing.T, repo *db.Repo) []string {
	t.Helper()
	rows, err := repo.RawDB().Query(`SELECT id FROM providerConnections ORDER BY id`)
	if err != nil {
		t.Fatalf("query connections: %v", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan: %v", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate connections: %v", err)
	}
	return ids
}

// A scoped download carries only the sections asked for, and records the
// scope in the payload so the restore can honour it.
func TestExportDatabase_ScopeSections(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	seedScopedBackup(t, repo)

	payload := exportDatabaseRequest(t, repo, "?scope=apiKeys,combos")
	if conns, _ := payload["providerConnections"].([]any); len(conns) != 0 {
		t.Errorf("unscoped providerConnections survived: %v", conns)
	}
	if keys, _ := payload["apiKeys"].([]any); len(keys) != 1 {
		t.Errorf("expected 1 exported api key, got %v", payload["apiKeys"])
	}
	if combos, _ := payload["combos"].([]any); len(combos) != 1 {
		t.Errorf("expected 1 exported combo, got %v", payload["combos"])
	}
	scope, _ := payload["scope"].(map[string]any)
	if scope == nil {
		t.Fatalf("scoped payload carries no scope block: %v", payload)
	}
	if sections := scope["sections"].([]any); len(sections) != 2 {
		t.Errorf("scope sections = %v, want apiKeys,combos", scope["sections"])
	}
}

// A provider-scoped download carries only that provider's connections and
// its node rows.
func TestExportDatabase_ScopeByProvider(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	seedScopedBackup(t, repo)

	payload := exportDatabaseRequest(t, repo, "?scope=providers&provider=openai")
	conns, _ := payload["providerConnections"].([]any)
	if len(conns) != 1 {
		t.Fatalf("expected 1 exported connection, got %v", payload["providerConnections"])
	}
	conn, _ := conns[0].(map[string]any)
	if conn["id"] != "conn-openai" {
		t.Errorf("exported connection = %v, want conn-openai", conn["id"])
	}
	nodes, _ := payload["providerNodes"].([]any)
	if len(nodes) != 1 {
		t.Fatalf("expected 1 exported node, got %v", payload["providerNodes"])
	}
	scope, _ := payload["scope"].(map[string]any)
	providers, _ := scope["providers"].([]any)
	if len(providers) != 1 || providers[0] != "openai" {
		t.Errorf("scope providers = %v, want [openai]", scope["providers"])
	}
}

// An unknown section is refused: a typo would download a near-empty backup,
// and restoring one destroys what it does not carry.
func TestExportDatabase_UnknownScopeSectionRefused(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	seedScopedBackup(t, repo)

	router := setupTestRouter(repo)
	req := httptest.NewRequest(http.MethodGet, "/api/settings/database?scope=connections", nil)
	req.Header.Set(cliTokenHeader, auth.CLIToken())
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
}

// A scoped file restores scoped: the import wipes and restores only its
// sections, so a provider-scoped restore leaves the other providers alone.
func TestImportDatabase_ScopedRestoreLeavesOtherSectionsAlone(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	seedScopedBackup(t, repo)

	scoped := exportDatabaseRequest(t, repo, "?scope=providers&provider=anthropic")
	// The live database still holds both connections.
	if ids := connectionIDs(t, repo); len(ids) != 2 {
		t.Fatalf("seed produced %v", ids)
	}
	// Mutate the live row so a full wipe would be visible: the openai row
	// must survive the scoped import exactly as it stands.
	if _, err := repo.RawDB().Exec(`UPDATE providerConnections SET name='Renamed OpenAI' WHERE id='conn-openai'`); err != nil {
		t.Fatalf("update: %v", err)
	}

	rec := importDatabasePayload(t, repo, scoped)
	if rec.Code != http.StatusOK {
		t.Fatalf("import failed: %d %s", rec.Code, rec.Body.String())
	}
	if ids := connectionIDs(t, repo); len(ids) != 2 {
		t.Fatalf("scoped import disturbed the other sections: %v", ids)
	}
	var name string
	if err := repo.RawDB().QueryRow(`SELECT name FROM providerConnections WHERE id='conn-openai'`).Scan(&name); err != nil {
		t.Fatalf("query openai row: %v", err)
	}
	if name != "Renamed OpenAI" {
		t.Errorf("openai row = %q, want the untouched live row", name)
	}
}

// A hand-edited file that claims one scope while carrying another section's
// rows must not write the tables the scoped restore left alone.
func TestImportDatabase_ScopedPayloadDropsUnscopedKeys(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	seedScopedBackup(t, repo)

	if _, err := repo.RawDB().Exec(`DELETE FROM providerConnections WHERE id='conn-anthropic'`); err != nil {
		t.Fatalf("delete: %v", err)
	}
	hostile := map[string]any{
		"scope": map[string]any{"sections": []any{"apiKeys"}},
		"apiKeys": []any{
			map[string]any{"id": "key-1", "key": "sk-cli-1", "name": "cli", "isActive": true},
		},
		// Claims scope apiKeys but carries provider rows: the restore must
		// not touch providerConnections.
		"providerConnections": []any{
			map[string]any{"id": "conn-anthropic", "provider": "anthropic", "authType": "apikey", "name": "Injected", "isActive": true},
		},
	}
	rec := importDatabasePayload(t, repo, hostile)
	if rec.Code != http.StatusOK {
		t.Fatalf("import failed: %d %s", rec.Code, rec.Body.String())
	}
	if ids := connectionIDs(t, repo); len(ids) != 1 || ids[0] != "conn-openai" {
		t.Errorf("provider rows disturbed by a scoped import: %v", ids)
	}
}
