package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"testing"
	"time"
)

func openPromptTemplateRepo(t *testing.T) *Repo {
	t.Helper()
	return openEphemeralSchemaDB(t)
}

// TestPromptTemplatesTableOnFreshSchema pins the table's presence: the
// expansion seam queries it on every template:// request, so a fixture that
// builds the core schema must already carry it.
func TestPromptTemplatesTableOnFreshSchema(t *testing.T) {
	repo := openPromptTemplateRepo(t)
	var count int
	if err := repo.db.QueryRow(
		`SELECT COUNT(1) FROM sqlite_master WHERE type = 'table' AND name = 'prompt_templates'`,
	).Scan(&count); err != nil {
		t.Fatalf("probe prompt_templates: %v", err)
	}
	if count != 1 {
		t.Fatalf("prompt_templates table missing on fresh schema")
	}
}

// TestPromptTemplateSaveVersioning pins the versioned-save contract: the first
// save is version 1 and active, an identical re-save dedupes to the same
// version, and changed content creates the next version while the previous one
// stays retained but inactive (issue #2706).
func TestPromptTemplateSaveVersioning(t *testing.T) {
	repo := openPromptTemplateRepo(t)
	ctx := context.Background()

	v1, err := repo.SavePromptTemplate(ctx, "greeting", "Hello {{name}}!", []string{"name"}, strPtr("a greeting"))
	if err != nil {
		t.Fatalf("save v1: %v", err)
	}
	if v1.Version != 1 || !v1.IsActive {
		t.Fatalf("v1 = version %d active %v, want 1/true", v1.Version, v1.IsActive)
	}
	sum := sha256.Sum256([]byte("Hello {{name}}!"))
	if v1.ContentHash != hex.EncodeToString(sum[:]) {
		t.Fatalf("contentHash = %q, want full sha256 hex %q", v1.ContentHash, hex.EncodeToString(sum[:]))
	}
	if len(v1.Variables) != 1 || v1.Variables[0] != "name" {
		t.Fatalf("variables = %v, want [name]", v1.Variables)
	}
	if v1.Description == nil || *v1.Description != "a greeting" {
		t.Fatalf("description = %v, want a greeting", v1.Description)
	}

	// Identical content dedupes: no new version, still active.
	same, err := repo.SavePromptTemplate(ctx, "greeting", "Hello {{name}}!", nil, nil)
	if err != nil {
		t.Fatalf("re-save identical: %v", err)
	}
	if same.Version != 1 {
		t.Fatalf("identical re-save created version %d, want the existing 1", same.Version)
	}

	// Changed content bumps the version and moves the active mark.
	v2, err := repo.SavePromptTemplate(ctx, "greeting", "Hi {{name}}!", nil, nil)
	if err != nil {
		t.Fatalf("save v2: %v", err)
	}
	if v2.Version != 2 || !v2.IsActive {
		t.Fatalf("v2 = version %d active %v, want 2/true", v2.Version, v2.IsActive)
	}
	versions, err := repo.ListPromptTemplateVersions(ctx, "greeting")
	if err != nil {
		t.Fatalf("list versions: %v", err)
	}
	if len(versions) != 2 {
		t.Fatalf("retained versions = %d, want 2", len(versions))
	}
	if versions[0].Version != 2 || !versions[0].IsActive || versions[1].Version != 1 || versions[1].IsActive {
		t.Fatalf("versions = v%d(active=%v), v%d(active=%v), want v2 active first, v1 retained inactive second",
			versions[0].Version, versions[0].IsActive, versions[1].Version, versions[1].IsActive)
	}
}

// TestPromptTemplateActiveLookupAndRollback pins the read paths the expansion
// uses: the active version by slug, a specific retained version, and rollback
// flipping the active mark back to an older version.
func TestPromptTemplateActiveLookupAndRollback(t *testing.T) {
	repo := openPromptTemplateRepo(t)
	ctx := context.Background()
	if _, err := repo.SavePromptTemplate(ctx, "rb", "one", nil, nil); err != nil {
		t.Fatalf("save v1: %v", err)
	}
	if _, err := repo.SavePromptTemplate(ctx, "rb", "two", nil, nil); err != nil {
		t.Fatalf("save v2: %v", err)
	}

	active, err := repo.GetActivePromptTemplate(ctx, "rb")
	if err != nil || active == nil {
		t.Fatalf("get active: %v (%v)", active, err)
	}
	if active.Content != "two" {
		t.Fatalf("active content = %q, want two", active.Content)
	}

	v1, err := repo.GetPromptTemplateVersion(ctx, "rb", 1)
	if err != nil || v1 == nil {
		t.Fatalf("get v1: %v (%v)", v1, err)
	}
	if v1.Content != "one" {
		t.Fatalf("v1 content = %q, want one", v1.Content)
	}

	rolled, err := repo.RollbackPromptTemplate(ctx, "rb", 1)
	if err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if !rolled.IsActive || rolled.Version != 1 {
		t.Fatalf("rollback result = v%d active %v, want v1 active", rolled.Version, rolled.IsActive)
	}
	active, err = repo.GetActivePromptTemplate(ctx, "rb")
	if err != nil || active == nil || active.Version != 1 {
		t.Fatalf("active after rollback = %+v (%v), want v1", active, err)
	}

	// Unknown slug and unknown version read as absent, not as errors.
	if got, err := repo.GetActivePromptTemplate(ctx, "nope"); got != nil || err != nil {
		t.Fatalf("unknown slug = %v (%v), want nil,nil", got, err)
	}
	if got, err := repo.GetPromptTemplateVersion(ctx, "rb", 9); got != nil || err != nil {
		t.Fatalf("unknown version = %v (%v), want nil,nil", got, err)
	}
	if _, err := repo.RollbackPromptTemplate(ctx, "rb", 9); err == nil {
		t.Fatalf("rollback to a missing version must error")
	}
}

// TestPromptTemplateListSummary pins the slug-level listing the dashboard
// library view reads: one row per slug with the active version and the
// retained-version count.
func TestPromptTemplateListSummary(t *testing.T) {
	repo := openPromptTemplateRepo(t)
	ctx := context.Background()
	if _, err := repo.SavePromptTemplate(ctx, "b-second", "x", nil, nil); err != nil {
		t.Fatalf("save: %v", err)
	}
	if _, err := repo.SavePromptTemplate(ctx, "a-first", "y", nil, nil); err != nil {
		t.Fatalf("save: %v", err)
	}
	if _, err := repo.SavePromptTemplate(ctx, "a-first", "y2", nil, nil); err != nil {
		t.Fatalf("save v2: %v", err)
	}
	rows, err := repo.ListPromptTemplates(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	if rows[0].Slug != "a-first" || rows[0].ActiveVersion != 2 || rows[0].TotalVersions != 2 {
		t.Fatalf("row[0] = %+v, want a-first active 2 of 2", rows[0])
	}
	if rows[1].Slug != "b-second" || rows[1].ActiveVersion != 1 || rows[1].TotalVersions != 1 {
		t.Fatalf("row[1] = %+v, want b-second active 1 of 1", rows[1])
	}
}

// TestPromptTemplateSaveValidation pins the repo-level guards: an empty slug
// or empty content never reaches the table.
func TestPromptTemplateSaveValidation(t *testing.T) {
	repo := openPromptTemplateRepo(t)
	ctx := context.Background()
	if _, err := repo.SavePromptTemplate(ctx, "", "x", nil, nil); err == nil {
		t.Fatalf("empty slug must error")
	}
	if _, err := repo.SavePromptTemplate(ctx, "s", "", nil, nil); err == nil {
		t.Fatalf("empty content must error")
	}
}

// TestPromptTemplatesRunOnBothEngines is the dual-engine differential: the same
// versioned save, active lookup and rollback land the same rows on SQLite and
// PostgreSQL. The PostgreSQL leg skips without TEST_PG_DSN; the pg-smoke
// workflow names this test in its -run list so the leg runs in CI.
func TestPromptTemplatesRunOnBothEngines(t *testing.T) {
	ctx := context.Background()
	exercise := func(t *testing.T, repo *Repo, slug string) {
		t.Helper()
		v1, err := repo.SavePromptTemplate(ctx, slug, "one {{x}}", []string{"x"}, nil)
		if err != nil {
			t.Fatalf("save v1: %v", err)
		}
		if v1.Version != 1 || !v1.IsActive {
			t.Fatalf("v1 = %+v, want version 1 active", v1)
		}
		v2, err := repo.SavePromptTemplate(ctx, slug, "two {{x}}", nil, nil)
		if err != nil {
			t.Fatalf("save v2: %v", err)
		}
		if v2.Version != 2 {
			t.Fatalf("v2.Version = %d, want 2", v2.Version)
		}
		active, err := repo.GetActivePromptTemplate(ctx, slug)
		if err != nil || active == nil || active.Content != "two {{x}}" {
			t.Fatalf("active = %+v (%v), want v2 content", active, err)
		}
		if _, err := repo.RollbackPromptTemplate(ctx, slug, 1); err != nil {
			t.Fatalf("rollback: %v", err)
		}
		active, err = repo.GetActivePromptTemplate(ctx, slug)
		if err != nil || active == nil || active.Version != 1 {
			t.Fatalf("active after rollback = %+v (%v), want v1", active, err)
		}
		versions, err := repo.ListPromptTemplateVersions(ctx, slug)
		if err != nil || len(versions) != 2 {
			t.Fatalf("versions = %d (%v), want 2 retained", len(versions), err)
		}
	}

	t.Run("sqlite", func(t *testing.T) {
		exercise(t, openEphemeralSchemaDB(t), "pt-diff-sqlite")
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
		repo := NewRepo(conn)
		slug := time.Now().UTC().Format("pt-diff-20060102-150405.000000000")
		cleanup := func() {
			_, _ = conn.ExecContext(ctx, `DELETE FROM prompt_templates WHERE slug = ?`, slug)
		}
		t.Cleanup(cleanup)
		exercise(t, repo, slug)
	})
}

func strPtr(s string) *string { return &s }
