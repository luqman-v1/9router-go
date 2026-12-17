package dashboard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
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
			t.Errorf("write %d (%s) should survive", i, path)
		}
		if i < 2 && exists {
			t.Errorf("write %d (%s) should have been pruned", i, path)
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

// The boot path writes today's daily snapshot, and a second pass inside
// the same day does not stack a second one.
func TestRunAutoBackupPassWritesOneDailySnapshotPerDay(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	t.Setenv("DATA_DIR", t.TempDir())

	records, err := RunAutoBackupPass(context.Background(), repo)
	if err != nil {
		t.Fatalf("boot pass: %v", err)
	}
	if records != 1 {
		t.Fatalf("boot pass records = %d, want 1", records)
	}
	if got := len(snapshotFiles(t, snapshotPrefixDaily)); got != 1 {
		t.Fatalf("expected 1 daily snapshot from the boot pass, got %d", got)
	}

	// A second pass (a second boot in one day) must be a no-op while
	// today's file exists.
	records, err = RunAutoBackupPass(context.Background(), repo)
	if err != nil {
		t.Fatalf("second pass: %v", err)
	}
	if records != 0 {
		t.Errorf("second pass records = %d, want 0 (idempotent per day)", records)
	}
	if got := len(snapshotFiles(t, snapshotPrefixDaily)); got != 1 {
		t.Errorf("expected still 1 daily snapshot, got %d", got)
	}
}

// An operator who turned auto-backup off gets no daily snapshot.
func TestRunAutoBackupPassDisabledWritesNothing(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	t.Setenv("DATA_DIR", t.TempDir())
	if err := repo.UpdateSettingsRaw(map[string]any{
		"autoBackupEnabled": false,
		"autoBackupKeep":    7,
	}); err != nil {
		t.Fatalf("settings write: %v", err)
	}

	records, err := RunAutoBackupPass(context.Background(), repo)
	if err != nil {
		t.Fatalf("pass with auto-backup off: %v", err)
	}
	if records != 0 {
		t.Errorf("records = %d, want 0 with auto-backup off", records)
	}
	if got := len(snapshotFiles(t, snapshotPrefixDaily)); got != 0 {
		t.Errorf("expected no daily snapshot with auto-backup off, got %d", got)
	}
}

func TestSnapshotRepeatedTimestamp(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	synctest.Test(t, func(t *testing.T) {
		if err := os.MkdirAll(snapshotDir(), 0o755); err != nil {
			t.Fatal(err)
		}
		previous := filepath.Join(snapshotDir(), snapshotPrefixSafety+time.Now().UTC().Format("20060102T150405.000000000")+".json")
		if err := os.WriteFile(previous, []byte("previous"), 0o600); err != nil {
			t.Fatal(err)
		}
		var paths []string
		for i := 0; i < 8; i++ {
			h := &DashboardHandler{Repo: repo}
			path, err := h.writeSnapshot(t.Context(), snapshotPrefixSafety, safetySnapshotKeep)
			if err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				if b, err := os.ReadFile(previous); err != nil || string(b) != "previous" {
					t.Fatalf("pre-existing snapshot overwritten: %v", err)
				}
			}
			paths = append(paths, path)
		}
		if got := snapshotFiles(t, snapshotPrefixSafety); !slices.Equal(got, paths[5:]) {
			t.Fatalf("survivors %v, want %v", got, paths[5:])
		}
	})
}

func TestSnapshotClockRollback(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	var paths []string
	for _, hour := range []time.Duration{10, 11, 12, 10, 10} {
		synctest.Test(t, func(t *testing.T) {
			time.Sleep(hour * time.Hour)
			h := &DashboardHandler{Repo: repo}
			path, err := h.writeSnapshot(t.Context(), snapshotPrefixSafety, safetySnapshotKeep)
			if err != nil {
				t.Fatal(err)
			}
			paths = append(paths, path)
		})
	}
	slices.Sort(paths[2:]) // Glob sorts by wall time, not write order.
	if got := snapshotFiles(t, snapshotPrefixSafety); !slices.Equal(got, paths[2:]) {
		t.Fatalf("survivors %v, want %v", got, paths[2:])
	}
}

func TestSnapshotWritersWithSameInitialListing(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	dir := snapshotDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, day := range []string{"19990101", "19990102", "19990103"} {
		name := snapshotPrefixSafety + day + "T000000.000000000.json"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	before, err := listSnapshots(dir, snapshotPrefixSafety)
	if err != nil {
		t.Fatal(err)
	}
	// Independent gateways can both finish listing before either publishes.
	want := []string{filepath.Join(dir, snapshotPrefixSafety+"19990103T000000.000000000.json")}
	synctest.Test(t, func(t *testing.T) {
		for _, body := range []string{`{"writer":1}`, `{"writer":2}`} {
			path, err := createSnapshot(dir, snapshotPrefixSafety, before, safetySnapshotKeep, []byte(body), os.Link)
			if err != nil {
				t.Fatal(err)
			}
			want = append(want, path)
		}
	})
	if got, err := os.ReadFile(want[1]); err != nil || string(got) != `{"writer":1}` {
		t.Fatalf("first writer's snapshot lost: %v", err)
	}
	if got := snapshotFiles(t, snapshotPrefixSafety); !slices.Equal(got, want) {
		t.Fatalf("survivors %v, want %v", got, want)
	}
}

func TestSnapshotDailyRecoversFromInterruptedWrite(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	synctest.Test(t, func(t *testing.T) {
		if err := os.MkdirAll(snapshotDir(), 0o755); err != nil {
			t.Fatal(err)
		}
		partial := filepath.Join(snapshotDir(), snapshotPrefixDaily+time.Now().UTC().Format(snapshotTime)+".json")
		if err := os.WriteFile(partial, []byte(`{"settings":`), 0o600); err != nil {
			t.Fatal(err)
		}
		h := &DashboardHandler{Repo: repo}
		autoBackupPass(t.Context(), h, repo)
		autoBackupPass(t.Context(), h, repo)
		files := snapshotFiles(t, snapshotPrefixDaily)
		if len(files) != 2 || !todaySnapshotExists(snapshotPrefixDaily) {
			t.Fatalf("want one completed snapshot alongside the interrupted one, got %v", files)
		}
		if got, err := os.ReadFile(partial); err != nil || string(got) != `{"settings":` {
			t.Fatalf("interrupted snapshot overwritten: %v", err)
		}
	})
}

func TestSnapshotDelayedWriterCannotReportPrunedCopy(t *testing.T) {
	dir := t.TempDir()
	var stale []snapshotFile
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(time.Hour)
		for i := range 5 {
			before, err := listSnapshots(dir, snapshotPrefixSafety)
			if err != nil {
				t.Fatal(err)
			}
			if i == 2 {
				stale = before // writer pauses at sequence 1 while 2, 3, 4 publish
			}
			if _, err := createSnapshot(dir, snapshotPrefixSafety, before, safetySnapshotKeep, []byte(`{}`), os.Link); err != nil {
				t.Fatal(err)
			}
		}
	})
	// After rollback the stale sequence 2 has a different timestamp, so its
	// path is available even though the file is already outside retention.
	synctest.Test(t, func(t *testing.T) {
		path, err := createSnapshot(dir, snapshotPrefixSafety, stale, safetySnapshotKeep, []byte(`{"delayed":true}`), os.Link)
		if path != "" || !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stale writer returned %q, %v; want missing snapshot error", path, err)
		}
	})
}

func TestSnapshotPartialDoesNotCostRetentionSlot(t *testing.T) {
	dir := t.TempDir()
	for _, day := range []string{"19990101", "19990102", "19990103"} {
		body := `{}`
		if day == "19990103" {
			body = `{"unfinished":`
		}
		name := snapshotPrefixSafety + day + "T000000.000000000.json"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	before, err := listSnapshots(dir, snapshotPrefixSafety)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := createSnapshot(dir, snapshotPrefixSafety, before, safetySnapshotKeep, []byte(`{}`), os.Link); err != nil {
		t.Fatal(err)
	}
	if !completeSnapshot(filepath.Join(dir, snapshotPrefixSafety+"19990101T000000.000000000.json")) {
		t.Fatal("partial snapshot displaced a valid safety backup")
	}
}

func TestSnapshotUnsupportedHardLinksFailClosed(t *testing.T) {
	dir := t.TempDir()
	old := snapshotPrefixSafety + "19990101T000000.000000000.json"
	if err := os.WriteFile(filepath.Join(dir, old), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	unsupported := func(src, dst string) error {
		return &os.LinkError{Op: "link", Old: src, New: dst, Err: errors.ErrUnsupported}
	}
	path, err := createSnapshot(dir, snapshotPrefixSafety, nil, 1, []byte(`{"new":true}`), unsupported)
	if path != "" || !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("unsupported links returned %q, %v", path, err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 || files[0].Name() != old {
		t.Fatalf("failed publication changed backups: %v, %v", files, err)
	}
}

func TestSnapshotParallelWrites(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	synctest.Test(t, func(t *testing.T) {
		const count = 16
		paths := make([]string, count)
		var wg sync.WaitGroup
		for i := range count {
			wg.Go(func() {
				h := &DashboardHandler{Repo: repo}
				path, err := h.writeSnapshot(t.Context(), snapshotPrefixSafety, safetySnapshotKeep)
				if err != nil {
					t.Errorf("write %d: %v", i, err)
					return
				}
				paths[i] = path
			})
		}
		wg.Wait()
		slices.Sort(paths)
		if len(slices.Compact(slices.Clone(paths))) != count {
			t.Fatalf("duplicate snapshot paths: %v", paths)
		}
		if got := snapshotFiles(t, snapshotPrefixSafety); !slices.Equal(got, paths[count-safetySnapshotKeep:]) {
			t.Fatalf("survivors %v, paths %v", got, paths)
		}
	})
}
