package dashboard

import (
	"bytes"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/vault"
)

// §4.H proof: LOCK TABLE + savepoint on real PG16; pg-smoke names this test.
func TestBulkCreateConnectionsPostgres(t *testing.T) {
	dsn := os.Getenv("TEST_PG_DSN")
	if dsn == "" {
		t.Skip("TEST_PG_DSN not set; skipping PG bulk endpoint test")
	}
	database, err := db.OpenDatabase(dsn)
	if err != nil {
		t.Fatalf("open pg: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.EnsureCoreSchema(database); err != nil {
		t.Fatalf("pg schema: %v", err)
	}
	repo := db.NewRepo(database)
	v, err := vault.New(bytes.Repeat([]byte{42}, vault.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	repo.SetVault(v)

	suffix := time.Now().UTC().Format("20060102150405.000000000")
	suffix = strings.ReplaceAll(suffix, ".", "")
	existingID := "bulk-pg-existing-" + suffix
	if err := repo.CreateProviderConnectionFull(t.Context(), existingID, "tokenharbor", "apikey", "Taken "+suffix, nil, fmt.Sprintf(`{"apiKey":"synthetic-first-%s"}`, suffix)); err != nil {
		t.Fatal(err)
	}
	fn := "bulk_pg_reject_" + suffix
	trigger := "bulk_pg_reject_trg_" + suffix
	for _, stmt := range []string{
		fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger AS $$ BEGIN RAISE EXCEPTION 'synthetic-database-detail'; END; $$ LANGUAGE plpgsql`, fn),
		fmt.Sprintf(`CREATE TRIGGER %s BEFORE INSERT ON providerConnections FOR EACH ROW WHEN (NEW.name = 'Reject %s') EXECUTE FUNCTION %s()`, trigger, suffix, fn),
	} {
		if _, err := repo.RawDB().Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = repo.RawDB().Exec(`DROP TRIGGER IF EXISTS ` + trigger + ` ON providerConnections`)
		_, _ = repo.RawDB().Exec(`DROP FUNCTION IF EXISTS ` + fn + `()`)
		_, _ = repo.RawDB().Exec(`DELETE FROM providerConnections WHERE name LIKE ?`, "%"+suffix)
	})

	router := setupTestRouter(repo)
	body := fmt.Sprintf(`{"connections":[
		{"provider":"tokenharbor","name":"Taken %[1]s","apiKey":"synthetic-duplicate-%[1]s"},
		{"provider":"tokenharbor","name":"A %[1]s","apiKey":"synthetic-a-%[1]s","testStatus":"unknown"},
		{"provider":"tokenharbor","name":"Reject %[1]s","apiKey":"synthetic-reject-%[1]s"},
		{"provider":"tokenharbor","name":"B %[1]s","apiKey":"synthetic-a-%[1]s"},
		{"provider":"tokenharbor","name":"C %[1]s","apiKey":"synthetic-c-%[1]s"}
	]}`, suffix)
	req := httptest.NewRequest(http.MethodPost, "/api/connections/bulk", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "synthetic-") {
		t.Fatalf("bulk status %d or echoed a secret", rec.Code)
	}
	var parsed struct {
		Results []struct {
			ID      string `json:"id"`
			Success bool   `json:"success"`
		} `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
		t.Fatal(err)
	}
	want := []bool{false, true, false, false, true}
	if len(parsed.Results) != len(want) {
		t.Fatalf("got %d results, want %d", len(parsed.Results), len(want))
	}
	ids := make([]string, len(want))
	for i, result := range parsed.Results {
		if result.Success != want[i] {
			t.Errorf("result %d success=%v, want %v", i, result.Success, want[i])
		}
		ids[i] = result.ID
	}
	for _, i := range []int{1, 4} {
		conn, err := repo.GetProviderConnectionByID(ids[i])
		if err != nil || conn == nil || !strings.Contains(conn.Data, "synthetic-") {
			t.Fatalf("row %d not committed or not rehydrated; err=%v", i, err)
		}
	}
	var total, unsealed int
	if err := repo.RawDB().QueryRow(`SELECT COUNT(*), SUM(CASE WHEN data LIKE '%synthetic-%' OR secretCiphertext = '' THEN 1 ELSE 0 END) FROM providerConnections WHERE name LIKE ?`, "%"+suffix).Scan(&total, &unsealed); err != nil || total != 3 || unsealed != 0 {
		t.Fatalf("total=%d, unsealed=%d, err=%v", total, unsealed, err)
	}
}
