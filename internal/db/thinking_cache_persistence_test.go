package db

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestThinkingCacheSchemaOnFreshDB pins the issue #3094 persistence contract at
// the schema level: a fresh install must create the encrypted thinkingCache
// table, because without it every restart silently drops all signed turns and
// replay fails until the client replays the conversation itself. Uses only the
// pre-existing schema entry points so it compiles (and fails) on base.
func TestThinkingCacheSchemaOnFreshDB(t *testing.T) {
	conn, err := OpenDatabase(filepath.Join(t.TempDir(), "fresh.sqlite"))
	if err != nil {
		t.Fatalf("OpenDatabase: %v", err)
	}
	defer conn.Close()

	if err := EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema: %v", err)
	}

	var count int
	if err := conn.QueryRow(
		`SELECT COUNT(1) FROM sqlite_master WHERE type = 'table' AND name = 'thinkingCache'`,
	).Scan(&count); err != nil {
		t.Fatalf("inspect schema: %v", err)
	}
	if count != 1 {
		t.Fatalf("thinkingCache table missing on fresh schema: thinking replay data is memory-only, every restart drops it (#3094)")
	}
}

// TestThinkingCacheSchemaParityColumns pins the column shape on both declared
// engines' lists: the repo writes key/kind/expiresAt/sizeBytes/payload/updatedAt
// unconditionally, so a missing column on either engine fails at the first write.
func TestThinkingCacheSchemaParityColumns(t *testing.T) {
	want := []string{"key", "kind", "expiresAt", "sizeBytes", "payload", "updatedAt"}

	sqliteCols := map[string]bool{}
	for _, tbl := range coreSchema() {
		if tbl.name != "thinkingCache" {
			continue
		}
		for _, c := range tbl.columns {
			sqliteCols[strings.ToLower(c[0])] = true
		}
	}
	if len(sqliteCols) == 0 {
		t.Fatalf("thinkingCache is not declared in the SQLite schema")
	}

	pgCols := map[string]bool{}
	for _, tbl := range postgresTables {
		if tbl.name != "thinkingCache" {
			continue
		}
		for _, c := range tbl.columns {
			pgCols[strings.ToLower(c.name)] = true
		}
	}
	if len(pgCols) == 0 {
		t.Fatalf("thinkingCache is not declared in the PostgreSQL schema")
	}

	for _, col := range want {
		if !sqliteCols[strings.ToLower(col)] {
			t.Errorf("SQLite thinkingCache missing column %q", col)
		}
		if !pgCols[strings.ToLower(col)] {
			t.Errorf("PostgreSQL thinkingCache missing column %q", col)
		}
	}
}
