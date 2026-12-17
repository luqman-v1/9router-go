package dashboard

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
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

// snapshotDir returns the directory snapshots are written to.
func snapshotDir() string {
	return filepath.Join(config.ResolveDataDir(), backupsDirName)
}

var snapshotMu sync.Mutex

// writeSnapshot exports the database into one snapshot file carrying prefix
// and prunes that kind's older files down to keep. It returns the path
// written.
func (h *DashboardHandler) writeSnapshot(ctx context.Context, prefix string, keep int) (string, error) {
	snapshotMu.Lock()
	defer snapshotMu.Unlock()
	return h.writeSnapshotLocked(ctx, prefix, keep)
}

// The caller holds snapshotMu, including across a following restore.
func (h *DashboardHandler) writeSnapshotLocked(ctx context.Context, prefix string, keep int) (string, error) {
	payload, err := h.exportDatabase(ctx)
	if err != nil {
		return "", fmt.Errorf("export snapshot: %w", err)
	}
	dir := snapshotDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create snapshot directory: %w", err)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("encode snapshot: %w", err)
	}
	names, err := listSnapshots(dir, prefix)
	if err != nil {
		return "", fmt.Errorf("list snapshots: %w", err)
	}
	return createSnapshot(dir, prefix, names, keep, body, os.Link)
}

// Once the clock repeats or rolls back, persist write order in the suffix
// across restarts. The leading date still identifies the actual UTC day.
func nextSnapshotSequence(names []snapshotFile, stamp string) (uint64, error) {
	if len(names) == 0 {
		return 0, nil
	}
	last := names[len(names)-1]
	if last.sequence == math.MaxUint64 {
		return 0, errors.New("snapshot sequence exhausted")
	}
	if last.sequence != 0 || last.name >= stamp+".json" {
		return last.sequence + 1, nil
	}
	return 0, nil
}

func pruneSnapshots(dir, prefix string, keep int) error {
	if keep <= 0 {
		return nil
	}
	files, err := listSnapshots(dir, prefix)
	if err != nil {
		return fmt.Errorf("list snapshots for pruning: %w", err)
	}
	// An interrupted legacy write must not displace a recoverable backup.
	cut := len(files)
	for cut > 0 && keep > 0 {
		cut--
		if completeSnapshot(filepath.Join(dir, files[cut].name)) {
			keep--
		}
	}
	for _, file := range files[:cut] {
		if err := os.Remove(filepath.Join(dir, file.name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove old snapshot: %w", err)
		}
	}
	return nil
}

const snapshotTime = "20060102T150405.000000000"

type snapshotFile struct {
	name     string
	sequence uint64
}

func listSnapshots(dir, prefix string) ([]snapshotFile, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read snapshot directory: %w", err)
	}
	var files []snapshotFile
	for _, e := range entries {
		base, ok := strings.CutPrefix(e.Name(), prefix)
		if !ok || !e.Type().IsRegular() || !strings.HasSuffix(base, ".json") {
			continue
		}
		stamp, suffix, numbered := strings.Cut(strings.TrimSuffix(base, ".json"), "_")
		if _, err := time.Parse(snapshotTime, stamp); err != nil {
			continue
		}
		if !numbered {
			files = append(files, snapshotFile{name: e.Name()})
			continue
		}
		seq, err := strconv.ParseUint(suffix, 10, 64)
		if err != nil || len(suffix) != 20 {
			continue
		}
		files = append(files, snapshotFile{e.Name(), seq})
	}
	// Preserve ReadDir's timestamp ordering for legacy, unnumbered snapshots.
	slices.SortStableFunc(files, func(a, b snapshotFile) int { return cmp.Compare(a.sequence, b.sequence) })
	return files, nil
}

func createSnapshot(dir, prefix string, names []snapshotFile, keep int, body []byte, link func(string, string) error) (string, error) {
	stamp := prefix + time.Now().UTC().Format(snapshotTime)
	next, err := nextSnapshotSequence(names, stamp)
	if err != nil {
		return "", fmt.Errorf("reserve snapshot sequence: %w", err)
	}
	// CreateTemp uses 0600: snapshots contain credentials. A crash during the
	// write leaves only an unrecognized temporary file, never a partial backup.
	f, err := os.CreateTemp(dir, ".snapshot-*")
	if err != nil {
		return "", fmt.Errorf("stage snapshot: %w", err)
	}
	defer func() {
		if err := os.Remove(f.Name()); err != nil {
			log.Warn("dashboard", "staged snapshot cleanup failed", "error", err)
		}
	}()
	_, err = f.Write(body)
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return "", fmt.Errorf("write staged snapshot: %w", err)
	}
	path, err := linkSnapshot(dir, stamp, next, f.Name(), link)
	if err != nil {
		return "", fmt.Errorf("publish snapshot: %w", err)
	}
	// Another gateway may have published since our initial directory read.
	if err := pruneSnapshots(dir, prefix, keep); err != nil {
		log.Warn("dashboard", "snapshot pruning failed", "error", err)
	}
	// A stale writer may lose its own path to retention. Never authorize a
	// destructive import unless that path still names the staged file.
	staged, err := os.Stat(f.Name())
	if err != nil {
		return "", fmt.Errorf("stat staged snapshot: %w", err)
	}
	published, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("verify retained snapshot: %w", err)
	}
	if !os.SameFile(staged, published) {
		return "", errors.New("published snapshot replaced during retention")
	}
	return path, nil
}

func linkSnapshot(dir, stamp string, next uint64, staged string, link func(string, string) error) (string, error) {
	for ; ; next++ {
		name := stamp
		if next > 0 {
			name = fmt.Sprintf("%s_%020d", stamp, next)
		}
		path := filepath.Join(dir, name+".json")
		// Unlike Rename, Link cannot replace another writer's snapshot.
		err := link(staged, path)
		if errors.Is(err, os.ErrExist) && next < math.MaxUint64 {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("link staged snapshot: %w", err)
		}
		return path, nil
	}
}

// The auto-backup runs as a registry job (issue #2708): the job's interval
// keeps the hourly cadence the old dedicated goroutine had, while the pass
// itself stays idempotent per calendar day.
const AutoBackupIntervalMs = 3_600_000

// AutoBackupJobID is the registry id the daily auto-backup registers under.
const AutoBackupJobID = "auto_backup"

// RunAutoBackupPass is the registry job handler: one daily-snapshot attempt.
// A pass with the feature off, or with today's snapshot already written, is a
// no-op reporting zero records: a gateway that restarts every hour must not
// stack one snapshot per restart. The first pass of the day (the registry's
// immediate boot tick) keeps one snapshot per calendar day.
func RunAutoBackupPass(ctx context.Context, repo *db.Repo) (int, error) {
	if repo == nil || ctx == nil {
		return 0, nil
	}
	return autoBackupPass(ctx, &DashboardHandler{Repo: repo}, repo)
}

// autoBackupPass is one daily-snapshot attempt.
func autoBackupPass(ctx context.Context, h *DashboardHandler, repo *db.Repo) (int, error) {
	settings, err := repo.GetSettings()
	if err != nil || settings == nil || !settings.AutoBackupEnabled {
		return 0, nil
	}
	if todaySnapshotExists(snapshotPrefixDaily) {
		return 0, nil
	}
	keep := settings.AutoBackupKeep
	if keep <= 0 {
		keep = defaultAutoBackupKeep
	}
	if _, err := h.writeSnapshot(ctx, snapshotPrefixDaily, keep); err != nil {
		log.Warn("dashboard", "daily snapshot failed", "error", err)
		return 0, err
	}
	return 1, nil
}

// todaySnapshotExists reports whether a snapshot carrying today's UTC date
// already exists, keyed off the filename's leading timestamp.
func todaySnapshotExists(prefix string) bool {
	today := time.Now().UTC().Format("20060102")
	dir := snapshotDir()
	files, err := listSnapshots(dir, prefix)
	if err != nil {
		return false
	}
	for _, file := range files {
		if strings.HasPrefix(file.name, prefix+today) && completeSnapshot(filepath.Join(dir, file.name)) {
			return true
		}
	}
	return false
}

// Older versions wrote directly to the final path. Ignore interrupted exports.
func completeSnapshot(path string) (complete bool) {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() {
		if err := f.Close(); err != nil {
			complete = false
		}
	}()
	dec := jsontext.NewDecoder(f)
	if dec.PeekKind() != '{' || dec.SkipValue() != nil {
		return false
	}
	_, err = dec.ReadToken()
	return errors.Is(err, io.EOF)
}
