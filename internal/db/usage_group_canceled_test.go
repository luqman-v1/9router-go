package db

import (
	"testing"
)

// A client abort is not a provider failure. The daily rollup writer and the
// sub-day window reader both skip `canceled`, so the per-key usage table and
// node success rate must not count it as an error.
func TestUsageGroupExcludesCanceledFromErrors(t *testing.T) {
	conn, err := OpenDatabase(t.TempDir() + "/group.sqlite")
	if err != nil {
		t.Fatalf("OpenDatabase: %v", err)
	}
	if err := EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema: %v", err)
	}
	if err := EnsureLedgerTables(conn); err != nil {
		t.Fatalf("EnsureLedgerTables: %v", err)
	}
	repo := NewRepo(conn)
	t.Cleanup(func() { _ = conn.Close() })

	for _, st := range []string{"ok", "success", "error", "canceled"} {
		if err := repo.InsertUsageHistory("openai", "gpt-5", "conn-1", "sk-abc", "/v1/chat/completions",
			10, 5, 0.001, st, 15, "{}", "{}", "sk-abc"); err != nil {
			t.Fatalf("insert %s: %v", st, err)
		}
	}

	rows, err := repo.GetUsageGroupByProviderSince("")
	if err != nil {
		t.Fatalf("GetUsageGroupByProviderSince: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	if rows[0].Requests != 4 {
		t.Errorf("requests = %d, want 4", rows[0].Requests)
	}
	if rows[0].Errors != 1 {
		t.Errorf("errors = %d, want 1 (only the error row; canceled is a client abort, not a provider failure)", rows[0].Errors)
	}
}
