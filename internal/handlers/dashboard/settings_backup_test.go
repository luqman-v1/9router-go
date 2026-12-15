package dashboard

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func snapshotFiles(t *testing.T, prefix string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(snapshotDir(), prefix+"*.json"))
	if err != nil {
		t.Fatalf("glob snapshots: %v", err)
	}
	return files
}

// Safety snapshots keep the newest three: the two imports before the current
// one, which is what a "my last restore went wrong" moment needs.
func TestSafetySnapshotsKeepNewestThree(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	t.Setenv("DATA_DIR", t.TempDir())
	h := &DashboardHandler{Repo: repo}

	written := make([]string, 0, 5)
	for i := 0; i < 5; i++ {
		path, err := h.writeSnapshot(context.Background(), snapshotPrefixSafety, safetySnapshotKeep)
		if err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
		written = append(written, path)
	}
	kept := snapshotFiles(t, snapshotPrefixSafety)
	if len(kept) != safetySnapshotKeep {
		t.Fatalf("kept %d safety snapshots, want %d", len(kept), safetySnapshotKeep)
	}
	// The survivors are the three most recent writes. Filenames carry
	// nanosecond timestamps, so path order is time order.
	for i, path := range written {
		exists := false
		for _, k := range kept {
			if k == path {
				exists = true
			}
		}
		if i >= 2 && !exists {
			t.Errorf("write %d (%s) should have been pruned", i, path)
		}
		if i < 2 && exists {
			t.Errorf("write %d (%s) should survive", i, path)
		}
	}
}

// Daily snapshots honour the operator's keep count.
func TestDailySnapshotsKeepConfiguredCount(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	t.Setenv("DATA_DIR", t.TempDir())
	h := &DashboardHandler{Repo: repo}

	for i := 0; i < 9; i++ {
		if _, err := h.writeSnapshot(context.Background(), snapshotPrefixDaily, 4); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}
	if got := len(snapshotFiles(t, snapshotPrefixDaily)); got != 4 {
		t.Fatalf("kept %d daily snapshots, want 4", got)
	}
	// The two kinds count independently: a safety snapshot must not be
	// pruned by daily retention, or the pre-import copy vanishes under a
	// backup cycle.
	if _, err := h.writeSnapshot(context.Background(), snapshotPrefixSafety, 3); err != nil {
		t.Fatalf("write safety: %v", err)
	}
	if got := len(snapshotFiles(t, snapshotPrefixDaily)); got != 4 {
		t.Errorf("daily count moved after a safety write: %d", got)
	}
}

func TestAutoBackupDefaultsOnKeepSeven(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	s, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("settings: %v", err)
	}
	if !s.AutoBackupEnabled {
		t.Error("auto backup should default on")
	}
	if s.AutoBackupKeep != 7 {
		t.Errorf("AutoBackupKeep = %d, want 7", s.AutoBackupKeep)
	}
}

// The boot path writes today's daily snapshot, and a gateway restarted inside
// the same day does not stack a second one.
func TestStartAutoBackupLoopWritesOneDailySnapshotPerDay(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	t.Setenv("DATA_DIR", t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	StartAutoBackupLoop(ctx, repo)
	deadline := time.Now().Add(10 * time.Second)
	for len(snapshotFiles(t, snapshotPrefixDaily)) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if got := len(snapshotFiles(t, snapshotPrefixDaily)); got != 1 {
		t.Fatalf("expected 1 daily snapshot from the boot pass, got %d", got)
	}

	// A second loop (a second boot in one day) must be a no-op while
	// today's file exists.
	StartAutoBackupLoop(ctx, repo)
	time.Sleep(200 * time.Millisecond)
	if got := len(snapshotFiles(t, snapshotPrefixDaily)); got != 1 {
		t.Errorf("expected still 1 daily snapshot, got %d", got)
	}
}

// An operator who turned auto-backup off gets no daily snapshot.
func TestStartAutoBackupLoopDisabledWritesNothing(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	t.Setenv("DATA_DIR", t.TempDir())
	if err := repo.UpdateSettingsRaw(map[string]any{
		"autoBackupEnabled": false,
		"autoBackupKeep":    7,
	}); err != nil {
		t.Fatalf("settings write: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	StartAutoBackupLoop(ctx, repo)
	time.Sleep(300 * time.Millisecond)
	if got := len(snapshotFiles(t, snapshotPrefixDaily)); got != 0 {
		t.Errorf("expected no daily snapshot with auto-backup off, got %d", got)
	}
}
