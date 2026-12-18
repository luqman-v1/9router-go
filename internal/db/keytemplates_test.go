package db

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// Issue #2707: key_templates storage. Names are unique case-insensitively
// (OmniRoute KeyTemplateNameConflictError), the policy rides as an opaque JSON
// document the handler validates, and source_key_id records a from-key
// snapshot's origin ("": hand-written template).

func newKeyTemplateRepo(t *testing.T) (*Repo, func()) {
	t.Helper()
	handle, cleanup := setupTestDB(t)
	// The fixture builds the upstream core tables; the Go-only template
	// table arrives the way production bootstraps it.
	if err := EnsureKeiRouterTables(handle); err != nil {
		cleanup()
		t.Fatalf("ensure keirouter tables: %v", err)
	}
	return NewRepo(handle), cleanup
}

func TestKeyTemplateRoundTripAndNameConflict(t *testing.T) {
	repo, cleanup := newKeyTemplateRepo(t)
	defer cleanup()

	if err := repo.CreateKeyTemplate(KeyTemplate{
		ID: "tpl-1", Name: "Reseller Tier", Description: "caps",
		Policy: `{"schemaVersion":1}`, SourceKeyID: "key-9",
	}); err != nil {
		t.Fatalf("create: %v", err)
	}

	got, err := repo.GetKeyTemplate("tpl-1")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got == nil {
		t.Fatalf("get returned nil")
	}
	if got.Name != "Reseller Tier" || got.Description != "caps" || got.Policy != `{"schemaVersion":1}` || got.SourceKeyID != "key-9" {
		t.Fatalf("round trip mismatch: %+v", got)
	}
	if got.CreatedAt == "" || got.UpdatedAt == "" {
		t.Fatalf("timestamps not stamped: %+v", got)
	}

	// A duplicate name conflicts, case-insensitively.
	err = repo.CreateKeyTemplate(KeyTemplate{ID: "tpl-2", Name: "reseller tier", Policy: `{}`})
	if !errors.Is(err, ErrKeyTemplateNameConflict) {
		t.Fatalf("duplicate name err = %v, want ErrKeyTemplateNameConflict", err)
	}

	// A different name lands fine, and a missing id reads as nil.
	if err := repo.CreateKeyTemplate(KeyTemplate{ID: "tpl-3", Name: "Other", Policy: `{}`}); err != nil {
		t.Fatalf("create other: %v", err)
	}
	all, err := repo.ListKeyTemplates()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("list = %d templates, want 2", len(all))
	}
	if missing, err := repo.GetKeyTemplate("ghost"); err != nil || missing != nil {
		t.Fatalf("get ghost = %v, %v; want nil, nil", missing, err)
	}
}

func TestKeyTemplateTimestampsAreRFC3339(t *testing.T) {
	repo, cleanup := newKeyTemplateRepo(t)
	defer cleanup()

	if err := repo.CreateKeyTemplate(KeyTemplate{ID: "tpl-ts", Name: "TS", Policy: `{}`}); err != nil {
		t.Fatalf("create: %v", err)
	}
	got, err := repo.GetKeyTemplate("tpl-ts")
	if err != nil || got == nil {
		t.Fatalf("get: %v, %v", got, err)
	}
	if _, err := time.Parse(time.RFC3339, got.CreatedAt); err != nil {
		t.Fatalf("createdAt %q is not RFC3339: %v", got.CreatedAt, err)
	}
	if !strings.Contains(got.CreatedAt, "T") {
		t.Fatalf("createdAt %q missing T separator", got.CreatedAt)
	}
}
