package log

// App log file rotation, retention and tail reading.
//
// The operator's LOG_FILE sink is an append-only file with no bound: on a
// long-lived gateway it grows until the disk notices, and nothing prunes it.
// This file ports the rotation/retention contract (size-triggered rotation,
// retention by age, a cap on rotated files, a periodic re-check so growth
// during runtime rotates too, and reopening the writer after a rotation) plus
// the bounded tail reader a log-serving route needs. Ported from OmniRoute
// src/lib/logRotation.ts + src/lib/logTail.ts (operator behavior).

import (
	"io"
	stdlog "log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/shutdown"
)

// SetOutput points the process logger at w. The structured logger emits through
// the standard library logger, so that is where the file sink is installed —
// and swapping it is how a reopened writer takes over after a rotation.
func SetOutput(w io.Writer) { stdlog.SetOutput(w) }

const (
	defaultAppLogMaxFileSize       = 50 << 20
	defaultAppLogRetention         = 7
	defaultAppLogMaxFiles          = 20
	defaultAppLogCheckMillis       = 60_000
	tailInitialWindowBytes         = 256 << 10
	tailMaxScanBytes         int64 = 8 << 20
)

// rotatedStampFormat is the timestamp a rotated file carries between the base
// name and the extension (app.2026-12-15_120000.log).
const rotatedStampFormat = "2006-01-02_150405"

// appLogFile is the sink OpenAppLogFile installed. The rotation loop needs it
// to reopen the current path after a rename, so it is package state guarded by
// fileMu — one sink per process, which is all main ever opens.
var (
	fileMu       sync.Mutex
	appLogFile   *os.File
	appLogPath   string
	rotationStop chan struct{}
	rotationOnce sync.Once
)

// parseAppLogFileSize reads APP_LOG_MAX_FILE_SIZE. A unit suffix (k/m/g,
// with or without the b) scales the number; a bare number is bytes. Anything
// unparseable falls back to the 50 MB default rather than disabling rotation.
func parseAppLogFileSize(raw string) int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return defaultAppLogMaxFileSize
	}
	lower := strings.ToLower(raw)
	mult := int64(1)
	switch {
	case strings.HasSuffix(lower, "kb"):
		mult, lower = 1024, strings.TrimSuffix(lower, "kb")
	case strings.HasSuffix(lower, "mb"):
		mult, lower = 1024*1024, strings.TrimSuffix(lower, "mb")
	case strings.HasSuffix(lower, "gb"):
		mult, lower = 1024*1024*1024, strings.TrimSuffix(lower, "gb")
	case strings.HasSuffix(lower, "k"):
		mult, lower = 1024, strings.TrimSuffix(lower, "k")
	case strings.HasSuffix(lower, "m"):
		mult, lower = 1024*1024, strings.TrimSuffix(lower, "m")
	case strings.HasSuffix(lower, "g"):
		mult, lower = 1024*1024*1024, strings.TrimSuffix(lower, "g")
	}
	n, err := strconv.ParseInt(strings.TrimSpace(lower), 10, 64)
	if err != nil || n <= 0 {
		return defaultAppLogMaxFileSize
	}
	return n * mult
}

func parsePositiveIntEnv(raw string, fallback int) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

// rotatedNames lists the rotated files of path: <base>.*<ext>, never the active
// file itself. mtime decides which are old and which are the newest.
func rotatedNames(path string, keep func(name string, mod time.Time) bool) []string {
	dir := filepath.Dir(path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	base := filepath.Base(path)
	prefix := strings.TrimSuffix(base, filepath.Ext(base)) + "."
	var out []string
	for _, e := range entries {
		if e.IsDir() || e.Name() == base {
			continue
		}
		if !strings.HasPrefix(e.Name(), prefix) || !strings.HasSuffix(e.Name(), filepath.Ext(base)) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if keep != nil && !keep(e.Name(), info.ModTime()) {
			continue
		}
		out = append(out, filepath.Join(dir, e.Name()))
	}
	return out
}

// rotateIfNeeded renames path to <base>.<stamp><ext> when it reached maxSize,
// and reports the rotated name ("" when nothing happened: missing file, still
// under the limit, or a failed rename — the documented policy keeps writing to
// the same file then). The caller reopens the path afterwards.
func rotateIfNeeded(path string, maxSize int64, now time.Time) string {
	info, err := os.Stat(path)
	if err != nil || info.Size() < maxSize {
		return ""
	}
	rotated := rotatedPath(path, now)
	if err := os.Rename(path, rotated); err != nil {
		return ""
	}
	return rotated
}

func rotatedPath(path string, now time.Time) string {
	ext := filepath.Ext(path)
	base := strings.TrimSuffix(filepath.Base(path), ext)
	return filepath.Join(filepath.Dir(path), base+"."+now.Format(rotatedStampFormat)+ext)
}

// cleanupOldRotatedFiles deletes rotated files whose mtime is past the
// retention window. The active file and every other file in the directory are
// left alone. Best effort: a file that cannot be stat'ed or removed is skipped.
func cleanupOldRotatedFiles(path string, retentionDays int, now time.Time) {
	if retentionDays <= 0 {
		return
	}
	cutoff := now.Add(-time.Duration(retentionDays) * 24 * time.Hour)
	for _, name := range rotatedNames(path, func(_ string, mod time.Time) bool { return mod.Before(cutoff) }) {
		_ = os.Remove(name)
	}
}

// cleanupOverflowRotatedFiles keeps only the maxFiles newest rotated files and
// removes the rest, so a size limit that never triggers (a quiet gateway) still
// bounds the directory.
func cleanupOverflowRotatedFiles(path string, maxFiles int) {
	if maxFiles <= 0 {
		return
	}
	type entry struct {
		name string
		mod  time.Time
	}
	var files []entry
	for _, name := range rotatedNames(path, nil) {
		info, err := os.Stat(name)
		if err != nil {
			continue
		}
		files = append(files, entry{name, info.ModTime()})
	}
	for i := 1; i < len(files); i++ { // insertion sort: the list is tiny
		for j := i; j > 0 && files[j].mod.After(files[j-1].mod); j-- {
			files[j], files[j-1] = files[j-1], files[j]
		}
	}
	if len(files) <= maxFiles {
		return
	}
	for _, f := range files[maxFiles:] {
		_ = os.Remove(f.name)
	}
}

// OpenAppLogFile opens path as the logger's output, runs one rotation pass at
// startup (so an oversize file left by the previous process rotates now), and
// starts the periodic re-check that catches growth during runtime. It fails
// only when the file cannot be opened; rotation itself never fails the boot.
func OpenAppLogFile(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	maxSize := parseAppLogFileSize(os.Getenv("APP_LOG_MAX_FILE_SIZE"))
	retentionDays := parsePositiveIntEnv(os.Getenv("APP_LOG_RETENTION_DAYS"), defaultAppLogRetention)
	maxFiles := parsePositiveIntEnv(os.Getenv("APP_LOG_MAX_FILES"), defaultAppLogMaxFiles)
	interval := time.Duration(parsePositiveIntEnv(os.Getenv("APP_LOG_ROTATION_CHECK_INTERVAL_MS"), defaultAppLogCheckMillis)) * time.Millisecond

	now := time.Now()
	// An oversize file left by the previous process rotates now, before the new
	// writer appends to it.
	_ = rotateIfNeeded(path, maxSize, now)
	cleanupOldRotatedFiles(path, retentionDays, now)
	cleanupOverflowRotatedFiles(path, maxFiles)

	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}

	fileMu.Lock()
	if appLogFile != nil {
		fileMu.Unlock()
		_ = f.Close()
		return nil
	}
	appLogFile = f
	appLogPath = path
	stop := make(chan struct{})
	rotationStop = stop
	fileMu.Unlock()

	SetOutput(f)

	rotationOnce.Do(func() {
		go func() {
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-stop:
					return
				case <-shutdown.Done():
					return
				case <-ticker.C:
					rotateOnce(path, maxSize, retentionDays, maxFiles, time.Now())
				}
			}
		}()
	})
	return nil
}

// rotateOnce runs one periodic pass: rotate when oversize (reopening the
// writer), then bound the directory by age and by count.
func rotateOnce(path string, maxSize int64, retentionDays, maxFiles int, now time.Time) {
	rotated := rotateIfNeeded(path, maxSize, now)
	if rotated != "" {
		reopenAfterRotation(path)
	}
	cleanupOldRotatedFiles(path, retentionDays, now)
	cleanupOverflowRotatedFiles(path, maxFiles)
}

// reopenAfterRotation points the logger at the recreated current path. A
// failure leaves the old writer in place, which keeps logging (into the
// renamed file) rather than dropping lines — the same policy the reference
// documents for a failed rotation.
func reopenAfterRotation(path string) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	fileMu.Lock()
	prev := appLogFile
	appLogFile = f
	fileMu.Unlock()
	SetOutput(f)
	if prev != nil {
		_ = prev.Close()
	}
}

// CloseAppLogFile stops the rotation loop and restores the standard error
// output. Idempotent.
func CloseAppLogFile() {
	fileMu.Lock()
	stop := rotationStop
	rotationStop = nil
	f := appLogFile
	appLogFile = nil
	appLogPath = ""
	fileMu.Unlock()
	if stop != nil {
		close(stop)
	}
	if f != nil {
		_ = f.Close()
		SetOutput(os.Stderr)
	}
}

// AppLogFilePath reports the configured app log file: the path the sink holds,
// or the LOG_FILE env var when no sink was opened (tests, and the tail handler
// before boot).
func AppLogFilePath() string {
	fileMu.Lock()
	defer fileMu.Unlock()
	if appLogPath != "" {
		return appLogPath
	}
	return os.Getenv("LOG_FILE")
}

// TailFileLines returns up to limit complete lines from the end of path.
//
// It reads from the end in doubling windows rather than the whole file, so a
// large log costs only the bytes the answer needs; the scan is bounded by
// tailMaxScanBytes, and a window that reaches the start of the file ends the
// read. A leading partial line (cut by the window) is dropped, so every line
// returned is one the writer finished.
func TailFileLines(path string, limit int) ([]string, error) {
	if limit <= 0 {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := info.Size()
	if size == 0 {
		return nil, nil
	}

	window := int64(tailInitialWindowBytes)
	if window > size {
		window = size
	}
	for {
		start := size - window
		if start < 0 {
			start = 0
		}
		lines, err := readWindowLines(f, start, size-start)
		if err != nil {
			return nil, err
		}
		if len(lines) >= limit || start == 0 || size-start >= tailMaxScanBytes {
			if len(lines) > limit {
				lines = lines[len(lines)-limit:]
			}
			return lines, nil
		}
		window = min(window*2, size)
	}
}

// readWindowLines reads [start, start+length) and returns its complete lines.
// The first line is dropped when it is not the file's first line, because a
// window that starts mid-line cut it.
func readWindowLines(f *os.File, start, length int64) ([]string, error) {
	if length <= 0 {
		return nil, nil
	}
	buf := make([]byte, length)
	n, err := f.ReadAt(buf, start)
	if err != nil && n != int(length) {
		if n <= 0 {
			return nil, err
		}
	}
	buf = buf[:n]
	text := string(buf)
	if start > 0 {
		if idx := strings.IndexByte(text, '\n'); idx >= 0 {
			text = text[idx+1:]
		} else {
			return nil, nil
		}
	}
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines, nil
}
