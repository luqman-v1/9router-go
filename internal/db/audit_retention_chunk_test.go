package db

import (
	"context"
	"testing"
	"time"
)

// The hourly audit sweep used to issue one unbounded DELETE. It now deletes in
// the same bounded chunks as the other retention passes, and still removes every
// expired row exactly once.
func TestAuditDeleteOlderThanChunksAndRemovesAll(t *testing.T) {
	conn, err := OpenDatabase(t.TempDir() + "/audit-retention.sqlite")
	if err != nil {
		t.Fatalf("OpenDatabase: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema: %v", err)
	}

	repo := NewRepo(conn)
	old := time.Now().Add(-2 * time.Hour).UnixMicro()
	for i := 0; i < 7; i++ {
		if _, err := conn.Exec(
			`INSERT INTO audit_log (id, tenant_id, created_at) VALUES (?, ?, ?)`,
			"audit-old-"+string(rune('a'+i)), AuditTenant, old,
		); err != nil {
			t.Fatalf("seed audit row %d: %v", i, err)
		}
	}
	if _, err := conn.Exec(
		`INSERT INTO audit_log (id, tenant_id, created_at) VALUES (?, ?, ?)`,
		"audit-new", AuditTenant, time.Now().UnixMicro(),
	); err != nil {
		t.Fatalf("seed live audit row: %v", err)
	}

	prevChunk := retentionChunkSize
	retentionChunkSize = 3
	t.Cleanup(func() { retentionChunkSize = prevChunk })

	removed, err := repo.Audit().DeleteOlderThan(context.Background(), time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatalf("DeleteOlderThan: %v", err)
	}
	if removed != 7 {
		t.Fatalf("removed = %d, want 7 expired rows", removed)
	}

	var remaining int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE created_at < ?`, old).Scan(&remaining); err != nil {
		t.Fatalf("count remaining expired rows: %v", err)
	}
	if remaining != 0 {
		t.Errorf("expired audit rows remaining = %d, want 0", remaining)
	}
}
