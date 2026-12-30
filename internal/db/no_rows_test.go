package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"

	"9router/proxy/internal/models"
)

func TestIsNoRowsMatchesWrappedSentinel(t *testing.T) {
	if !isNoRows(sql.ErrNoRows) {
		t.Error("sql.ErrNoRows was not recognised")
	}
	wrapped := fmt.Errorf("scan combo: %w", sql.ErrNoRows)
	if !isNoRows(wrapped) {
		t.Error("a wrapped sql.ErrNoRows was not recognised")
	}
	if isNoRows(errors.New("boom")) {
		t.Error("an unrelated error was reported as no rows")
	}
}

// The request-path combo lookups return "not found" as (nil, nil). A wrapped
// sentinel must keep that behaviour instead of becoming a hard error.
func TestGetComboByNameForRequestWrappedNoRowsReturnsNil(t *testing.T) {
	conn, err := OpenDatabase(t.TempDir() + "/combo.sqlite")
	if err != nil {
		t.Fatalf("OpenDatabase: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema: %v", err)
	}

	repo := NewRepo(conn)
	combo, err := repo.GetComboByNameForRequest(context.TODO(), "missing-combo")
	if err != nil {
		t.Fatalf("GetComboByNameForRequest error = %v, want nil", err)
	}
	if combo != nil {
		t.Errorf("combo = %#v, want nil", (*models.Combo)(nil))
	}
}
