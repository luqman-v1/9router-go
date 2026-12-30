package db

import (
	"context"
	"errors"
	"testing"
)

// /v1/me already used the request context for its usage windows but not for
// its allowlist read. A cancelled status request left the model-access scan running.
func TestGetAllowedModelsRespectsCanceledContext(t *testing.T) {
	conn, err := OpenDatabase(t.TempDir() + "/model-access-context.sqlite")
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

	_, err = repo.GetAllowedModelsContext(ctx, "key-test")
	if !errors.Is(err, context.Canceled) {
		t.Errorf("GetAllowedModelsContext error = %v, want context.Canceled", err)
	}
}
