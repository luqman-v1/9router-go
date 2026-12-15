package dashboard

import (
	"context"
	json "encoding/json/v2"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"9router/proxy/internal/config"
	"9router/proxy/internal/db"
	"9router/proxy/internal/log"
)

// Automatic database snapshots (9router-pro pro.3/pro.5): a safety copy is
// taken before every import, and a full snapshot is written once a day while
// autoBackupEnabled is on. Backend only — the snapshot files live under the
// data dir; the retention knobs ride the settings row.

// backupsDirName is the directory under the data dir that holds snapshots.
const backupsDirName = "backups"

// The snapshot kind rides in the filename, so retention counts per kind and
// an operator can tell a daily backup from a pre-import safety copy.
const (
	snapshotPrefixDaily  = "9router-daily-"
	snapshotPrefixSafety = "9router-safety-"
)

// safetySnapshotKeep is how many pre-import safety snapshots survive: the
// two imports before the current one, which is what a "my last restore went
// wrong" moment needs.
const safetySnapshotKeep = 3

// defaultAutoBackupKeep is the daily-snapshot retention when the operator has
// not chosen a number.
const defaultAutoBackupKeep = 7

// autoBackupInterval is how often the daily loop checks whether today's
// snapshot exists. A coarse interval is enough: the work is one export.
const autoBackupInterval = time.Hour

// snapshotDir returns the directory snapshots are written to.
func snapshotDir() string {
	return filepath.Join(config.ResolveDataDir(), backupsDirName)
}

// writeSnapshot exports the database into one snapshot file carrying prefix
// and prunes that kind's older files down to keep. It returns the path
// written.
func (h *DashboardHandler) writeSnapshot(ctx context.Context, prefix string, keep int) (string, error) {
	payload, err := h.exportDatabase(ctx)
	if err != nil {
		return "", err
	}
	dir := snapshotDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	name := prefix + time.Now().UTC().Format("20060102T150405.000000000") + ".json"
	path := filepath.Join(dir, name)
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	// 0600: the snapshot is a full backup minus the stripped secrets, and
	// it still carries every connection's credentials.
	if err := os.WriteFile(path, body, 0o600); err != nil {
		return "", err
	}
	pruneSnapshots(dir, prefix, keep)
	return path, nil
}

// pruneSnapshots deletes every file carrying prefix beyond the keep newest.
// Filenames are UTC-timestamped to the nanosecond, so name order is time
// order and no directory scan metadata is needed to find the oldest.
func pruneSnapshots(dir, prefix string, keep int) {
	if keep <= 0 {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		names = append(names, e.Name())
	}
	if len(names) <= keep {
		return
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	for _, name := range names[keep:] {
		_ = os.Remove(filepath.Join(dir, name))
	}
}

// StartAutoBackupLoop writes one full snapshot per day when the operator
// leaves autoBackupEnabled on. The settings row is read on every pass, so a
// dashboard toggle takes effect without a restart. The first pass runs at
// boot, so a gateway restarted more often than daily still keeps one
// snapshot per calendar day.
func StartAutoBackupLoop(ctx context.Context, repo *db.Repo) {
	if repo == nil || ctx == nil {
		return
	}
	h := &DashboardHandler{Repo: repo}
	go func() {
		for {
			autoBackupPass(ctx, h, repo)
			select {
			case <-ctx.Done():
				return
			case <-time.After(autoBackupInterval):
			}
		}
	}()
}

// autoBackupPass is one daily-snapshot attempt. A pass with the feature off,
// or with today's snapshot already written, is a no-op: a gateway that
// restarts every hour must not stack one snapshot per restart.
func autoBackupPass(ctx context.Context, h *DashboardHandler, repo *db.Repo) {
	settings, err := repo.GetSettings()
	if err != nil || settings == nil || !settings.AutoBackupEnabled {
		return
	}
	if todaySnapshotExists(snapshotPrefixDaily) {
		return
	}
	keep := settings.AutoBackupKeep
	if keep <= 0 {
		keep = defaultAutoBackupKeep
	}
	if _, err := h.writeSnapshot(ctx, snapshotPrefixDaily, keep); err != nil {
		log.Warn("dashboard", "daily snapshot failed", "error", err)
	}
}

// todaySnapshotExists reports whether a snapshot carrying today's UTC date
// already exists, keyed off the filename's leading timestamp.
func todaySnapshotExists(prefix string) bool {
	today := time.Now().UTC().Format("20060102")
	entries, err := os.ReadDir(snapshotDir())
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), prefix+today) {
			return true
		}
	}
	return false
}
