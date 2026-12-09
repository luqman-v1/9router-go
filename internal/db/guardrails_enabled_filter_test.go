package db

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

// guardrailTestRepo is a real SQLite database with the full core schema, the
// same bootstrap the gateway runs.
func guardrailTestRepo(t *testing.T) *Repo {
	t.Helper()
	path := filepath.Join(t.TempDir(), "guardrails.sqlite")
	conn, err := OpenDatabase(path)
	if err != nil {
		t.Fatalf("OpenDatabase: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema: %v", err)
	}
	return NewRepo(conn)
}

// seedGuardrailPolicy writes one policy row through the production path. The
// unique key is (tenant, scope, scope_id), so the disabled twin gets its own
// scope_id: the enabled one is the scope-wide policy the resolver asks for.
func seedGuardrailPolicy(t *testing.T, repo *Repo, scope, scopeID, name string, enabled bool) string {
	t.Helper()
	p := &GuardrailPolicy{
		ID:      uuid.NewString(),
		Scope:   scope,
		ScopeID: scopeID,
		Name:    name,
		Enabled: enabled,
	}
	if err := repo.CreateGuardrailPolicy(p); err != nil {
		t.Fatalf("seed guardrail policy %s: %v", name, err)
	}
	return p.ID
}

// Both list reads filter on the bound Go bool, so a disabled policy is
// invisible to the resolver chain and the dashboard scope list alike. The
// comparison used to be `enabled = 1`, which PostgreSQL (BOOLEAN column)
// rejects outright.
func TestGuardrailReadsFilterOnTheBoundBool(t *testing.T) {
	repo := guardrailTestRepo(t)
	enabledID := seedGuardrailPolicy(t, repo, "chat", "", "on", true)
	seedGuardrailPolicy(t, repo, "chat", "model:disabled-twin", "off", false)

	policies, err := repo.ListGuardrailPolicies("chat", "")
	if err != nil {
		t.Fatalf("ListGuardrailPolicies: %v", err)
	}
	if len(policies) != 1 || policies[0].ID != enabledID {
		t.Fatalf("ListGuardrailPolicies returned %d rows, want exactly the enabled one (%s)", len(policies), enabledID)
	}

	scoped, err := repo.ListGuardrailPoliciesForScope(context.Background(), "chat")
	if err != nil {
		t.Fatalf("ListGuardrailPoliciesForScope: %v", err)
	}
	if len(scoped) != 1 || scoped[0].ID != enabledID {
		t.Fatalf("ListGuardrailPoliciesForScope returned %d rows, want exactly the enabled one", len(scoped))
	}

	// A later flip to disabled removes it from both reads.
	if err := repo.UpdateGuardrailPolicy(&GuardrailPolicy{
		ID: enabledID, Scope: "chat", Name: "on", Enabled: false,
	}); err != nil {
		t.Fatalf("UpdateGuardrailPolicy: %v", err)
	}
	policies, err = repo.ListGuardrailPolicies("chat", "")
	if err != nil {
		t.Fatalf("ListGuardrailPolicies after flip: %v", err)
	}
	if len(policies) != 0 {
		t.Fatalf("a policy flipped to disabled is still listed: %d rows", len(policies))
	}
}
