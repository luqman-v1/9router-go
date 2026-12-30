package dashboard

import (
	"bytes"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/vault"
	"github.com/go-chi/chi/v5"
)

func bulkTestRepo(t testing.TB, sealed bool) *db.Repo {
	t.Helper()
	database, err := db.OpenDatabase(filepath.Join(t.TempDir(), "connections.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.EnsureCoreSchema(database); err != nil {
		t.Fatal(err)
	}
	repo := db.NewRepo(database)
	if sealed {
		v, err := vault.New(bytes.Repeat([]byte{42}, vault.KeySize))
		if err != nil {
			t.Fatal(err)
		}
		repo.SetVault(v)
	}
	return repo
}

func postConnectionBatch(router http.Handler, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/connections/bulk", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func checkBulkResults(t *testing.T, rec *httptest.ResponseRecorder, want []bool) []string {
	t.Helper()
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "synthetic-") {
		t.Fatalf("bulk status %d or echoed a secret", rec.Code)
	}
	var body struct {
		Results []struct {
			ID      string `json:"id"`
			Success bool   `json:"success"`
			Error   string `json:"error"`
		} `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Results) != len(want) {
		t.Fatalf("got %d results, want %d", len(body.Results), len(want))
	}
	ids := make([]string, len(want))
	for i, result := range body.Results {
		if result.Success != want[i] || (result.ID != "") != want[i] || (result.Error == "") != want[i] {
			t.Errorf("result %d: %+v", i, result)
		}
		ids[i] = result.ID
	}
	return ids
}

func TestBulkCreateConnections(t *testing.T) {
	repo := bulkTestRepo(t, true)
	if err := repo.CreateProviderConnectionFull(t.Context(), "first", "tokenharbor", "apikey", "Taken", nil, `{"apiKey":"synthetic-first"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.RawDB().Exec(`CREATE TRIGGER fail_entry BEFORE INSERT ON providerConnections WHEN NEW.name='Reject' BEGIN SELECT RAISE(ABORT, 'synthetic-database-detail'); END;`); err != nil {
		t.Fatal(err)
	}
	router := setupTestRouter(repo)
	rec := postConnectionBatch(router, `{"connections":[
		{"provider":"tokenharbor","name":"Taken","apiKey":"synthetic-duplicate"},
		{"provider":"tokenharbor","name":"Duplicate","apiKey":"synthetic-first"},
		{"provider":"tokenharbor","name":"Reject","apiKey":"synthetic-a"},
		{"provider":"tokenharbor","authType":"apikey","name":"A","apiKey":"synthetic-a","testStatus":"unknown","ignoreRateLimit":true},
		{"provider":"tokenharbor","name":"A","apiKey":"synthetic-other"},
		{"provider":"tokenharbor","name":"B","apiKey":"synthetic-a"},
		{"provider":"tokenharbor","name":"B","apiKey":"synthetic-b","priority":9},
		{"provider":"tokenharbor","name":"C","apiKey":"synthetic-c"},
		{"provider":"cloudflare-ai","name":"CF1","apiKey":"synthetic-cf","providerSpecificData":{"accountId":"alpha"}},
		{"provider":"cloudflare-ai","name":"CF2","apiKey":"synthetic-cf","providerSpecificData":{"accountId":"beta"}},
		{"provider":"cloudflare-ai","name":"CF3","apiKey":"synthetic-cf","providerSpecificData":{"accountId":"alpha"}}
	]}`)
	ids := checkBulkResults(t, rec, []bool{false, false, false, true, false, false, true, true, true, true, false})
	for i, priority := range map[int]int{3: 2, 6: 9, 7: 10, 8: 1, 9: 2} {
		conn, err := repo.GetProviderConnectionByID(ids[i])
		if err != nil || conn == nil || conn.Priority == nil || *conn.Priority != priority || !strings.Contains(conn.Data, `"testStatus":"unknown"`) {
			t.Fatalf("row %d: expected unknown status and priority %d, err=%v", i, priority, err)
		}
		if i == 3 && (!strings.Contains(conn.Data, `"apiKey":"synthetic-a"`) || !strings.Contains(conn.Data, `"ignoreRateLimit":true`)) {
			t.Error("failed to rehydrate the stored connection")
		}
		if i == 9 && !strings.Contains(conn.Data, `"accountId":"beta"`) {
			t.Error("missing account ID")
		}
	}
	checkBulkResults(t, postConnectionBatch(router, `{"connections":[{"provider":"tokenharbor","name":"Later","apiKey":"synthetic-b"}]}`), []bool{false})
	var total, unsealed int
	if err := repo.RawDB().QueryRow(`SELECT COUNT(*), SUM(CASE WHEN data LIKE '%synthetic-%' OR secretCiphertext = '' THEN 1 ELSE 0 END) FROM providerConnections`).Scan(&total, &unsealed); err != nil || total != 6 || unsealed != 0 {
		t.Fatalf("total=%d, unsealed=%d, err=%v", total, unsealed, err)
	}
	first, err := repo.GetProviderConnectionByID("first")
	if err != nil || first == nil || !strings.Contains(first.Data, "synthetic-first") {
		t.Fatal("original row was replaced or lost")
	}
}

func TestBulkCreateConnectionsRefusesPrivilegedAndInvalidFields(t *testing.T) {
	repo := bulkTestRepo(t, false)
	rec := postConnectionBatch(setupTestRouter(repo), `{"connections":[
		{"provider":"tokenharbor","name":"A","apiKey":"synthetic-a","allowPrivateNetworking":true},
		{"provider":"tokenharbor","name":"B","apiKey":"synthetic-b","data":{"allowPrivateNetworking":true}},
		{"provider":"tokenharbor","name":"C","apiKey":"synthetic-c","replace":true},
		{"provider":"tokenharbor","name":"D","apiKey":"synthetic-d","overwrite":true},
		{"provider":"tokenharbor","name":"E","apiKey":"synthetic-e","allowOverwrite":true},
		{"provider":"tokenharbor","name":"F","apiKey":"synthetic-f","id":"first"},
		{"provider":"tokenharbor","name":"Invalid","apiKey":123},
		{"provider":"tokenharbor","authType":"cookie","name":"G","apiKey":"synthetic-g"},
		{"provider":"tokenharbor","name":"H","apiKey":"synthetic-h","testStatus":"active"},
		{"provider":"tokenharbor","name":"I","apiKey":"synthetic-i","providerSpecificData":{"baseUrl":"https://example.invalid"}},
		{"provider":"tokenharbor","name":"J","apiKey":"  "},
		{"provider":"openai-compatible-missing","name":"Unknown","apiKey":"synthetic-unknown"},
		{"provider":"tokenharbor","name":"OK","apiKey":"synthetic-ok"}
	]}`)
	checkBulkResults(t, rec, append(make([]bool, 12), true))
	var total int
	if err := repo.RawDB().QueryRow(`SELECT COUNT(*) FROM providerConnections`).Scan(&total); err != nil || total != 1 {
		t.Fatalf("total=%d, err=%v", total, err)
	}
}

func TestBulkCreateConnectionsAuthAndAudit(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	repo := bulkTestRepo(t, false)
	router := chi.NewRouter()
	router.Use(AuditMiddleware(repo))
	RegisterRoutes(router, NewDashboardHandler(repo))
	const body = `{"connections":[{"provider":"tokenharbor","name":"Private name","apiKey":"synthetic-secret"}]}`
	if rec := postConnectionBatch(middleware.RequireDashboardAuth(repo)(router), body); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous status = %d, want 401", rec.Code)
	}
	recorder, stop := auditTestRecorder(t, repo)
	defer stop()
	checkBulkResults(t, postConnectionBatch(router, body), []bool{true})
	recorder.Flush(t.Context())
	rows := listAuditRows(t, repo)
	if len(rows) != 1 || rows[0].Route != "/api/connections/bulk" || rows[0].Details["fields"] != "connections" {
		t.Fatal("expected one audit event with only the envelope field name")
	}
	raw, err := json.Marshal(rows)
	if err != nil || bytes.Contains(raw, []byte("synthetic-secret")) || bytes.Contains(raw, []byte("Private name")) {
		t.Fatal("audit must not contain connection credentials or names")
	}
}

func TestBulkCreateConnectionsIdentityAndRollback(t *testing.T) {
	repo := bulkTestRepo(t, false)
	router := setupTestRouter(repo)
	checkBulkResults(t, postConnectionBatch(router, `{"connections":[
		{"provider":"tokenharbor","name":"One","apiKey":"eyJ0.e30.x"},
		{"provider":"tokenharbor","name":"Two","apiKey":"eyJ0.eyJzdWIiOiIxIn0.x"},
		{"provider":"tokenharbor","name":"Three","apiKey":"eyJ0.eyJzdWIiOiIxIn0.y"}
	]}`), []bool{true, true, false})
	if _, err := repo.RawDB().Exec(`CREATE TRIGGER rollback_import BEFORE INSERT ON providerConnections WHEN NEW.name='Rollback' BEGIN SELECT RAISE(ROLLBACK, 'synthetic-detail'); END;`); err != nil {
		t.Fatal(err)
	}
	checkBulkResults(t, postConnectionBatch(router, `{"connections":[
		{"provider":"tokenharbor","name":"Prior","apiKey":"synthetic-prior"},
		{"provider":"tokenharbor","name":"Rollback","apiKey":"synthetic-rollback"},
		{"provider":"tokenharbor","name":"Later","apiKey":"synthetic-later"}
	]}`), []bool{false, false, false})
	var total int
	if err := repo.RawDB().QueryRow(`SELECT COUNT(*) FROM providerConnections`).Scan(&total); err != nil || total != 2 {
		t.Fatalf("total=%d, err=%v", total, err)
	}
}
