package db

import (
	"slices"
	"testing"
	"time"
)

// sortedCopy is order-insensitive comparison for the expansion tests: the
// expansion's order is stable (patterns first, then group members) but it is
// not part of the contract these tests pin.
func sortedCopy(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return out
}

func mustSetGroup(t *testing.T, r *Repo, name string, models []string) {
	t.Helper()
	if err := r.SetModelAccessGroup(name, models); err != nil {
		t.Fatalf("SetModelAccessGroup(%s): %v", name, err)
	}
}

// TestModelAccess_GroupExpansionAtRequestTime is the behavioural RED: it names
// only pre-existing symbols and defines the group with raw SQL, so on a tree
// without the feature the failure is the missing expansion (the raw
// `group:` reference comes back verbatim), not a missing helper.
func TestModelAccess_GroupExpansionAtRequestTime(t *testing.T) {
	repo := openEphemeralSchemaDB(t)

	if _, err := repo.RawDB().Exec(`CREATE TABLE IF NOT EXISTS model_access_groups (
		name TEXT PRIMARY KEY,
		models TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`); err != nil {
		t.Fatalf("create groups table: %v", err)
	}
	if _, err := repo.RawDB().Exec(
		`INSERT INTO model_access_groups (name, models, created_at, updated_at)
		 VALUES ('beta', 'gpt-4o,anthropic/*', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
	); err != nil {
		t.Fatalf("insert group: %v", err)
	}

	if err := repo.SetAllowedModels("key-1", []string{"group:beta"}); err != nil {
		t.Fatalf("SetAllowedModels: %v", err)
	}

	got, err := repo.GetAllowedModels("key-1")
	if err != nil {
		t.Fatalf("GetAllowedModels: %v", err)
	}
	want := []string{"anthropic/*", "gpt-4o"}
	if !slices.Equal(sortedCopy(got), want) {
		t.Fatalf("allowlist = %v, want the group's members %v (the raw ref must not survive the read)", got, want)
	}
}

func TestModelAccess_GroupRefExpandsAtReadTime(t *testing.T) {
	repo := openEphemeralSchemaDB(t)

	mustSetGroup(t, repo, "beta", []string{"gpt-4o", " anthropic/* "})
	if err := repo.SetAllowedModels("key-1", []string{"group:beta", "claude-*"}); err != nil {
		t.Fatalf("SetAllowedModels: %v", err)
	}

	got, err := repo.GetAllowedModels("key-1")
	if err != nil {
		t.Fatalf("GetAllowedModels: %v", err)
	}
	want := []string{"anthropic/*", "claude-*", "gpt-4o"}
	if !slices.Equal(sortedCopy(got), want) {
		t.Fatalf("allowlist = %v, want patterns unioned with the group's members %v", got, want)
	}

	// The core promise: editing the group re-scopes every key holding it
	// without rewriting any allowlist row.
	mustSetGroup(t, repo, "beta", []string{"gpt-4o-mini"})
	got, err = repo.GetAllowedModels("key-1")
	if err != nil {
		t.Fatalf("GetAllowedModels after group edit: %v", err)
	}
	want = []string{"claude-*", "gpt-4o-mini"}
	if !slices.Equal(sortedCopy(got), want) {
		t.Fatalf("allowlist after group edit = %v, want %v", got, want)
	}

	// A second key holding the same ref follows without any write of its own.
	if err := repo.SetAllowedModels("key-2", []string{"group:beta"}); err != nil {
		t.Fatalf("SetAllowedModels key-2: %v", err)
	}
	got, err = repo.GetAllowedModels("key-2")
	if err != nil {
		t.Fatalf("GetAllowedModels key-2: %v", err)
	}
	if !slices.Equal(sortedCopy(got), []string{"gpt-4o-mini"}) {
		t.Fatalf("key-2 allowlist = %v, want [gpt-4o-mini]", got)
	}
}

func TestModelAccess_EmptyGroupFailsClosed(t *testing.T) {
	repo := openEphemeralSchemaDB(t)

	mustSetGroup(t, repo, "empty", []string{" ", ""})
	if err := repo.SetAllowedModels("key-1", []string{"group:empty"}); err != nil {
		t.Fatalf("SetAllowedModels: %v", err)
	}

	got, err := repo.GetAllowedModels("key-1")
	if err != nil {
		t.Fatalf("GetAllowedModels: %v", err)
	}
	// The raw rows were non-empty, so the expansion must not collapse to the
	// empty list that reads as "allow all" — the sentinel denies instead.
	if len(got) != 1 || got[0] != SentinelDenyAll {
		t.Fatalf("allowlist = %v, want [%s] (an empty-resolving group denies, never allows all)", got, SentinelDenyAll)
	}

	// A reference to a group that does not exist resolves the same way.
	if err := repo.SetAllowedModels("key-2", []string{"group:ghost"}); err != nil {
		t.Fatalf("SetAllowedModels key-2: %v", err)
	}
	got, err = repo.GetAllowedModels("key-2")
	if err != nil {
		t.Fatalf("GetAllowedModels key-2: %v", err)
	}
	if len(got) != 1 || got[0] != SentinelDenyAll {
		t.Fatalf("allowlist for unknown group = %v, want [%s]", got, SentinelDenyAll)
	}

	// With a real pattern beside the empty group, the pattern survives and
	// only the group contributes nothing.
	mustSetGroup(t, repo, "empty", nil)
	if err := repo.SetAllowedModels("key-3", []string{"group:empty", "gpt-4o"}); err != nil {
		t.Fatalf("SetAllowedModels key-3: %v", err)
	}
	got, err = repo.GetAllowedModels("key-3")
	if err != nil {
		t.Fatalf("GetAllowedModels key-3: %v", err)
	}
	if !slices.Equal(sortedCopy(got), []string{"gpt-4o"}) {
		t.Fatalf("allowlist = %v, want [gpt-4o] (patterns survive an empty group)", got)
	}
}

func TestModelAccess_MissingGroupsTableFailsClosed(t *testing.T) {
	repo := openEphemeralSchemaDB(t)

	if err := repo.SetAllowedModels("key-1", []string{"group:beta"}); err != nil {
		t.Fatalf("SetAllowedModels: %v", err)
	}
	if _, err := repo.RawDB().Exec(`DROP TABLE model_access_groups`); err != nil {
		t.Fatalf("drop groups table: %v", err)
	}

	got, err := repo.GetAllowedModels("key-1")
	if err != nil {
		t.Fatalf("GetAllowedModels: %v (a missing groups table is not an outage)", err)
	}
	if len(got) != 1 || got[0] != SentinelDenyAll {
		t.Fatalf("allowlist = %v, want [%s]", got, SentinelDenyAll)
	}
}

func TestModelAccess_WithoutGroupRefsUnchanged(t *testing.T) {
	repo := openEphemeralSchemaDB(t)

	// The pre-feature shapes must read back exactly as before: no ref, no
	// expansion, no sentinel substitution.
	if err := repo.SetAllowedModels("key-1", []string{"gpt-4o", "!bad"}); err != nil {
		t.Fatalf("SetAllowedModels: %v", err)
	}
	got, err := repo.GetAllowedModels("key-1")
	if err != nil {
		t.Fatalf("GetAllowedModels: %v", err)
	}
	if !slices.Equal(sortedCopy(got), []string{"!bad", "gpt-4o"}) {
		t.Fatalf("pattern-only allowlist changed: %v", got)
	}

	if err := repo.SetAllowedModels("key-2", nil); err != nil {
		t.Fatalf("SetAllowedModels clear: %v", err)
	}
	got, err = repo.GetAllowedModels("key-2")
	if err != nil {
		t.Fatalf("GetAllowedModels cleared: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("cleared allowlist = %v, want empty (allow all)", got)
	}
}

func TestModelAccess_GroupCRUD(t *testing.T) {
	repo := openEphemeralSchemaDB(t)

	mustSetGroup(t, repo, "beta", []string{"gpt-4o", "gpt-4o", " anthropic/* "})
	mustSetGroup(t, repo, "alpha", []string{"claude-*"})

	groups, err := repo.GetModelAccessGroups()
	if err != nil {
		t.Fatalf("GetModelAccessGroups: %v", err)
	}
	if len(groups) != 2 {
		t.Fatalf("want 2 groups, got %v", groups)
	}
	if groups[0].Name != "alpha" || !slices.Equal(groups[0].Models, []string{"claude-*"}) {
		t.Fatalf("alpha row = %+v", groups[0])
	}
	if groups[1].Name != "beta" || !slices.Equal(groups[1].Models, []string{"gpt-4o", "anthropic/*"}) {
		t.Fatalf("beta row = %+v (want trimmed, deduped members)", groups[1])
	}
	if groups[1].CreatedAt.IsZero() || groups[1].UpdatedAt.IsZero() {
		t.Fatalf("beta timestamps not parsed: %+v", groups[1])
	}

	// Upsert keeps the group's created_at and refreshes updated_at.
	before := groups[1]
	time.Sleep(1100 * time.Millisecond) // RFC3339 is second-precision
	mustSetGroup(t, repo, "beta", []string{"gpt-4o-mini"})
	groups, err = repo.GetModelAccessGroups()
	if err != nil {
		t.Fatalf("GetModelAccessGroups after upsert: %v", err)
	}
	var beta ModelAccessGroup
	for _, g := range groups {
		if g.Name == "beta" {
			beta = g
		}
	}
	if !beta.CreatedAt.Equal(before.CreatedAt) {
		t.Fatalf("upsert changed created_at: %v -> %v", before.CreatedAt, beta.CreatedAt)
	}
	if !beta.UpdatedAt.After(before.UpdatedAt) {
		t.Fatalf("upsert did not refresh updated_at: %v -> %v", before.UpdatedAt, beta.UpdatedAt)
	}

	// Delete is idempotent and orphans resolve fail-closed (covered by
	// TestModelAccess_EmptyGroupFailsClosed via the unknown-group case).
	if err := repo.DeleteModelAccessGroup("beta"); err != nil {
		t.Fatalf("DeleteModelAccessGroup: %v", err)
	}
	if err := repo.DeleteModelAccessGroup("beta"); err != nil {
		t.Fatalf("DeleteModelAccessGroup (again): %v", err)
	}
	groups, err = repo.GetModelAccessGroups()
	if err != nil {
		t.Fatalf("GetModelAccessGroups after delete: %v", err)
	}
	if len(groups) != 1 || groups[0].Name != "alpha" {
		t.Fatalf("groups after delete = %v, want [alpha]", groups)
	}
}

func TestModelAccess_GroupValidationRejects(t *testing.T) {
	repo := openEphemeralSchemaDB(t)

	for _, name := range []string{"", "   ", "a,b"} {
		if err := repo.SetModelAccessGroup(name, []string{"gpt-4o"}); err == nil {
			t.Errorf("SetModelAccessGroup(%q) accepted an invalid name", name)
		}
	}
	if err := repo.SetModelAccessGroup("beta", []string{"a,b"}); err == nil {
		t.Error("a member containing a comma must be rejected (members are stored comma-joined)")
	}
}
