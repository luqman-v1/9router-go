package dashboard

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"9router/proxy/internal/auth"
	"9router/proxy/internal/db"
)

// With no idle connections, Connect and Close bracket each real transaction.
// Probe the mutex there instead of relying on scheduler timing or sleeps.
type restoreProbe struct {
	inner driver.Driver
	path  string
	check func()
}

func (p restoreProbe) Driver() driver.Driver { return p.inner }

func (p restoreProbe) Connect(context.Context) (driver.Conn, error) {
	p.check()
	conn, err := p.inner.Open(p.path)
	if err != nil {
		return nil, err
	}
	return restoreConn{conn, p.check}, nil
}

type restoreConn struct {
	driver.Conn
	check func()
}

func (c restoreConn) Close() error {
	c.check()
	return c.Conn.Close()
}

func openRestoreDB(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	t.Setenv("DATA_DIR", t.TempDir())
	raw, err := db.OpenDatabase(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	if err := db.EnsureCoreSchema(raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestImportDatabase_SerializesSnapshotThroughCommit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "restore.sqlite")
	fixture := openRestoreDB(t, path)
	var boundaries []bool
	probe := sql.OpenDB(restoreProbe{fixture.Driver(), path, func() {
		locked := !snapshotMu.TryLock()
		if !locked {
			snapshotMu.Unlock()
		}
		boundaries = append(boundaries, locked)
	}})
	defer probe.Close()
	probe.SetMaxIdleConns(0)
	rec := importDatabasePayload(t, db.NewRepo(probe), map[string]any{"providerConnections": []any{}})
	if rec.Code != http.StatusOK {
		t.Fatalf("import: %d %s", rec.Code, rec.Body.String())
	}
	if !reflect.DeepEqual(boundaries, []bool{true, true, true, true}) {
		t.Errorf("snapshot and import transaction lock boundaries = %v, want all four locked", boundaries)
	}
}

func TestImportDatabase_ForeignIDRollback(t *testing.T) {
	for _, tc := range []struct{ name, dsn string }{
		{"SQLite", filepath.Join(t.TempDir(), "restore.sqlite")},
		{"PostgreSQL", os.Getenv("TEST_PG_DSN")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.dsn == "" {
				t.Skip("TEST_PG_DSN not set; needs disposable PostgreSQL 16")
			}
			raw := openRestoreDB(t, tc.dsn)
			h := &DashboardHandler{Repo: db.NewRepo(raw)}
			own, other := uuid.NewString(), uuid.NewString()
			for _, id := range []string{own, other} {
				if _, err := raw.Exec(`INSERT INTO providerConnections(id,provider,authType,name,data,createdAt,updatedAt)
					VALUES(?,?,'oauth','original','{}','2026-01-01','2026-01-01')`, id, id); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if _, err := raw.Exec(`DELETE FROM providerConnections WHERE id=?`, id); err != nil {
						t.Error(err)
					}
				})
			}
			scope := backupScope{Sections: []string{"providers"}, Providers: []string{own}}
			rows := []any{
				map[string]any{"id": own, "provider": own, "name": "changed"},
				map[string]any{"id": other, "provider": own, "name": "collision"},
			}
			payload := map[string]any{"providerConnections": rows, "providerNodes": []any{}}
			_, err := h.importDatabase(t.Context(), payload, scope, false)
			var pg *pgconn.PgError
			var sq *sqlite.Error
			if tc.name == "PostgreSQL" {
				if !errors.As(err, &pg) || pg.Code != "23505" {
					t.Fatalf("want unique violation, got %v", err)
				}
			} else if !errors.As(err, &sq) || sq.Code() != sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY {
				t.Fatalf("want primary key conflict, got %v", err)
			}
			t.Logf("collision: %v", err)
			var n int
			if err := raw.QueryRow(`SELECT COUNT(*) FROM providerConnections WHERE id IN (?,?) AND provider=id AND name='original'`, own, other).Scan(&n); err != nil || n != 2 {
				t.Fatalf("rollback retained %d/2 original rows: %v", n, err)
			}
			payload["providerConnections"] = rows[:1]
			if _, err := h.importDatabase(t.Context(), payload, scope, false); err != nil {
				t.Fatalf("valid replacement failed: %v", err)
			}
		})
	}
}

func TestExportDatabase_RejectsInvalidScope(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)
	for _, query := range []string{"scope=", "scope=providers,", "provider=%20", "scope=providers&provider=", "scope=providers&scope=typo", "provider=%zz"} {
		t.Run(query, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/settings/database?"+query, nil)
			req.Header.Set(cliTokenHeader, auth.CLIToken())
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want 400", rec.Code)
			}
		})
	}
}

func TestDatabase_ProviderOnlyScope(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	seedScopedBackup(t, repo)
	want := exportDatabaseRequest(t, repo, "?scope=providers&provider=openai")
	if got := exportDatabaseRequest(t, repo, "?provider=openai"); !reflect.DeepEqual(got, want) {
		t.Error("provider-only export differs from a providers-section export")
	}

	// Older provider-only downloads also carried unrelated sections. They
	// must not roll back live changes when importing the selected provider.
	legacy := exportDatabaseRequest(t, repo, "")
	legacy["scope"] = map[string]any{"providers": []string{"openai"}}
	legacy["providerConnections"] = want["providerConnections"]
	if _, err := repo.RawDB().Exec(`UPDATE combos SET name='live'; UPDATE providerConnections SET name='changed'`); err != nil {
		t.Fatal(err)
	}
	rec := importDatabasePayload(t, repo, legacy)
	if rec.Code != http.StatusOK {
		t.Fatalf("import failed: %d %s", rec.Code, rec.Body.String())
	}
	var matched int
	if err := repo.RawDB().QueryRow(`SELECT (SELECT count(*) FROM combos WHERE name='live') +
		(SELECT count(*) FROM providerConnections WHERE (id='conn-openai' AND name='OpenAI') OR (id='conn-anthropic' AND name='changed'))`).Scan(&matched); err != nil {
		t.Fatal(err)
	}
	if matched != 3 {
		t.Errorf("matched %d/3: wanted restored OpenAI, untouched Anthropic and live combo", matched)
	}
}

func TestImportDatabase_RejectsOutOfScopeProviders(t *testing.T) {
	for _, tc := range []struct {
		name, key string
		row       any
	}{
		{"foreign connection", "providerConnections", map[string]any{"id": "new", "provider": "anthropic"}},
		{"foreign node", "providerNodes", map[string]any{"id": "anthropic"}},
		{"foreign connection ID", "providerConnections", map[string]any{"id": "conn-anthropic", "provider": "openai"}},
		{"missing ID", "providerConnections", map[string]any{"provider": "openai"}},
		{"malformed node", "providerNodes", "not a row"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, cleanup := setupSettingsTestDB(t)
			defer cleanup()
			seedScopedBackup(t, repo)
			before := exportDatabaseRequest(t, repo, "")
			payload := exportDatabaseRequest(t, repo, "?scope=providers&provider=openai")
			payload[tc.key] = append(payload[tc.key].([]any), tc.row)
			rec := importDatabasePayload(t, repo, payload)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want 400", rec.Code)
			}
			if !reflect.DeepEqual(before, exportDatabaseRequest(t, repo, "")) {
				t.Error("out-of-scope restore changed live data")
			}
		})
	}
}

func TestImportDatabase_RequiresSelectedPayloads(t *testing.T) {
	for _, tc := range []struct{ query, key string }{
		{"provider=openai", "providerConnections"}, {"provider=openai", "providerNodes"},
		{"scope=providers", "providerConnections"}, {"scope=apiKeys,combos", "apiKeys"},
		{"scope=combos", "combos"}, {"scope=proxyPools", "proxyPools"},
		{"scope=settings", "settings"}, {"scope=settings", "customModels"}, {"scope=settings", "pricing"},
	} {
		t.Run(tc.query+"/"+tc.key, func(t *testing.T) {
			repo, cleanup := setupSettingsTestDB(t)
			defer cleanup()
			seedScopedBackup(t, repo)
			before := exportDatabaseRequest(t, repo, "")
			payload := exportDatabaseRequest(t, repo, "?"+tc.query)
			if tc.query == "provider=openai" {
				payload["scope"] = map[string]any{"providers": []string{"openai"}}
			}
			for _, kind := range []string{"missing", "null", "wrong type"} {
				switch kind {
				case "missing":
					delete(payload, tc.key)
				case "null":
					payload[tc.key] = nil
				default:
					payload[tc.key] = "wrong"
				}
				rec := importDatabasePayload(t, repo, payload)
				if rec.Code != http.StatusBadRequest || !reflect.DeepEqual(before, exportDatabaseRequest(t, repo, "")) {
					t.Errorf("%s: status %d, remaining connections: %v; want 400 and no changes", kind, rec.Code, connectionIDs(t, repo))
				}
			}
		})
	}
}

func TestImportDatabase_RejectsInvalidScopedRowID(t *testing.T) {
	for _, tc := range []struct {
		section, key string
		id           any
	}{
		{"apiKeys", "apiKeys", nil}, {"apiKeys", "apiKeys", 123}, {"apiKeys", "apiKeys", " \t"},
		{"providers", "providerConnections", nil}, {"providers", "providerNodes", nil},
		{"combos", "combos", nil}, {"proxyPools", "proxyPools", nil}, {"settings", "customModels", nil},
	} {
		t.Run(tc.key, func(t *testing.T) {
			repo, cleanup := setupSettingsTestDB(t)
			defer cleanup()
			seedScopedBackup(t, repo)
			if err := repo.SetKV("customModels", "test|demo|llm", `{"providerAlias":"test","id":"demo"}`); err != nil {
				t.Fatal(err)
			}
			if _, err := repo.RawDB().Exec(`INSERT INTO api_key_model_access(api_key_id, model, created_at) VALUES ('key-1', 'demo', '2026-01-01')`); err != nil {
				t.Fatal(err)
			}
			before := exportDatabaseRequest(t, repo, "")
			payload := exportDatabaseRequest(t, repo, "?scope="+tc.section)
			rows := payload[tc.key].([]any)
			row := rows[len(rows)-1].(map[string]any)
			if tc.id == nil {
				delete(row, "id")
			} else {
				row["id"] = tc.id
			}
			rec := importDatabasePayload(t, repo, payload)
			if rec.Code != http.StatusBadRequest || len(snapshotFiles(t, snapshotPrefixSafety)) != 0 {
				t.Errorf("status %d; want 400 before taking a safety snapshot", rec.Code)
			}
			if !reflect.DeepEqual(before, exportDatabaseRequest(t, repo, "")) {
				t.Error("invalid scoped row changed the database")
			}
		})
	}
}

func TestImportDatabase_ExplicitEmptyScopeData(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	providers := exportDatabaseRequest(t, repo, "?provider=openai")
	settings := exportDatabaseRequest(t, repo, "?scope=settings")
	keys := exportDatabaseRequest(t, repo, "?scope=apiKeys")
	seedScopedBackup(t, repo)
	fullKeys := exportDatabaseRequest(t, repo, "?scope=apiKeys")
	fullKeys["apiKeys"].([]any)[0].(map[string]any)["note"] = "synthetic"
	for _, payload := range []map[string]any{keys, fullKeys} {
		rec := importDatabasePayload(t, repo, payload)
		if rec.Code != http.StatusOK || !reflect.DeepEqual(payload, exportDatabaseRequest(t, repo, "?scope=apiKeys")) {
			t.Fatalf("scoped API key round trip failed: %d", rec.Code)
		}
	}
	if err := repo.UpdateSettingsRaw(map[string]any{"password": "synthetic", "theme": "dark"}); err != nil {
		t.Fatal(err)
	}
	for _, payload := range []map[string]any{providers, settings} {
		if rec := importDatabasePayload(t, repo, payload); rec.Code != http.StatusOK {
			t.Fatalf("empty export rejected: %d %s", rec.Code, rec.Body.String())
		}
	}
	if ids := connectionIDs(t, repo); len(ids) != 1 || ids[0] != "conn-anthropic" {
		t.Errorf("remaining connections: %v; want only Anthropic", ids)
	}
	live, err := repo.GetSettingsRaw()
	if err != nil || live["password"] != "synthetic" || live["theme"] != nil {
		t.Errorf("empty settings restore should clear theme but preserve live password: %v", err)
	}
}

func TestImportDatabase_RejectsInvalidScope(t *testing.T) {
	for _, tc := range []struct {
		name  string
		scope any
	}{
		{"null", nil},
		{"not an object", "apiKeys"},
		{"empty", map[string]any{}},
		{"unknown field", map[string]any{"sections": []string{"providers"}, "provider": []string{"openai"}}},
		{"unknown section", map[string]any{"sections": []string{"connections"}}},
		{"mixed sections", map[string]any{"sections": []string{"providers", "typo"}}},
		{"empty sections", map[string]any{"sections": []string{}}},
		{"not a list", map[string]any{"sections": "providers"}},
		{"null providers", map[string]any{"sections": []string{"providers"}, "providers": nil}},
		{"empty providers", map[string]any{"sections": []string{"providers"}, "providers": []string{}}},
		{"blank provider", map[string]any{"providers": []string{" "}}},
		{"mixed types", map[string]any{"providers": []any{"openai", 123}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, cleanup := setupSettingsTestDB(t)
			defer cleanup()
			seedScopedBackup(t, repo)
			before := exportDatabaseRequest(t, repo, "")
			rec := importDatabasePayload(t, repo, map[string]any{"scope": tc.scope, "providerConnections": []any{}})
			if rec.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want 400", rec.Code)
			}
			if !reflect.DeepEqual(before, exportDatabaseRequest(t, repo, "")) {
				t.Errorf("invalid scope changed live data; remaining connections: %v", connectionIDs(t, repo))
			}
		})
	}
}
