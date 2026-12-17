package dashboard

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	json "encoding/json/v2"

	"9router/proxy/internal/db"
	"github.com/go-chi/chi/v5"
)

// newPromptTemplatesDashboard builds a DashboardHandler over a database that
// carries the prompt_templates table, plus a router mounting the prompt
// endpoints the way SetupRoutes does.
func newPromptTemplatesDashboard(t *testing.T) (*DashboardHandler, http.Handler) {
	t.Helper()
	conn, err := db.OpenDatabase(t.TempDir() + "/prompt-templates.sqlite")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := db.EnsurePromptTemplateTables(conn); err != nil {
		t.Fatalf("EnsurePromptTemplateTables: %v", err)
	}
	h := NewDashboardHandler(db.NewRepo(conn))
	r := chi.NewRouter()
	r.Route("/api", func(r chi.Router) {
		r.Get("/prompts", h.HandleGetPromptTemplates)
		r.Post("/prompts", h.HandleSavePromptTemplate)
		r.Get("/prompts/{slug}", h.HandleGetPromptTemplateVersions)
		r.Post("/prompts/{slug}/rollback", h.HandleRollbackPromptTemplate)
	})
	return h, r
}

func promptReq(t *testing.T, routes http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, bytes.NewReader([]byte(body)))
	}
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	return rec
}

// TestPromptTemplateDashboardCRUD pins the dashboard CRUD round trip (issue
// #2706): save creates the active version, the list view reads slug summaries,
// the versions view reads retained versions, and rollback flips the active
// mark back.
func TestPromptTemplateDashboardCRUD(t *testing.T) {
	_, routes := newPromptTemplatesDashboard(t)

	// Missing slug and content are 400s.
	if rec := promptReq(t, routes, http.MethodPost, "/api/prompts", `{"slug":"","content":"x"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing slug = %d, want 400", rec.Code)
	}
	if rec := promptReq(t, routes, http.MethodPost, "/api/prompts", `{"slug":"greeting","content":""}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing content = %d, want 400", rec.Code)
	}
	// A slug the chat expansion can never address is refused at the door.
	if rec := promptReq(t, routes, http.MethodPost, "/api/prompts", `{"slug":"bad slug","content":"x"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad slug = %d, want 400", rec.Code)
	}

	if rec := promptReq(t, routes, http.MethodPost, "/api/prompts", `{"slug":"greeting","content":"Hello {{name}}!","variables":["name"],"description":"greeting"}`); rec.Code != http.StatusOK {
		t.Fatalf("save = %d body %s, want 200", rec.Code, rec.Body.String())
	}

	rec := promptReq(t, routes, http.MethodGet, "/api/prompts", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d, want 200", rec.Code)
	}
	var listed []struct {
		Slug          string `json:"slug"`
		ActiveVersion int    `json:"activeVersion"`
		TotalVersions int    `json:"totalVersions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listed) != 1 || listed[0].Slug != "greeting" || listed[0].ActiveVersion != 1 || listed[0].TotalVersions != 1 {
		t.Fatalf("list = %+v, want one greeting row active 1 of 1", listed)
	}

	rec = promptReq(t, routes, http.MethodGet, "/api/prompts/greeting", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("versions = %d, want 200", rec.Code)
	}
	var versions []struct {
		Version  int    `json:"version"`
		Content  string `json:"content"`
		IsActive bool   `json:"isActive"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &versions); err != nil {
		t.Fatalf("decode versions: %v", err)
	}
	if len(versions) != 1 || versions[0].Version != 1 || versions[0].Content != "Hello {{name}}!" || !versions[0].IsActive {
		t.Fatalf("versions = %+v, want one active v1", versions)
	}

	// A second save bumps the version; rollback returns to v1.
	if rec := promptReq(t, routes, http.MethodPost, "/api/prompts", `{"slug":"greeting","content":"Hi!"}`); rec.Code != http.StatusOK {
		t.Fatalf("save v2 = %d body %s, want 200", rec.Code, rec.Body.String())
	}
	if rec := promptReq(t, routes, http.MethodPost, "/api/prompts/greeting/rollback", `{"version":1}`); rec.Code != http.StatusOK {
		t.Fatalf("rollback = %d body %s, want 200", rec.Code, rec.Body.String())
	}
	rec = promptReq(t, routes, http.MethodGet, "/api/prompts/greeting", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &versions); err != nil {
		t.Fatalf("decode versions: %v", err)
	}
	active := 0
	for _, v := range versions {
		if v.IsActive {
			active = v.Version
		}
	}
	if active != 1 || len(versions) != 2 {
		t.Fatalf("versions after rollback = %+v, want v1 active of 2", versions)
	}

	// Rollback to a missing version is a 404.
	if rec := promptReq(t, routes, http.MethodPost, "/api/prompts/greeting/rollback", `{"version":9}`); rec.Code != http.StatusNotFound {
		t.Fatalf("missing rollback = %d, want 404", rec.Code)
	}
	// Unknown slug's version list is a 404.
	if rec := promptReq(t, routes, http.MethodGet, "/api/prompts/nope", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown slug versions = %d, want 404", rec.Code)
	}
}

// TestPromptTemplateDashboardIdenticalSaveDedupes pins that an identical
// re-save through the dashboard does not create a phantom version.
func TestPromptTemplateDashboardIdenticalSaveDedupes(t *testing.T) {
	_, routes := newPromptTemplatesDashboard(t)
	body := `{"slug":"greeting","content":"Hello!"}`
	if rec := promptReq(t, routes, http.MethodPost, "/api/prompts", body); rec.Code != http.StatusOK {
		t.Fatalf("save = %d, want 200", rec.Code)
	}
	if rec := promptReq(t, routes, http.MethodPost, "/api/prompts", body); rec.Code != http.StatusOK {
		t.Fatalf("re-save = %d, want 200", rec.Code)
	}
	rec := promptReq(t, routes, http.MethodGet, "/api/prompts/greeting", "")
	var versions []struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &versions); err != nil {
		t.Fatalf("decode versions: %v", err)
	}
	if len(versions) != 1 {
		t.Fatalf("versions = %+v, want the single deduped row", versions)
	}
}
