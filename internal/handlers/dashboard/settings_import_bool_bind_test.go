package dashboard

import (
	"bytes"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/auth"
)

// A restored backup must rebind the isActive columns as the Go bool, not the
// SQLite 0/1 int: PostgreSQL declares providerConnections/proxyPools/apiKeys
// isActive BOOLEAN and rejects the integer (SQLSTATE 42804), which made every
// dashboard restore fail on a PG install. apiKeys.hardCutoff stays INTEGER on
// both engines and keeps its int bind.
func TestSettingsImportBindsIsActiveAsBool(t *testing.T) {
	authTestEnv(t)
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	payload := map[string]any{
		"providerConnections": []any{
			map[string]any{"id": "pc-off", "provider": "gemini-cli", "authType": "oauth",
				"name": "off row", "isActive": false, "data": "{}"},
			map[string]any{"id": "pc-on", "provider": "gemini-cli", "authType": "oauth",
				"name": "on row", "isActive": true, "data": "{}"},
			// A missing field restores as true, the documented default.
			map[string]any{"id": "pc-missing", "provider": "gemini-cli", "authType": "oauth",
				"name": "no flag", "data": "{}"},
		},
		"proxyPools": []any{
			map[string]any{"id": "pp-off", "isActive": false, "data": "{}"},
		},
		"apiKeys": []any{
			map[string]any{"id": "ak-on", "key": "sk-x", "name": "k", "isActive": true, "hardCutoff": false},
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/settings/database", bytes.NewReader(body))
	req.Header.Set(cliTokenHeader, auth.CLIToken())
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("import status = %d: %s", rec.Code, rec.Body.String())
	}

	var off, on, missing int
	for id, dest := range map[string]*int{"pc-off": &off, "pc-on": &on, "pc-missing": &missing} {
		if err := repo.RawDB().QueryRow(`SELECT isActive FROM providerConnections WHERE id = ?`, id).Scan(dest); err != nil {
			t.Fatalf("read %s: %v", id, err)
		}
	}
	if off != 0 {
		t.Errorf("isActive=false restored as %d, want 0", off)
	}
	if on != 1 {
		t.Errorf("isActive=true restored as %d, want 1", on)
	}
	if missing != 1 {
		t.Errorf("missing isActive restored as %d, want 1 (documented default)", missing)
	}

	var poolOff int
	if err := repo.RawDB().QueryRow(`SELECT isActive FROM proxyPools WHERE id = 'pp-off'`).Scan(&poolOff); err != nil {
		t.Fatalf("read pool: %v", err)
	}
	if poolOff != 0 {
		t.Errorf("proxyPools isActive=false restored as %d, want 0", poolOff)
	}

	var keyActive, hardCutoff int
	if err := repo.RawDB().QueryRow(`SELECT isActive, hardCutoff FROM apiKeys WHERE id = 'ak-on'`).Scan(&keyActive, &hardCutoff); err != nil {
		t.Fatalf("read key: %v", err)
	}
	if keyActive != 1 {
		t.Errorf("apiKeys isActive restored as %d, want 1", keyActive)
	}
	if hardCutoff != 0 {
		t.Errorf("apiKeys hardCutoff restored as %d, want 0 (INTEGER column, int bind)", hardCutoff)
	}
}

// boolValue keeps boolToInt's default (a missing field restores as true) while
// returning the Go bool the PG-declared columns bind natively.
// boolToInt is the INTEGER-column twin of boolValue: the same int-shaped
// backup value must read the same way through both helpers, or a restored
// hardCutoff and its isActive neighbour disagree.
func TestBoolToIntReadsIntShapedBackups(t *testing.T) {
	for _, v := range []any{false, int64(0), 0, float64(0)} {
		if got := boolToInt(v); got != 0 {
			t.Errorf("boolToInt(%v) = %d, want 0", v, got)
		}
	}
	for _, v := range []any{true, int64(1), 1, float64(1)} {
		if got := boolToInt(v); got != 1 {
			t.Errorf("boolToInt(%v) = %d, want 1", v, got)
		}
	}
	if got := boolToInt(nil); got != 1 {
		t.Errorf("boolToInt(nil) = %d, want 1 (the historical default)", got)
	}
}

func TestBoolValueDefault(t *testing.T) {
	if !boolValue(nil) {
		t.Error("boolValue(nil) = false, want true (the documented default)")
	}
	if boolValue(false) {
		t.Error("boolValue(false) = true, want false")
	}
	if !boolValue(true) {
		t.Error("boolValue(true) = false, want true")
	}
	if !boolValue("not a bool") {
		t.Error("boolValue(non-bool) = false, want true (the documented default)")
	}
	// The spelling pre-normalizeBool and the Node-era exporter wrote: 0/1
	// integers, not JSON booleans. Reading 0 as true would silently enable a
	// disabled row on restore.
	for _, v := range []any{int64(0), 0, float64(0)} {
		if boolValue(v) {
			t.Errorf("boolValue(%v) = true, want false", v)
		}
	}
	for _, v := range []any{int64(1), 1, float64(1)} {
		if !boolValue(v) {
			t.Errorf("boolValue(%v) = false, want true", v)
		}
	}
}
