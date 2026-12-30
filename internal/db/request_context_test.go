package db

import (
	"context"
	"errors"
	"testing"
)

// The request-path reads used to run on context.Background. A client that timed
// out left its auth lookup and blocked-IP gate running against the database.
func TestRequestPathReadsRespectCanceledContext(t *testing.T) {
	conn, err := OpenDatabase(t.TempDir() + "/request-context.sqlite")
	if err != nil {
		t.Fatalf("OpenDatabase: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema: %v", err)
	}
	repo := NewRepo(conn)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := repo.GetApiKeyByKeyContext(ctx, "sk-test"); !errors.Is(err, context.Canceled) {
		t.Errorf("GetApiKeyByKeyContext error = %v, want context.Canceled", err)
	}
	if _, err := repo.FindApiKeyByLookupContext(ctx, "lookup"); !errors.Is(err, context.Canceled) {
		t.Errorf("FindApiKeyByLookupContext error = %v, want context.Canceled", err)
	}
	if _, err := repo.GetKVScopeContext(ctx, ScopeBlockedIPs); !errors.Is(err, context.Canceled) {
		t.Errorf("GetKVScopeContext error = %v, want context.Canceled", err)
	}
	if _, err := repo.IsIPBlockedContext(ctx, "198.51.100.5"); !errors.Is(err, context.Canceled) {
		t.Errorf("IsIPBlockedContext error = %v, want context.Canceled", err)
	}
}
