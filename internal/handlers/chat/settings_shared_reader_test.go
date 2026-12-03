package chat

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/dbtest"
)

// TestSettingsForRequestHandsOutTheSharedValue pins the call-site change: the
// request-path helper must hand every reader the memoized settings row, not a
// private deep clone of it. The nine helpers each read one field, and each used
// to pay a full clone of the row (nine clones per request, ~9.7KB each in the
// measured rig) for the privilege.
//
// Identity is the honest assertion: a clone is a different pointer, and a
// caller that needs to mutate takes db.Repo.SettingsForRequest, which the db
// package still clones per caller.
func TestSettingsForRequestHandsOutTheSharedValue(t *testing.T) {
	f, err := os.CreateTemp("", "settings_shared_*.sqlite")
	if err != nil {
		t.Fatalf("temp file: %v", err)
	}
	f.Close()
	database, err := db.OpenDatabase(filepath.Clean(f.Name()))
	if err != nil {
		os.Remove(f.Name())
		t.Fatalf("OpenDatabase: %v", err)
	}
	cleanup := func() {
		database.Close()
		os.Remove(f.Name())
	}
	defer cleanup()
	if err := dbtest.CreateTables(database); err != nil {
		t.Fatalf("CreateTables: %v", err)
	}

	repo := db.NewRepo(database)
	h := NewChatHandler(repo)
	ctx := withRequestSettingsHolder(context.Background())

	got := h.settingsForRequest(ctx)
	shared := repo.SettingsSharedForRequest(ctx)
	if got == nil || shared == nil {
		t.Fatalf("settings read returned nil: handler=%v shared=%v", got, shared)
	}
	if got != shared {
		t.Fatalf("the request-path helper cloned the settings row (%p != %p): every reader pays a deep copy it never writes to", got, shared)
	}
}
