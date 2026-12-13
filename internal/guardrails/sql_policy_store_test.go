package guardrails

import (
	"context"
	"path/filepath"
	"testing"

	"9router/proxy/internal/db"

	"github.com/google/uuid"
)

// sqlPolicyStoreTestRepo is a real SQLite database with the full core schema:
// the store under test is a raw *sql.DB adapter, so this is the same handle
// shape the router and the outbound guardrail hand the store in production.
func sqlPolicyStoreTestRepo(t *testing.T) *db.Repo {
	t.Helper()
	conn, err := db.OpenDatabase(filepath.Join(t.TempDir(), "guardrails.sqlite"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := db.EnsureCoreSchema(conn); err != nil {
		t.Fatalf("ensure schema: %v", err)
	}
	repo := db.NewRepo(conn)
	t.Cleanup(func() {})
	return repo
}

// Both reads of sqlPolicyStore filter on the bound Go bool, so a disabled
// policy is invisible to the resolver chain and the bulk read alike. The
// comparison used to be `enabled = 1`, which PostgreSQL (BOOLEAN column)
// rejects outright — and this store, not the db.Repo methods, is the one the
// request path actually constructs.
func TestSQLPolicyStoreFiltersOnTheBoundBool(t *testing.T) {
	repo := sqlPolicyStoreTestRepo(t)
	for _, tc := range []struct {
		scopeID string
		enabled bool
	}{
		{"", true},
		{"model:disabled-twin", false},
	} {
		p := &db.GuardrailPolicy{
			ID:      uuid.NewString(),
			Scope:   string(ScopeProvider),
			ScopeID: tc.scopeID,
			Name:    "policy",
			Enabled: tc.enabled,
		}
		if err := repo.CreateGuardrailPolicy(p); err != nil {
			t.Fatalf("seed %+v: %v", tc, err)
		}
	}

	store := NewStore(repo.RawDB())
	policies, err := store.ListGuardrailPolicies(string(ScopeProvider), "")
	if err != nil {
		t.Fatalf("ListGuardrailPolicies: %v", err)
	}
	if len(policies) != 1 {
		t.Fatalf("ListGuardrailPolicies returned %d policies, want exactly the enabled one", len(policies))
	}

	bulk, ok := store.(allPolicies)
	if !ok {
		t.Fatal("sqlPolicyStore does not implement the bulk capability")
	}
	all, err := bulk.ListAllGuardrailPolicies(context.Background())
	if err != nil {
		t.Fatalf("ListAllGuardrailPolicies: %v", err)
	}
	if n := len(all[scopeKey{Scope: string(ScopeProvider), ScopeID: ""}]); n != 1 {
		t.Errorf("bulk read kept %d policies for the enabled scope, want 1", n)
	}
	if n := len(all[scopeKey{Scope: string(ScopeProvider), ScopeID: "model:disabled-twin"}]); n != 0 {
		t.Errorf("bulk read kept %d policies for the disabled scope, want 0", n)
	}
}
