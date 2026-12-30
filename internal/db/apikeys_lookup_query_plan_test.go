package db

import (
	"strings"
	"testing"
)

// #2943: FindApiKeyByLookupContext runs on every API-keyed request
// (internal/middleware/auth.go:104) as `SELECT ... FROM apiKeys WHERE
// lookupHash = ? LIMIT 1`. apiKeys only declared an index on `key`, so both
// engines full-scanned the table per request; with bulk imports the scan grows
// with every key. These tests pin the plan the auth path actually pays for,
// mirroring usage_query_plan_test.go, plus the both-engines index parity the
// schema gate requires.
func TestApiKeyLookupQueryPlanUsesIndex(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	if err := EnsureCoreSchema(database); err != nil {
		t.Fatalf("EnsureCoreSchema: %v", err)
	}

	rows, err := database.Query(`EXPLAIN QUERY PLAN
		SELECT key FROM apiKeys WHERE lookupHash = ? LIMIT 1`, "arg")
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN: %v", err)
	}
	defer rows.Close()

	var plan string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatalf("scan plan: %v", err)
		}
		plan += detail + "\n"
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate plan: %v", err)
	}

	if !strings.Contains(plan, "SEARCH apiKeys USING INDEX idx_ak_lookup") {
		t.Errorf("lookup plan does not use idx_ak_lookup:\n%s", plan)
	}
	if strings.Contains(plan, "SCAN apiKeys") && !strings.Contains(plan, "USING INDEX") {
		t.Errorf("full table scan in lookup plan:\n%s", plan)
	}
}

// TestApiKeyLookupIndexParity is the §4.H gate for this index: the SQLite
// schema and the PostgreSQL schema must both declare it, or one engine
// silently keeps the full scan.
func TestApiKeyLookupIndexParity(t *testing.T) {
	found := map[string]bool{}
	for _, table := range coreSchema() {
		if table.name == "apiKeys" {
			for _, stmt := range table.indexes {
				if strings.Contains(stmt, "idx_ak_lookup") {
					found["sqlite"] = true
				}
			}
		}
	}
	for _, table := range postgresTables {
		if table.name == "apiKeys" {
			for _, stmt := range table.indexes {
				if strings.Contains(stmt, "idx_ak_lookup") {
					found["postgres"] = true
				}
			}
		}
	}
	for _, engine := range []string{"sqlite", "postgres"} {
		if !found[engine] {
			t.Errorf("%s apiKeys schema missing idx_ak_lookup", engine)
		}
	}
}

// TestApiKeyLookupIndexOnLegacyTable pins the bootstrap ordering the index
// needs: apiKeys.lookupHash is a Go-only additive column, and the table+index
// pass used to run before the additive pass — so EnsureCoreSchema failed with
// "no such column: lookupHash" on any database whose apiKeys table predated
// the column (fresh installs included, the middleware fixtures proved it).
func TestApiKeyLookupIndexOnLegacyTable(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	// A pre-#199 apiKeys table: the upstream v0.5.85 shape, no lookupHash.
	if _, err := database.Exec(`DROP TABLE apiKeys`); err != nil {
		t.Fatalf("drop legacy table: %v", err)
	}
	if _, err := database.Exec(`CREATE TABLE apiKeys (
		id TEXT PRIMARY KEY, key TEXT UNIQUE NOT NULL, name TEXT,
		machineId TEXT, isActive INTEGER DEFAULT 1, createdAt TEXT NOT NULL)`); err != nil {
		t.Fatalf("create legacy table: %v", err)
	}

	if err := EnsureCoreSchema(database); err != nil {
		t.Fatalf("EnsureCoreSchema over legacy apiKeys: %v", err)
	}

	plan := explainQueryPlan(t, database, `SELECT key FROM apiKeys WHERE lookupHash = ? LIMIT 1`, "h")
	joined := strings.Join(plan, "\n")
	if !strings.Contains(joined, "SEARCH apiKeys USING INDEX idx_ak_lookup") {
		t.Errorf("legacy-table lookup plan does not use idx_ak_lookup:\n%s", joined)
	}
}

// The PostgreSQL half of the plan contract runs under the existing
// TEST_PG_DSN differential harness (pgProbeRepo skips when unset).
func TestApiKeyLookupQueryPlanPG(t *testing.T) {
	r := pgProbeRepo(t)
	pgProbeCleanup(t, r,
		`DELETE FROM apiKeys WHERE id = 'pgprobe-lookup-key'`,
		`INSERT INTO apiKeys (id, key, lookupHash, name, createdAt)
		 VALUES ('pgprobe-lookup-key', 'pgprobe-secret', 'pgprobe-hash', 'Key', '2026-01-01T00:00:00Z')`)
	pgProbeCleanup(t, r, `DELETE FROM apiKeys WHERE id = 'pgprobe-lookup-key'`)

	rows, err := r.db.Query(`EXPLAIN SELECT key FROM apiKeys WHERE lookupHash = ? LIMIT 1`, "pgprobe-hash")
	if err != nil {
		t.Fatalf("EXPLAIN: %v", err)
	}
	defer rows.Close()

	var plan string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatalf("scan plan: %v", err)
		}
		plan += line + "\n"
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate plan: %v", err)
	}

	if !strings.Contains(plan, "idx_ak_lookup") {
		t.Errorf("pg lookup plan does not use idx_ak_lookup:\n%s", plan)
	}
	if strings.Contains(plan, "Seq Scan on") {
		t.Errorf("pg lookup plan seq-scans apiKeys:\n%s", plan)
	}
}
