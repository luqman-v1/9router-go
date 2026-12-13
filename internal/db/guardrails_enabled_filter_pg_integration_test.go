//go:build integration

package db

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

// TestPGGuardrailReadsFilterOnTheBoundBool is the PG-side reproducer for the
// `enabled = 1` read: PostgreSQL declares guardrail_policies.enabled BOOLEAN
// and has no boolean = integer operator (SQLSTATE 42883), so both list reads
// failed on a PG install — the resolver fails closed, which took the whole
// request path down with it. pg-smoke runs this because the file is under
// internal/db. Skipped unless TEST_PG_DSN names a live PostgreSQL.
func TestPGGuardrailReadsFilterOnTheBoundBool(t *testing.T) {
	dsn := os.Getenv("TEST_PG_DSN")
	if dsn == "" {
		t.Skip("TEST_PG_DSN not set; needs a live PostgreSQL")
	}

	openRepo := func(path string) *Repo {
		t.Helper()
		conn, err := OpenDatabase(path)
		if err != nil {
			t.Fatalf("open %s: %v", path, err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		if err := EnsureCoreSchema(conn); err != nil {
			t.Fatalf("ensure schema %s: %v", path, err)
		}
		return NewRepo(conn)
	}

	pg := openRepo(dsn)
	sqliteRepo := openRepo(filepath.Join(t.TempDir(), "guardrails-pair.sqlite"))

	const scope = "pg-chat"
	enabledID := uuid.NewString()
	seed := func(repo *Repo) {
		t.Helper()
		for _, tc := range []struct {
			enabled bool
			name    string
			scopeID string
		}{{true, "on", ""}, {false, "off", "model:disabled-twin"}} {
			p := &GuardrailPolicy{ID: uuid.NewString(), Scope: scope, ScopeID: tc.scopeID, Name: tc.name, Enabled: tc.enabled}
			if tc.enabled {
				p.ID = enabledID
			}
			if err := repo.CreateGuardrailPolicy(p); err != nil {
				t.Fatalf("seed %s: %v", tc.name, err)
			}
		}
	}
	seed(pg)
	seed(sqliteRepo)

	policies, err := pg.ListGuardrailPolicies(scope, "")
	if err != nil {
		t.Fatalf("pg ListGuardrailPolicies: %v", err)
	}
	if len(policies) != 1 || policies[0].ID != enabledID {
		t.Fatalf("pg ListGuardrailPolicies returned %d rows, want exactly the enabled one", len(policies))
	}
	scoped, err := pg.ListGuardrailPoliciesForScope(context.Background(), scope)
	if err != nil {
		t.Fatalf("pg ListGuardrailPoliciesForScope: %v", err)
	}
	if len(scoped) != 1 || scoped[0].ID != enabledID {
		t.Fatalf("pg ListGuardrailPoliciesForScope returned %d rows, want exactly the enabled one", len(scoped))
	}

	sqlitePolicies, err := sqliteRepo.ListGuardrailPolicies(scope, "")
	if err != nil {
		t.Fatalf("sqlite ListGuardrailPolicies: %v", err)
	}
	if len(sqlitePolicies) != 1 || sqlitePolicies[0].ID != enabledID {
		t.Fatalf("sqlite ListGuardrailPolicies returned %d rows, want exactly the enabled one", len(sqlitePolicies))
	}
}
