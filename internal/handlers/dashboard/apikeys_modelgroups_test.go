package dashboard

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Model access groups (#2717): named pattern sets an API key's allowlist
// references as `group:<name>`. The dashboard surface is the group CRUD plus
// the two editor doors accepting `group:` entries; the expansion itself is
// pinned at the db layer and in the chat gate.

func putModelGroup(t *testing.T, router http.Handler, name string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/model-groups/"+name, bytes.NewReader(raw))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func listModelGroups(t *testing.T, router http.Handler) map[string][]string {
	t.Helper()
	rec := doJSON(t, router, http.MethodGet, "/api/model-groups", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/model-groups = %d: %s", rec.Code, rec.Body.String())
	}
	var raw struct {
		Groups []struct {
			Name   string   `json:"name"`
			Models []string `json:"models"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("unmarshal groups response: %v", err)
	}
	out := make(map[string][]string, len(raw.Groups))
	for _, g := range raw.Groups {
		out[g.Name] = g.Models
	}
	return out
}

func TestModelGroupsCRUDRoutes(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": false}); err != nil {
		t.Fatalf("disable requireLogin: %v", err)
	}
	router := setupTestRouter(repo)

	if rec := putModelGroup(t, router, "beta", map[string]any{"models": []any{"gpt-4o", "anthropic/*"}}); rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/model-groups/beta = %d: %s", rec.Code, rec.Body.String())
	}
	if got := listModelGroups(t, router); !sameSet(got["beta"], []string{"gpt-4o", "anthropic/*"}) {
		t.Fatalf("groups after create = %v", got)
	}

	// Upsert replaces the membership.
	if rec := putModelGroup(t, router, "beta", map[string]any{"models": []any{"gpt-4o-mini"}}); rec.Code != http.StatusOK {
		t.Fatalf("PUT (update) = %d: %s", rec.Code, rec.Body.String())
	}
	if got := listModelGroups(t, router); !sameSet(got["beta"], []string{"gpt-4o-mini"}) {
		t.Fatalf("groups after update = %v", got)
	}

	if rec := doJSON(t, router, http.MethodDelete, "/api/model-groups/beta", nil); rec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/model-groups/beta = %d: %s", rec.Code, rec.Body.String())
	}
	if got := listModelGroups(t, router); len(got) != 0 {
		t.Fatalf("groups after delete = %v, want empty", got)
	}

	// The repo's name and member rules are input errors at this door: a 400
	// names the fix instead of a 500 blaming storage.
	if rec := putModelGroup(t, router, "a,b", map[string]any{"models": []any{"gpt-4o"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT with a comma in the name = %d, want 400", rec.Code)
	}
	if rec := putModelGroup(t, router, "beta", map[string]any{"models": []any{"a,b"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT with a comma in a member = %d, want 400", rec.Code)
	}
}

func TestKeyEditorAcceptsGroupRefs(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": false}); err != nil {
		t.Fatalf("disable requireLogin: %v", err)
	}
	router := setupTestRouter(repo)

	if err := repo.SetModelAccessGroup("beta", []string{"gpt-4o"}); err != nil {
		t.Fatalf("SetModelAccessGroup: %v", err)
	}
	id, _ := createTestKey(t, router, "group-refs")

	// The flat models editor accepts the group spelling and stores it as one
	// namespace row beside patterns.
	if rec := doJSON(t, router, http.MethodPut, "/api/keys/"+id+"/models",
		bytes.NewReader([]byte(`{"models":["group:beta","claude-*"]}`))); rec.Code != http.StatusOK {
		t.Fatalf("PUT models with a group ref = %d: %s", rec.Code, rec.Body.String())
	}
	if got := getKeyModels(t, router, id); !sameSet(got.Models, []string{"gpt-4o", "claude-*"}) {
		t.Fatalf("GET models = %v, want the expanded members beside the pattern", got.Models)
	}

	// The Node-shape access editor accepts the ref too. The read side reports
	// the EFFECTIVE policy (what the gate enforces), so the ref shows as the
	// members it currently resolves to — the same expansion the gate sees.
	if rec := putKeyAccess(t, router, id, map[string]any{"restricted": true, "allow": []any{"group:beta"}}); rec.Code != http.StatusOK {
		t.Fatalf("PUT access with a group ref = %d: %s", rec.Code, rec.Body.String())
	}
	if got := keyAccessOf(t, router, id); !got.Restricted || !sameSet(got.Allow, []string{"gpt-4o"}) {
		t.Fatalf("access after PUT = %+v, want restricted with the expanded member", got)
	}
}

func TestModelGroupsBackupRoundTrip(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)

	if err := repo.SetModelAccessGroup("beta", []string{"gpt-4o", "anthropic/*"}); err != nil {
		t.Fatalf("SetModelAccessGroup: %v", err)
	}
	// The key row must exist for the restore to carry its allowlist back: the
	// export reads apiKeys and nests each key's rows on it.
	if _, err := repo.RawDB().Exec(
		`INSERT INTO apiKeys (id, key, name, isActive, createdAt) VALUES ('key-live', 'sentinel-not-a-secret', 'live', 1, '2026-01-01T00:00:00Z')`,
	); err != nil {
		t.Fatalf("seed key row: %v", err)
	}
	if err := repo.SetAllowedModels("key-live", []string{"group:beta"}); err != nil {
		t.Fatalf("SetAllowedModels: %v", err)
	}

	exported, err := h.exportDatabase(context.Background())
	if err != nil {
		t.Fatalf("exportDatabase: %v", err)
	}
	if len(exported.ModelGroups) != 1 {
		t.Fatalf("export carried %d model groups, want the beta row: %v", len(exported.ModelGroups), exported.ModelGroups)
	}

	payload := map[string]any{}
	raw, err := json.Marshal(exported)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if _, err := h.importDatabase(context.Background(), payload, backupScope{}, false); err != nil {
		t.Fatalf("importDatabase: %v", err)
	}

	groups, err := repo.GetModelAccessGroups()
	if err != nil {
		t.Fatalf("GetModelAccessGroups after restore: %v", err)
	}
	if len(groups) != 1 || groups[0].Name != "beta" || !sameSet(groups[0].Models, []string{"gpt-4o", "anthropic/*"}) {
		t.Fatalf("groups after restore = %v, want beta with its members", groups)
	}
	allowed, err := repo.GetAllowedModels("key-live")
	if err != nil {
		t.Fatalf("GetAllowedModels after restore: %v", err)
	}
	if !sameSet(allowed, []string{"gpt-4o", "anthropic/*"}) {
		t.Fatalf("key allowlist after restore = %v, want the group's members", allowed)
	}
}

// A scoped apiKeys backup that predates groups carries no modelGroups key: the
// restore must accept it and leave the target's groups exactly as it found
// them, instead of refusing the payload or wiping table state the backup never
// described.
func TestModelGroupsLegacyScopedBackupLeavesGroupsAlone(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)

	if err := repo.SetModelAccessGroup("beta", []string{"gpt-4o"}); err != nil {
		t.Fatalf("SetModelAccessGroup: %v", err)
	}

	legacy := map[string]any{
		"scope":   map[string]any{"sections": []any{"apiKeys"}},
		"apiKeys": []any{},
	}
	if _, err := h.importDatabase(context.Background(), legacy, backupScope{Sections: []string{"apiKeys"}}, false); err != nil {
		t.Fatalf("importDatabase (legacy payload): %v", err)
	}

	groups, err := repo.GetModelAccessGroups()
	if err != nil {
		t.Fatalf("GetModelAccessGroups: %v", err)
	}
	if len(groups) != 1 || groups[0].Name != "beta" || !sameSet(groups[0].Models, []string{"gpt-4o"}) {
		t.Fatalf("groups = %v, want the pre-existing beta row left alone", groups)
	}
}
