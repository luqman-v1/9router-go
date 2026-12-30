package dashboard

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"9router/proxy/internal/auth"
)

// Every import first takes a safety snapshot: the restore wipes the dashboard
// tables, so a payload that turns out wrong must leave the pre-import state
// recoverable (9router-pro pro.3/pro.5).
func TestImportDatabase_TakesSafetySnapshotBeforeWipe(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	dataDir := t.TempDir()
	t.Setenv("DATA_DIR", dataDir)
	router := setupTestRouter(repo)

	if _, err := repo.RawDB().Exec(
		`INSERT INTO providerConnections (id, provider, authType, name, email, priority, isActive, data, createdAt, updatedAt)
		 VALUES ('conn-before', 'openai', 'apikey', 'Before', 'a@b.c', 1, 1, '{"apiKey":"***"}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
	); err != nil {
		t.Fatalf("seed: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/settings/database",
		bytes.NewReader([]byte(`{"providerConnections":[]}`)))
	req.Header.Set(cliTokenHeader, auth.CLIToken())
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("import failed: %d %s", rec.Code, rec.Body.String())
	}

	snapshots, err := filepath.Glob(filepath.Join(dataDir, "backups", "9router-safety-*.json"))
	if err != nil {
		t.Fatalf("glob snapshots: %v", err)
	}
	if len(snapshots) != 1 {
		t.Fatalf("expected 1 safety snapshot, got %d (%v)", len(snapshots), snapshots)
	}
	body, err := os.ReadFile(snapshots[0])
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	// The snapshot must hold the PRE-import state, not the wiped one: the
	// connection the import deleted has to exist in the copy.
	if !strings.Contains(string(body), "conn-before") {
		t.Errorf("safety snapshot does not carry the pre-import connection: %s", body)
	}
}
