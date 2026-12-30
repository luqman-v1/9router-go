package db

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/vault"
)

// Direct WithConnectionImport differential (§4.H): same contract on SQLite
// and on PostgreSQL when TEST_PG_DSN is set; pg-smoke runs it by name.
func TestConnectionImportRunsOnBothEngines(t *testing.T) {
	ctx := context.Background()
	exercise := func(t *testing.T, repo *Repo, prefix string) {
		t.Helper()
		v, err := vault.New([]byte("01234567890123456789012345678901"))
		if err != nil {
			t.Fatalf("build vault: %v", err)
		}
		repo.SetVault(v)
		provider := prefix + "-provider"
		insert := func(b *ConnectionImport, id, name, key string) error {
			return b.InsertAPIKey(ctx, id, provider, name, 1, `{"apiKey":"`+key+`"}`)
		}
		count := func() int { return countWhere(t, repo.db, "providerConnections", "provider", provider) }
		// Happy path: the in-transaction snapshot sees the sealed row opened.
		err = repo.WithConnectionImport(ctx, func(b *ConnectionImport) error {
			if err := insert(b, prefix+"-a", "A", "key-a"); err != nil {
				return err
			}
			seen := map[string]any{}
			if err := b.Existing(ctx, []string{provider}, func(_, _, name string, _ int, data map[string]any) {
				seen[name] = data["apiKey"]
			}); err != nil {
				return err
			}
			if seen["A"] != "key-a" {
				t.Errorf("Existing snapshot = %v, want A=key-a", seen)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("happy-path import: %v", err)
		}
		var stored string
		if err := repo.db.QueryRow(
			`SELECT data FROM providerConnections WHERE id = ?`, prefix+"-a",
		).Scan(&stored); err != nil {
			t.Fatalf("read stored row: %v", err)
		}
		if strings.Contains(stored, "key-a") {
			t.Errorf("stored data holds the plaintext key: %s", stored)
		}
		// A constraint-rejected row mid-batch fails alone; the next commits.
		err = repo.WithConnectionImport(ctx, func(b *ConnectionImport) error {
			if err := insert(b, prefix+"-a", "A2", "key-a2"); err == nil {
				t.Error("duplicate primary key insert succeeded, want constraint error")
			}
			return insert(b, prefix+"-b", "B", "key-b")
		})
		if err != nil {
			t.Fatalf("mid-batch rejection import: %v", err)
		}
		if n := count(); n != 2 {
			t.Fatalf("rows after mid-batch rejection = %d, want 2", n)
		}

		sentinel := errors.New("abort import")
		err = repo.WithConnectionImport(ctx, func(b *ConnectionImport) error {
			if err := insert(b, prefix+"-c", "C", "key-c"); err != nil {
				return err
			}
			return sentinel
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("fn-error import = %v, want sentinel", err)
		}
		if n := count(); n != 2 {
			t.Fatalf("rows after fn-error rollback = %d, want 2", n)
		}
		mustExec(t, repo.db,
			`UPDATE providerConnections SET secretCiphertext = 'tampered' WHERE id = ?`, prefix+"-a")
		err = repo.WithConnectionImport(ctx, func(b *ConnectionImport) error {
			return b.Existing(ctx, []string{provider}, func(string, string, string, int, map[string]any) {})
		})
		if err == nil {
			t.Fatal("Existing accepted a tampered seal, want fail-closed error")
		}
	}

	t.Run("sqlite", func(t *testing.T) {
		exercise(t, openEphemeralSchemaDB(t), "import-sqlite")
	})

	pgDSN := os.Getenv("TEST_PG_DSN")
	if pgDSN == "" {
		t.Skip("TEST_PG_DSN not set; skipping PG differential")
	}
	t.Run("postgres", func(t *testing.T) {
		conn, err := OpenDatabase(pgDSN)
		if err != nil {
			t.Fatalf("open pg: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		if err := EnsureCoreSchema(conn); err != nil {
			t.Fatalf("pg schema: %v", err)
		}
		prefix := time.Now().UTC().Format("import-pg-20060102-150405.000000000")
		t.Cleanup(func() {
			_, _ = conn.ExecContext(ctx, `DELETE FROM providerConnections WHERE provider = ?`, prefix+"-provider")
		})
		exercise(t, NewRepo(conn), prefix)
	})
}
