package db

import (
	"testing"
	"time"
)

// #2806: stampConnection ran the SQLite-only BEGIN IMMEDIATE on every engine,
// so PostgreSQL rejected every rotation stamp with a syntax error and the
// stamps never reached the rows — the round-robin position survived only in
// process memory. The differential runs the two-stamp acceptance against a
// live PostgreSQL named by TEST_PG_DSN and skips like the other pgprobe
// differentials when it is unset; the SQLite side of the contract stays
// covered by the ordering tests in rotation_test.go.
func TestStampConnectionPostgresOrdersAndPersists(t *testing.T) {
	r := pgProbeRepo(t)
	pgProbeCleanup(t, r,
		`DELETE FROM providerConnections WHERE id LIKE 'pgprobe-rr-%'`,
		`DELETE FROM providerConnections WHERE provider = 'pgprobe-rr'`,
	)

	now := time.Now().UTC().Format(time.RFC3339)
	for _, name := range []string{"pgprobe-rr-a", "pgprobe-rr-b"} {
		mustExec(t, r.db,
			`INSERT INTO providerConnections (id, provider, authType, name, data, createdAt, updatedAt)
			 VALUES (?, 'pgprobe-rr', 'apikey', ?, '{}', ?, ?)`, name, name, now, now)
	}

	first, err := r.TouchConnectionRotation("pgprobe-rr-a", 1)
	if err != nil {
		t.Fatalf("first stamp: %v", err)
	}
	second, err := r.TouchConnectionRotation("pgprobe-rr-b", 1)
	if err != nil {
		t.Fatalf("second stamp: %v", err)
	}
	if second <= first {
		t.Fatalf("second stamp %q does not sort strictly after the first %q", second, first)
	}

	// The stamps must live in the rows, not just in the return value: the
	// selector re-reads them and the guarantee has to survive a restart.
	rows, err := r.db.Query(`SELECT id, lastUsedAt FROM providerConnections WHERE id LIKE 'pgprobe-rr-%'`)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	defer func() { _ = rows.Close() }()

	stored := map[string]string{}
	for rows.Next() {
		var id, lastUsedAt string
		if err := rows.Scan(&id, &lastUsedAt); err != nil {
			t.Fatalf("scan: %v", err)
		}
		stored[id] = lastUsedAt
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	if len(stored) != 2 {
		t.Fatalf("read back %d stamped rows, want 2", len(stored))
	}
	for id, lastUsedAt := range stored {
		if lastUsedAt == "" {
			t.Errorf("%s: lastUsedAt was not persisted", id)
		}
	}
	if stored["pgprobe-rr-a"] != first {
		t.Errorf("pgprobe-rr-a row = %q, want the first stamp %q", stored["pgprobe-rr-a"], first)
	}
	if stored["pgprobe-rr-b"] != second {
		t.Errorf("pgprobe-rr-b row = %q, want the second stamp %q", stored["pgprobe-rr-b"], second)
	}
}
