//go:build integration

package db

import (
	"context"
	"os"
	"strings"
	"testing"

	"9router/proxy/internal/vault"
)

// TestPGReconnectMergeGuardedUpdate drives the reconnect merge against a live
// PG16: the guarded statement must seal on both engines, and the identity
// guard must reject a foreign account without writing. pg-smoke runs this
// because the merge is one statement and a differential failure is invisible
// to the SQLite suite.
func TestPGReconnectMergeGuardedUpdate(t *testing.T) {
	dsn := os.Getenv("TEST_PG_DSN")
	if dsn == "" {
		t.Skip("TEST_PG_DSN not set; needs a live PostgreSQL")
	}
	ctx := context.Background()
	db, err := OpenDatabase(dsn)
	if err != nil {
		t.Fatalf("open pg: %v", err)
	}
	// Cleanup, not defer: later helper cleanups run first (LIFO).
	t.Cleanup(func() { _ = db.Close() })
	if err := EnsureCoreSchema(db); err != nil {
		t.Fatalf("ensure schema: %v", err)
	}

	v, err := vault.New([]byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatalf("build vault: %v", err)
	}
	repo := NewRepo(db)
	repo.SetVault(v)

	const connID = "pg-conn-reconnect-merge"
	// Start from a known row: the id may survive from an earlier run.
	_, _ = db.ExecContext(ctx, `DELETE FROM providerConnections WHERE id = ?`, connID)

	priority := 10
	data := `{"accessToken":"at-old","apiKey":"sk-old","refreshToken":"rt-old",` +
		`"email":"person@example.com","testStatus":"ok","providerSpecificData":{"proxyPoolId":"pool-1"}}`
	if err := repo.CreateProviderConnectionFull(ctx, connID, "gemini-cli", "oauth", "Person", &priority, data); err != nil {
		t.Fatalf("seed: %v", err)
	}

	// Rotate without a refresh token: the stored one is kept.
	if err := repo.MergeReconnectOAuthData(ctx, connID, "gemini-cli", "oauth",
		"person@example.com", map[string]any{"accessToken": "at-rotated", "apiKey": "sk-rotated"}); err != nil {
		t.Fatalf("merge: %v", err)
	}

	var raw string
	if err := db.QueryRowContext(ctx, `SELECT data FROM providerConnections WHERE id = ?`, connID).Scan(&raw); err != nil {
		t.Fatalf("read raw: %v", err)
	}
	if strings.Contains(raw, "at-rotated") || strings.Contains(raw, "sk-rotated") || strings.Contains(raw, "rt-old") {
		t.Fatalf("credential sits plaintext in data on PG: %s", raw)
	}
	if !strings.Contains(raw, "pool-1") || !strings.Contains(raw, "testStatus") {
		t.Errorf("operator-owned fields lost on PG: %s", raw)
	}

	got, err := repo.GetProviderConnectionByID(connID)
	if err != nil || got == nil {
		t.Fatalf("reload: %v", err)
	}
	if !strings.Contains(got.Data, "at-rotated") {
		t.Errorf("PG reader did not hydrate the rotated token: %s", got.Data)
	}

	// A foreign account is rejected in one statement, leaving the row intact.
	before := raw
	if err := repo.MergeReconnectOAuthData(ctx, connID, "gemini-cli", "oauth",
		"someone-else@example.com", map[string]any{"accessToken": "at-else"}); err == nil {
		t.Fatal("identity drift was accepted on PG")
	}
	if err := db.QueryRowContext(ctx, `SELECT data FROM providerConnections WHERE id = ?`, connID).Scan(&raw); err != nil {
		t.Fatalf("re-read raw: %v", err)
	}
	if raw != before {
		t.Errorf("row changed despite a rejected PG merge:\n before=%s\n after =%s", before, raw)
	}

	// GHSA-gchx-v9mh-5rg8: the same snapshot CAS guards refresh writes on PG.
	testReconnectQuarantine(t, repo)
	testOAuthDataCAS(t, repo)
	testRecordConnectionOAuthFailureIfUnchanged(t, repo)
}
