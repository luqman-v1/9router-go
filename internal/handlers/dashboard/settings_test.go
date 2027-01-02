package dashboard

import (
	"archive/zip"
	"bytes"
	"context"
	json "encoding/json/v2"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"9router/proxy/internal/auth"
	"9router/proxy/internal/db"
)

func setupSettingsTestDB(t *testing.T) (*db.Repo, func()) {
	t.Helper()
	t.Setenv("DATA_DIR", t.TempDir())
	repo, cleanup := setupTestDB(t)

	stmts := []string{
		`CREATE TABLE IF NOT EXISTS providerNodes (
			id TEXT PRIMARY KEY,
			type TEXT,
			name TEXT,
			data TEXT NOT NULL,
			createdAt TEXT NOT NULL,
			updatedAt TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS proxyPools (
			id TEXT PRIMARY KEY,
			isActive INTEGER DEFAULT 1,
			testStatus TEXT,
			data TEXT NOT NULL,
			createdAt TEXT NOT NULL,
			updatedAt TEXT NOT NULL
		)`,
	}
	for _, stmt := range stmts {
		if _, err := repo.RawDB().Exec(stmt); err != nil {
			cleanup()
			t.Fatalf("failed to create table: %v", err)
		}
	}
	return repo, cleanup
}

func TestHandleUpdateSettings_ProviderThinkingMode(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	put := func(body string) int {
		req := httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code
	}

	if code := put(`{"providerThinking":{"cline":{"mode":"high"}}}`); code != http.StatusOK {
		t.Fatalf("a level mode: status = %d, want 200", code)
	}
	if code := put(`{"providerThinking":{"openai":{"mode":"on"}}}`); code != http.StatusOK {
		t.Fatalf("a switch mode: status = %d, want 200", code)
	}
	if code := put(`{"providerThinking":{"gemini":{"mode":"banana"}}}`); code != http.StatusBadRequest {
		t.Fatalf("an unknown mode: status = %d, want 400", code)
	}
	if code := put(`{"providerThinking":{"gemini":{"mode":"none"}}}`); code != http.StatusOK {
		t.Fatalf("none is an effort mode: status = %d, want 200", code)
	}
	if code := put(`{"providerThinking":{"gemini":"high"}}`); code != http.StatusBadRequest {
		t.Fatalf("a malformed entry: status = %d, want 400", code)
	}
}

// TestHandleUpdateSettings_RejectsANonNumericQuota pins the boundary: a
// quota written as a string reads back as zero, and zero is "no limit" on the
// rate limiter. The dashboard has to refuse the value instead of storing a
// quota that is silently unlimited.
func TestHandleUpdateSettings_RejectsANonNumericQuota(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	put := func(body string) int {
		req := httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code
	}

	if code := put(`{"defaultRpm":100}`); code != http.StatusOK {
		t.Fatalf("a numeric quota: status = %d, want 200", code)
	}
	for _, key := range []string{"defaultRpm", "defaultTpm", "defaultConcurrency"} {
		if code := put(`{"` + key + `":"100"}`); code != http.StatusBadRequest {
			t.Fatalf("%s as a string: status = %d, want 400", key, code)
		}
	}
	raw, err := repo.GetSettingsRaw()
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	if got := raw["defaultRpm"]; got != float64(100) {
		t.Errorf("defaultRpm = %v, want the stored number", got)
	}
}

// TestHandleUpdateSettings_BlankOidcClientSecretPreservesStored pins the
// issue #1749 contract: the SSO form sends oidcClientSecret only when the
// operator typed a new value, and a blank value in a PUT must not wipe the
// stored secret — UpdateSettingsRaw merges key by key, so the handler has
// to drop the blank key before the write.
func TestHandleUpdateSettings_BlankOidcClientSecretPreservesStored(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	const storedSecret = "super-secret-idp-client-value"
	if err := repo.UpdateSettingsRaw(map[string]any{
		"oidcClientSecret": storedSecret,
		"oidcIssuerUrl":    "https://idp.example.com",
	}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}

	put := func(body string) (int, string) {
		req := httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}

	tests := []struct {
		name       string
		body       string
		wantSecret string
	}{
		{
			name:       "a blank secret keeps the stored value",
			body:       `{"oidcClientSecret":"","oidcClientId":"rotated-client-id"}`,
			wantSecret: storedSecret,
		},
		{
			name:       "a whitespace-only secret keeps the stored value",
			body:       `{"oidcClientSecret":"   ","oidcClientId":"rotated-client-id"}`,
			wantSecret: storedSecret,
		},
		{
			name:       "a non-empty secret replaces the stored value",
			body:       `{"oidcClientSecret":"rotated-secret","oidcClientId":"rotated-client-id"}`,
			wantSecret: "rotated-secret",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if code, body := put(tt.body); code != http.StatusOK {
				t.Fatalf("PUT /api/settings: status = %d, want 200: %s", code, body)
			}
			raw, err := repo.GetSettingsRaw()
			if err != nil {
				t.Fatalf("read settings: %v", err)
			}
			if raw["oidcClientSecret"] != tt.wantSecret {
				t.Errorf("oidcClientSecret = %#v, want %#v", raw["oidcClientSecret"], tt.wantSecret)
			}
			// The other fields in the same payload still land.
			if raw["oidcClientId"] != "rotated-client-id" {
				t.Errorf("oidcClientId = %#v, want %q", raw["oidcClientId"], "rotated-client-id")
			}
		})
	}
}

func TestHandleUpdateSettings_PasswordChange(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	// Settings persist without a password yet.
	req := httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(`{"requireLogin":true}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for settings update, got %d: %s", rec.Code, rec.Body.String())
	}

	// First-time password set: no current password required.
	req = httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(`{"newPassword":"s3cret-pass","currentPassword":""}`))
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for first password set, got %d: %s", rec.Code, rec.Body.String())
	}

	raw, err := repo.GetSettingsRaw()
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	hash, _ := raw["password"].(string)
	if hash == "" {
		t.Fatal("expected a stored password hash")
	}
	if hash == "s3cret-pass" {
		t.Fatal("password must be stored hashed, not plaintext")
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte("s3cret-pass")); err != nil {
		t.Errorf("stored hash does not match the new password: %v", err)
	}

	// Response must expose hasPassword and never the hash.
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body["hasPassword"] != true {
		t.Errorf("expected hasPassword=true, got %v", body["hasPassword"])
	}
	if _, leaked := body["password"]; leaked {
		t.Error("password hash must not be returned to the dashboard")
	}

	// Wrong current password is rejected.
	req = httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(`{"newPassword":"other","currentPassword":"nope"}`))
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 for wrong current password, got %d: %s", rec.Code, rec.Body.String())
	}

	// Correct current password rotates the hash.
	req = httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(`{"newPassword":"rotated-pass","currentPassword":"s3cret-pass"}`))
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 for password rotation, got %d: %s", rec.Code, rec.Body.String())
	}
	h := &DashboardHandler{Repo: repo}
	if !h.verifyDashboardPassword("rotated-pass") {
		t.Error("rotated password should verify")
	}
	if h.verifyDashboardPassword("s3cret-pass") {
		t.Error("old password should no longer verify")
	}
	if h.verifyDashboardPassword("") {
		t.Error("empty password should never verify")
	}
}

func TestHandleUpdateSettings_EnforcesConfiguredInitialPassword(t *testing.T) {
	t.Setenv("INITIAL_PASSWORD", "ops-secret-123")
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	for _, bad := range []string{"", defaultInitialPassword, "wrong"} {
		body := `{"newPassword":"attacker-pass","currentPassword":"` + bad + `"}`
		req := httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("currentPassword=%q: got status %d, want 401: %s", bad, rec.Code, rec.Body.String())
		}
	}

	req := httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(`{"newPassword":"rotated-ops-pass","currentPassword":"ops-secret-123"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with configured INITIAL_PASSWORD, got %d: %s", rec.Code, rec.Body.String())
	}
	h := &DashboardHandler{Repo: repo}
	if !h.verifyDashboardPassword("rotated-ops-pass") {
		t.Error("new password should verify after update")
	}
}

func TestHandleExportDatabase_RequiresPassword(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	// No password configured and no INITIAL_PASSWORD → reject.
	req := httptest.NewRequest(http.MethodGet, "/api/settings/database", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without credentials, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Invalid password") {
		t.Errorf("expected Next-style error body, got %s", rec.Body.String())
	}
	// Local CLI token skips password re-auth (Next parity).
	req = httptest.NewRequest(http.MethodGet, "/api/settings/database", nil)
	req.Header.Set(cliTokenHeader, auth.CLIToken())
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for CLI token, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleExportImportDatabase_RoundTrip(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	seed := []string{
		`INSERT INTO providerConnections (id, provider, authType, name, email, priority, isActive, data, createdAt, updatedAt)
		 VALUES ('conn-1', 'openai', 'apikey', 'Primary', 'a@b.c', 1, 1, '{"apiKey":"sk-test","model":"gpt"}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt)
		 VALUES ('combo-1', 'fast', 'fallback', '["gpt","gemini"]', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		`INSERT INTO apiKeys (id, key, name, machineId, isActive, createdAt)
		 VALUES ('key-1', 'sk-cli-1', 'cli', 'm1', 1, '2026-01-01T00:00:00Z')`,
		`INSERT INTO kv (scope, key, value) VALUES ('pricing', 'openai', '{"gpt":1.0}')`,
		`INSERT INTO providerNodes (id, type, name, data, createdAt, updatedAt)
		 VALUES ('node-1', 'custom', 'local', '{"baseUrl":"http://x"}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		`INSERT INTO proxyPools (id, isActive, testStatus, data, createdAt, updatedAt)
		 VALUES ('pool-1', 1, 'passed', '{"type":"http","proxyUrl":"http://127.0.0.1:8080"}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
	}
	for _, stmt := range seed {
		if _, err := repo.RawDB().Exec(stmt); err != nil {
			t.Fatalf("seed failed: %v", err)
		}
	}

	// Export with the CLI token.
	req := httptest.NewRequest(http.MethodGet, "/api/settings/database", nil)
	req.Header.Set(cliTokenHeader, auth.CLIToken())
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("export failed: %d %s", rec.Code, rec.Body.String())
	}
	exported := rec.Body.Bytes()

	var payload map[string]any
	if err := json.Unmarshal(exported, &payload); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	connections, _ := payload["providerConnections"].([]any)
	if len(connections) != 1 {
		t.Fatalf("expected 1 exported connection, got %d", len(connections))
	}
	conn := connections[0].(map[string]any)
	if conn["provider"] != "openai" {
		t.Errorf("expected provider=openai, got %v", conn["provider"])
	}
	if _, nested := conn["apiKey"]; !nested {
		t.Error("data blob fields should be merged into the exported row")
	}
	if _, hasData := conn["data"]; hasData {
		t.Error("raw data column should not survive the merge")
	}
	if active, ok := conn["isActive"].(bool); !ok || !active {
		t.Errorf("isActive should export as a boolean, got %#v", conn["isActive"])
	}
	if combos, _ := payload["combos"].([]any); len(combos) != 1 {
		t.Errorf("expected 1 combo, got %d", len(combos))
	}
	pricing, _ := payload["pricing"].(map[string]any)
	if _, ok := pricing["openai"]; !ok {
		t.Error("expected pricing.openai to be exported")
	}

	// Wipe, then restore from the backup.
	wipes := []string{
		`DELETE FROM providerConnections`,
		`DELETE FROM combos`,
		`DELETE FROM apiKeys`,
		`DELETE FROM providerNodes`,
		`DELETE FROM proxyPools`,
		`DELETE FROM kv`,
	}
	for _, stmt := range wipes {
		if _, err := repo.RawDB().Exec(stmt); err != nil {
			t.Fatalf("wipe failed: %v", err)
		}
	}

	req = httptest.NewRequest(http.MethodPost, "/api/settings/database", bytes.NewReader(exported))
	req.Header.Set(cliTokenHeader, auth.CLIToken())
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("import failed: %d %s", rec.Code, rec.Body.String())
	}

	var conns []string
	rows, err := repo.RawDB().Query(`SELECT data FROM providerConnections`)
	if err != nil {
		t.Fatalf("query restored connections: %v", err)
	}
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			rows.Close()
			t.Fatalf("scan: %v", err)
		}
		conns = append(conns, data)
	}
	rows.Close()
	if len(conns) != 1 {
		t.Fatalf("expected 1 restored connection, got %d", len(conns))
	}
	if !strings.Contains(conns[0], "sk-test") || !strings.Contains(conns[0], `"model":"gpt"`) {
		t.Errorf("restored data blob lost fields: %s", conns[0])
	}

	var comboModels string
	if err := repo.RawDB().QueryRow(`SELECT models FROM combos`).Scan(&comboModels); err != nil {
		t.Fatalf("query restored combo: %v", err)
	}
	if !strings.Contains(comboModels, "gemini") {
		t.Errorf("restored combo models wrong: %s", comboModels)
	}

	var pricingValue string
	if err := repo.RawDB().QueryRow(`SELECT value FROM kv WHERE scope='pricing' AND key='openai'`).Scan(&pricingValue); err != nil {
		t.Fatalf("query restored pricing: %v", err)
	}
	if !strings.Contains(pricingValue, "1") {
		t.Errorf("restored pricing wrong: %s", pricingValue)
	}

	var apiKey string
	if err := repo.RawDB().QueryRow(`SELECT key FROM apiKeys`).Scan(&apiKey); err != nil || apiKey != "sk-cli-1" {
		t.Errorf("restored api key wrong: %q err=%v", apiKey, err)
	}
}

// TestHandleExportDatabase_PrettyJSON pins the download the profile page hands
// the user: a plain JSON file (issue #160), pretty-printed with the same
// two-space indentation upstream's JSON.stringify(payload, null, 2) produces so
// a saved backup is readable as-is. The Content-Disposition header must name a
// .json file, otherwise the browser saves it without the extension the import
// picker looks for.
func TestHandleExportDatabase_PrettyJSON(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	if _, err := repo.RawDB().Exec(
		`INSERT INTO providerConnections (id, provider, authType, isActive, priority, data, createdAt, updatedAt)
		 VALUES ('conn-json', 'deepseek', 'apikey', 1, 1, '{"apiKey":"sk-json","model":"deepseek-chat"}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
	); err != nil {
		t.Fatalf("seed failed: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/settings/database", nil)
	req.Header.Set(cliTokenHeader, auth.CLIToken())
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("export failed: %d %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("expected Content-Type application/json, got %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, ".json") {
		t.Errorf("expected a .json download filename, got Content-Disposition %q", cd)
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("\n  \"")) {
		t.Error("the download must be indented for reading")
	}

	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	connections, _ := payload["providerConnections"].([]any)
	if len(connections) != 1 {
		t.Fatalf("expected 1 exported connection, got %d", len(connections))
	}
}

// TestHandleImportDatabase_LegacyZipArchive keeps the older .zip backups
// restorable: a user who downloaded one before the JSON-only export must still
// be able to load it.
func TestHandleImportDatabase_LegacyZipArchive(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	payload := `{"settings":{"requireLogin":true},"providerConnections":[{"id":"conn-zip","provider":"deepseek","authType":"apikey","isActive":true,"priority":1,"apiKey":"sk-zip"}],"customModels":[]}`
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	f, err := zw.Create("9router-backup.json")
	if err != nil {
		t.Fatalf("create zip entry: %v", err)
	}
	if _, err := f.Write([]byte(payload)); err != nil {
		t.Fatalf("write zip entry: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/settings/database", bytes.NewReader(buf.Bytes()))
	req.Header.Set(cliTokenHeader, auth.CLIToken())
	req.Header.Set("Content-Type", "application/zip")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("import zip failed: %d %s", rec.Code, rec.Body.String())
	}

	var data string
	if err := repo.RawDB().QueryRow(`SELECT data FROM providerConnections WHERE id='conn-zip'`).Scan(&data); err != nil {
		t.Fatalf("query restored connection: %v", err)
	}
	if !strings.Contains(data, "sk-zip") {
		t.Errorf("expected restored connection with sk-zip, got %s", data)
	}
}

// The backup file lands in the user's Downloads folder and gets shared like
// any other file, so credentials must not travel in it: the dashboard
// password hash and the live OIDC client secret are stripped, while ordinary
// settings still restore. See issue #35.
func TestHandleExportDatabase_StripsSecrets(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	const passwordHash = "$2a$10$BI.8Ja5GPfZ36AD1n.UFtuUuoh9CDUyIhpzyzpnIFYMesO.fbe.fe"
	const oidcSecret = "super-secret-idp-client-value"
	seeded := map[string]any{
		"password":         passwordHash,
		"oidcClientSecret": oidcSecret,
		"oidcIssuerUrl":    "https://idp.example.com",
		"requireLogin":     true,
	}
	if err := repo.UpdateSettingsRaw(seeded); err != nil {
		t.Fatalf("seed settings: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/settings/database", nil)
	req.Header.Set(cliTokenHeader, auth.CLIToken())
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("export failed: %d %s", rec.Code, rec.Body.String())
	}
	exported := rec.Body.Bytes()

	var payload map[string]any
	if err := json.Unmarshal(exported, &payload); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	settings, ok := payload["settings"].(map[string]any)
	if !ok {
		t.Fatalf("expected a settings object in the backup, got %#v", payload["settings"])
	}

	for _, key := range []string{"password", "oidcClientSecret"} {
		if _, leaked := settings[key]; leaked {
			t.Errorf("%s must not be written to the backup file", key)
		}
	}
	// hasPassword is a response-only derived field. Restoring it into the
	// settings row would persist a value that nothing reads back.
	if _, injected := settings["hasPassword"]; injected {
		t.Error("backup must not carry the derived hasPassword field")
	}
	// Stripping must be surgical — non-secret settings still restore.
	if settings["oidcIssuerUrl"] != "https://idp.example.com" {
		t.Errorf("non-secret settings must survive, got %#v", settings["oidcIssuerUrl"])
	}
	if requireLogin, ok := settings["requireLogin"].(bool); !ok || !requireLogin {
		t.Errorf("requireLogin must survive, got %#v", settings["requireLogin"])
	}

	// Neither credential may appear anywhere in the serialized bytes.
	if strings.Contains(string(exported), passwordHash) {
		t.Error("password hash leaked into the backup bytes")
	}
	if strings.Contains(string(exported), oidcSecret) {
		t.Error("oidc client secret leaked into the backup bytes")
	}
}

// A sanitised backup must restore configuration without ever downgrading auth:
// import wipes the settings row, so if the stripped keys were simply absent the
// dashboard would fall back to the well-known default password and lose OIDC.
// See issue #35.
func TestHandleImportDatabase_PreservesLiveSecrets(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	const oidcSecret = "super-secret-idp-client-value"
	hash, err := bcrypt.GenerateFromPassword([]byte("live-pass"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateSettingsRaw(map[string]any{
		"password":         string(hash),
		"oidcClientSecret": oidcSecret,
		"oidcIssuerUrl":    "https://idp.example.com",
	}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}

	// A backup as this build writes it: no secret keys at all.
	backup := map[string]any{
		"settings":            map[string]any{"oidcIssuerUrl": "https://idp.example.com", "requireLogin": true},
		"providerConnections": []any{},
		"combos":              []any{},
		"apiKeys":             []any{},
	}
	body, err := json.Marshal(backup)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/settings/database", bytes.NewReader(body))
	req.Header.Set(cliTokenHeader, auth.CLIToken())
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("import failed: %d %s", rec.Code, rec.Body.String())
	}

	restored, err := repo.GetSettingsRaw()
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	if restored["password"] != string(hash) {
		t.Errorf("import must keep the live password hash, got %#v", restored["password"])
	}
	if restored["oidcClientSecret"] != oidcSecret {
		t.Errorf("import must keep the live oidc client secret, got %#v", restored["oidcClientSecret"])
	}
	// The payload still wins for everything it does carry.
	if restored["oidcIssuerUrl"] != "https://idp.example.com" {
		t.Errorf("payload settings must be restored, got %#v", restored["oidcIssuerUrl"])
	}
	if requireLogin, ok := restored["requireLogin"].(bool); !ok || !requireLogin {
		t.Errorf("requireLogin must be restored, got %#v", restored["requireLogin"])
	}

	// An empty secret in the payload means "not present here", not "clear
	// it" — it must not wipe the hash either.
	body, err = json.Marshal(map[string]any{
		"settings":            map[string]any{"password": "", "oidcClientSecret": ""},
		"providerConnections": []any{},
		"combos":              []any{},
		"apiKeys":             []any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/settings/database", bytes.NewReader(body))
	req.Header.Set(cliTokenHeader, auth.CLIToken())
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("second import failed: %d %s", rec.Code, rec.Body.String())
	}
	emptied, err := repo.GetSettingsRaw()
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	if emptied["password"] != string(hash) {
		t.Errorf("an empty payload password must not clear the stored hash, got %#v", emptied["password"])
	}
	if emptied["oidcClientSecret"] != oidcSecret {
		t.Errorf("an empty payload secret must not clear the stored value, got %#v", emptied["oidcClientSecret"])
	}
}

// A legacy backup taken before the export sanitiser still carries its own
// password hash, and that value must win over the live one — otherwise
// restoring an old backup would silently keep the current password instead of
// the one the user asked to go back to.
func TestHandleImportDatabase_LegacyBackupPasswordWins(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	live, err := bcrypt.GenerateFromPassword([]byte("live-pass"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := bcrypt.GenerateFromPassword([]byte("legacy-pass"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateSettingsRaw(map[string]any{"password": string(live)}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}

	body, err := json.Marshal(map[string]any{
		"settings":            map[string]any{"password": string(legacy)},
		"providerConnections": []any{},
		"combos":              []any{},
		"apiKeys":             []any{},
	})
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/settings/database", bytes.NewReader(body))
	req.Header.Set(cliTokenHeader, auth.CLIToken())
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("import failed: %d %s", rec.Code, rec.Body.String())
	}

	restored, err := repo.GetSettingsRaw()
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	if restored["password"] != string(legacy) {
		t.Error("a backup carrying its own password hash must win over the live one")
	}
}

// TestHandleImportDatabase_ClientContract pins the wire contract the Svelte
// dashboard uses: a raw JSON body (never multipart/form-data) and the
// x-9r-password header for re-auth, matching Next's settings/database route.
func TestHandleImportDatabase_ClientContract(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	payload := `{"settings":{"requireLogin":false},"providerConnections":[],"customModels":[]}`

	// Multipart uploads (the pre-fix client) are rejected, not silently ignored.
	body := &bytes.Buffer{}
	mw := multipart.NewWriter(body)
	fw, err := mw.CreateFormFile("file", "backup.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write([]byte(payload)); err != nil {
		t.Fatal(err)
	}
	mw.Close()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/settings/database", body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Invalid database payload") {
		t.Fatalf("multipart upload should be rejected, got %d %s", rec.Code, rec.Body.String())
	}

	// Raw JSON restores the data.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/settings/database", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(cliTokenHeader, auth.CLIToken())
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("raw JSON import failed: %d %s", rec.Code, rec.Body.String())
	}

	// Once a password is set, the x-9r-password header must authorize too.
	hash, err := bcrypt.GenerateFromPassword([]byte("s3cret-pass"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateSettingsRaw(map[string]any{"password": string(hash)}); err != nil {
		t.Fatal(err)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/settings/database", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(passwordHeader, "s3cret-pass")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("password header should authorize import: %d %s", rec.Code, rec.Body.String())
	}

	// The authorized import above wiped the settings row and re-inserted only
	// payload["settings"], so the stored hash is gone. Re-arm it, otherwise this
	// negative case would be answered by the default-password fallback rather
	// than by bcrypt and would keep passing even if header auth were broken.
	if err := repo.UpdateSettingsRaw(map[string]any{"password": string(hash)}); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name     string
		password string
	}{
		{"wrong password", "wrong"},
		// The upstream default must not authorize once a password is stored.
		{"default password", defaultInitialPassword},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec = httptest.NewRecorder()
			req = httptest.NewRequest(http.MethodPost, "/api/settings/database", strings.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(passwordHeader, tc.password)
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("expected 401 for %q, got %d: %s", tc.password, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestHandleProxyTest_ValidatesTestURLAndHonorsContext(t *testing.T) {
	t.Run("rejects invalid testUrl scheme with 400", func(t *testing.T) {
		repo, cleanup := setupSettingsTestDB(t)
		defer cleanup()
		h := NewDashboardHandler(repo)

		for _, badURL := range []string{"file:///etc/passwd", "not-a-url", "ftp://example.com"} {
			body := `{"proxyUrl":"http://127.0.0.1:8080","testUrl":"` + badURL + `"}`
			req := httptest.NewRequest(http.MethodPost, "/api/settings/proxy-test", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()

			h.HandleProxyTest(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("testUrl %q: status = %d, want 400: %s", badURL, rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "Invalid test URL") {
				t.Fatalf("testUrl %q: expected Invalid test URL message, got %s", badURL, rec.Body.String())
			}
		}
	})

	t.Run("honors canceled request context", func(t *testing.T) {
		unblock := make(chan struct{})
		proxySrv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-unblock:
			}
		}))
		t.Cleanup(func() {
			close(unblock)
			proxySrv.Close()
		})

		repo, cleanup := setupSettingsTestDB(t)
		defer cleanup()
		h := NewDashboardHandler(repo)

		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()

		body := `{"proxyUrl":"` + proxySrv.URL + `","testUrl":"http://example.com","timeoutMs":3000}`
		req := httptest.NewRequest(http.MethodPost, "/api/settings/proxy-test", strings.NewReader(body)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		start := time.Now()
		h.HandleProxyTest(rec, req)
		if elapsed := time.Since(start); elapsed >= time.Second {
			t.Fatalf("HandleProxyTest ignored request context, took %v", elapsed)
		}
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "context deadline exceeded") {
			t.Fatalf("expected context deadline exceeded in body, got %s", rec.Body.String())
		}
	})
}
