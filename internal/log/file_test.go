package log

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// rotatedStamp is the timestamp format a rotated file name carries, matching
// the reference contract (<base>.<YYYY-MM-DD_HHMMSS><ext>).
const rotatedStamp = "2006-01-02_150405"

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestParseAppLogFileSize(t *testing.T) {
	cases := []struct {
		raw  string
		want int64
	}{
		{"", 50 << 20},
		{"50MB", 50 << 20},
		{"50mb", 50 << 20},
		{"1kb", 1024},
		{"2k", 2048},
		{"1G", 1 << 30},
		{"1024", 1024},
		{"10 MB", 10 << 20},
		{"abc", 50 << 20},
		{"0", 50 << 20},
	}
	for _, tc := range cases {
		if got := parseAppLogFileSize(tc.raw); got != tc.want {
			t.Errorf("parseAppLogFileSize(%q) = %d, want %d", tc.raw, got, tc.want)
		}
	}
}

func TestRotateIfNeededRenamesAtTheSizeLimit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	writeFile(t, path, strings.Repeat("x", 32))

	if got := rotateIfNeeded(path, 64, time.Now()); got != "" {
		t.Fatalf("rotateIfNeeded below the limit renamed the file: %q", got)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the active file must stay in place below the limit: %v", err)
	}

	rotated := rotateIfNeeded(path, 32, time.Now())
	if rotated == "" {
		t.Fatal("rotateIfNeeded at the limit did not rotate")
	}
	wantDir := filepath.Join(dir, "app."+time.Now().Format(rotatedStamp)+".log")
	if rotated != wantDir {
		t.Fatalf("rotated name = %q, want %q", rotated, wantDir)
	}
	data, err := os.ReadFile(rotated)
	if err != nil {
		t.Fatalf("read rotated file: %v", err)
	}
	if string(data) != strings.Repeat("x", 32) {
		t.Fatalf("rotated file lost its content: %q", data)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the active path must be free for the reopened writer, stat err = %v", err)
	}

	if got := rotateIfNeeded(path, 32, time.Now()); got != "" {
		t.Fatalf("a missing active file must not rotate, got %q", got)
	}
}

func TestCleanupOldRotatedFiles(t *testing.T) {
	dir := t.TempDir()
	active := filepath.Join(dir, "app.log")
	writeFile(t, active, "active")
	old := filepath.Join(dir, "app.2020-01-01_000000.log")
	fresh := filepath.Join(dir, "app."+time.Now().Format(rotatedStamp)+".log")
	unrelated := filepath.Join(dir, "other.log")
	writeFile(t, old, "old")
	writeFile(t, fresh, "fresh")
	writeFile(t, unrelated, "keep")
	oldTime := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(old, oldTime, oldTime); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	cleanupOldRotatedFiles(active, 7, time.Now())

	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("a rotated file past retention was kept: %v", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Errorf("a fresh rotated file was deleted: %v", err)
	}
	if _, err := os.Stat(active); err != nil {
		t.Errorf("the active file was deleted: %v", err)
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Errorf("an unrelated file was deleted: %v", err)
	}
}

func TestCleanupOverflowRotatedFiles(t *testing.T) {
	dir := t.TempDir()
	active := filepath.Join(dir, "app.log")
	writeFile(t, active, "active")
	names := []string{"app.2026-01-01_000000.log", "app.2026-01-02_000000.log", "app.2026-01-03_000000.log"}
	for i, name := range names {
		path := filepath.Join(dir, name)
		writeFile(t, path, name)
		stamp := time.Date(2026, 1, i+1, 0, 0, 0, 0, time.UTC)
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatalf("chtimes: %v", err)
		}
	}

	cleanupOverflowRotatedFiles(active, 2)

	if _, err := os.Stat(filepath.Join(dir, names[0])); !os.IsNotExist(err) {
		t.Errorf("the oldest rotated file must be deleted first, err = %v", err)
	}
	for _, name := range names[1:] {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("newest rotated file %s was deleted: %v", name, err)
		}
	}
	if _, err := os.Stat(active); err != nil {
		t.Errorf("the active file was deleted: %v", err)
	}
}

func TestOpenAppLogFileRotatesAndReopens(t *testing.T) {
	t.Setenv("APP_LOG_MAX_FILE_SIZE", "1")
	t.Setenv("APP_LOG_RETENTION_DAYS", "7")
	t.Setenv("APP_LOG_MAX_FILES", "3")
	t.Setenv("APP_LOG_ROTATION_CHECK_INTERVAL_MS", "20")

	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	if err := OpenAppLogFile(path); err != nil {
		t.Fatalf("OpenAppLogFile: %v", err)
	}
	defer func() {
		CloseAppLogFile()
		if _, err := os.Stat(path); err != nil {
			t.Errorf("rotation must reopen the active path: %v", err)
		}
	}()

	Info("rotation", "one line that pushes the file past the one-byte limit")

	deadline := time.Now().Add(3 * time.Second)
	for {
		matches, _ := filepath.Glob(filepath.Join(dir, "app.*.log"))
		if len(matches) > 0 {
			// The rotation reopened the current path; the next line lands in it.
			Info("rotation", "line written after the rotation")
			for range 50 {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("reopened active file unreadable: %v", err)
				}
				if len(data) > 0 {
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
			t.Fatal("the reopened writer received no rotated-era line")
		}
		if time.Now().After(deadline) {
			t.Fatal("no rotation happened within 3s")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestOpenAppLogFileAppendsAcrossRotations(t *testing.T) {
	defer SetLevel(GetLevel())
	SetLevel(LevelInfo)
	t.Setenv("APP_LOG_MAX_FILE_SIZE", "1MB")
	t.Setenv("APP_LOG_ROTATION_CHECK_INTERVAL_MS", "60000")
	path := filepath.Join(t.TempDir(), "app.log")
	writeFile(t, path, "existing line\n")
	if err := OpenAppLogFile(path); err != nil {
		t.Fatal(err)
	}
	defer CloseAppLogFile()

	// A directory at the archive path forces a failed rename without relying on permissions.
	now := time.Now()
	if err := os.Mkdir(rotatedPath(path, now), 0o700); err != nil {
		t.Fatal(err)
	}
	appLogFile.rotateOnce(1, 7, 3, now)
	for i, msg := range []string{"after failed rename", "after successful rename"} {
		Info("rotation", msg)
		now = now.Add(time.Second)
		appLogFile.rotateOnce(1, 7, 3, now)
		data, err := os.ReadFile(rotatedPath(path, now))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), msg) || (i == 0 && !strings.HasPrefix(string(data), "existing line\n")) {
			t.Fatalf("unexpected archive after %q: %q", msg, data)
		}
	}
}

func TestAppLogFileKeepsArchiveOnReopenFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	archive := rotatedPath(path, time.Now())
	f, err := openAppLogWriter(archive)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a successful rename with the active path blocked by a directory.
	w := &appLogWriter{file: f, path: path, reopen: true}
	defer func() { _ = w.file.Close() }()
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if w.rotate(1, time.Now()) {
		t.Fatal("retention could prune the only writable archive")
	}
	if _, err := w.Write([]byte("fallback")); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(archive); err != nil || string(data) != "fallback" {
		t.Fatalf("archive = %q, err = %v", data, err)
	}
	if err := os.Rename(path, filepath.Join(dir, "unblocked")); err != nil {
		t.Fatal(err)
	}
	if !w.rotate(1, time.Now()) {
		t.Fatal("failed to reopen after the obstruction cleared")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}

func TestTailFileLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	var b strings.Builder
	for i := range 100 {
		b.WriteString("line-")
		b.WriteString(string(rune('0' + i/10)))
		b.WriteString(string(rune('0' + i%10)))
		b.WriteString("\n")
	}
	writeFile(t, path, b.String())

	lines, err := TailFileLines(path, 5)
	if err != nil {
		t.Fatalf("TailFileLines: %v", err)
	}
	if len(lines) != 5 || lines[4] != "line-99" || lines[0] != "line-95" {
		t.Fatalf("tail of 5 = %v", lines)
	}

	lines, err = TailFileLines(path, 1000)
	if err != nil {
		t.Fatalf("TailFileLines: %v", err)
	}
	if len(lines) != 100 || lines[0] != "line-00" || lines[99] != "line-99" {
		t.Fatalf("tail over the whole file = %d lines, first %q", len(lines), lines[0])
	}

	empty := filepath.Join(dir, "empty.log")
	writeFile(t, empty, "")
	lines, err = TailFileLines(empty, 10)
	if err != nil || len(lines) != 0 {
		t.Fatalf("empty file tail = %v, err = %v", lines, err)
	}

	if _, err := TailFileLines(filepath.Join(dir, "missing.log"), 10); err == nil {
		t.Fatal("a missing file must report an error")
	}
}

func TestAppLogFilePathFollowsTheEnvVar(t *testing.T) {
	t.Setenv("LOG_FILE", "/tmp/app.log")
	if got := AppLogFilePath(); got != "/tmp/app.log" {
		t.Fatalf("AppLogFilePath = %q", got)
	}
}
