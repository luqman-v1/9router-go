package app

import (
	"context"
	"path/filepath"
	"testing"

	"9router/proxy/internal/db"
)

// openTunnelTestRepo opens a database with the production schema. The shared
// helper in handlers_wiring_test.go lives in package app_test, so this file
// (package app, to reach the unexported wiring) keeps its own.
func openTunnelTestRepo(t *testing.T) *db.Repo {
	t.Helper()
	conn, err := db.OpenDatabase(filepath.Join(t.TempDir(), "tunnel.sqlite"))
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := db.EnsureCoreSchema(conn); err != nil {
		t.Fatalf("ensure core schema: %v", err)
	}
	return db.NewRepo(conn)
}

// TestTunnelSettingFlagFollowsSavedSettings pins the gate seam the watchdog
// reads on every tick. A gate that captured the setting at boot would leave a
// tunnel unsupervised when the operator enables it in the dashboard after the
// process started — which is the wiring this supervisor exists for.
func TestTunnelSettingFlagFollowsSavedSettings(t *testing.T) {
	repo := openTunnelTestRepo(t)
	flag := tunnelSettingFlag(repo, "tunnelEnabled")

	if flag() {
		t.Fatal("tunnelEnabled reports true before anything saved it")
	}
	if err := repo.UpdateSettingsRaw(map[string]any{"tunnelEnabled": true}); err != nil {
		t.Fatalf("save tunnelEnabled=true: %v", err)
	}
	if !flag() {
		t.Fatal("gate did not follow the saved tunnelEnabled=true")
	}
	if err := repo.UpdateSettingsRaw(map[string]any{"tunnelEnabled": false}); err != nil {
		t.Fatalf("save tunnelEnabled=false: %v", err)
	}
	if flag() {
		t.Fatal("gate did not follow the saved tunnelEnabled=false")
	}
}

// TestTunnelSettingFlagSurvivesReadError keeps a settings read failure from
// reading as "enabled": the supervisor must not restart tunnels against a
// configuration it could not read.
func TestTunnelSettingFlagSurvivesReadError(t *testing.T) {
	repo := openTunnelTestRepo(t)
	flag := tunnelSettingFlag(repo, "tunnelEnabled")
	if err := repo.UpdateSettingsRaw(map[string]any{"tunnelEnabled": true}); err != nil {
		t.Fatalf("save tunnelEnabled=true: %v", err)
	}
	if err := repo.RawDB().Close(); err != nil {
		t.Fatalf("close database: %v", err)
	}
	if flag() {
		t.Fatal("gate reports enabled after the settings read failed")
	}
}

// TestStartTunnelWatchdogWithoutRepoIsNoop pins the nil guard: the server is
// built without a repository in several tests, and a supervisor that panicked
// there would make every one of them fail for the wrong reason.
func TestStartTunnelWatchdogWithoutRepoIsNoop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startTunnelWatchdog(ctx, nil)
}
