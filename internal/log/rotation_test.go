package log

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAppLogFileSameSecondRotation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	writeFile(t, path, "first")
	first := rotateIfNeeded(path, 1, now)
	if first == "" {
		t.Fatal("first rotation failed")
	}
	writeFile(t, path, "second")
	if got := rotateIfNeeded(path, 1, now.Add(time.Millisecond)); got != "" {
		t.Errorf("second rotation reused an archive: %q", got)
	}
	if got, err := os.ReadFile(first); err != nil || string(got) != "first" {
		t.Fatalf("first archive = %q, err = %v", got, err)
	}
	second := rotateIfNeeded(path, 1, now.Add(time.Second))
	if got, err := os.ReadFile(second); err != nil || string(got) != "second" {
		t.Fatalf("next archive = %q, err = %v", got, err)
	}
}

func TestAppLogFileConcurrentCloseReopen(t *testing.T) {
	defer SetLevel(GetLevel())
	SetLevel(LevelInfo)
	t.Setenv("APP_LOG_MAX_FILE_SIZE", "1MB")
	t.Setenv("APP_LOG_ROTATION_CHECK_INTERVAL_MS", "60000")
	path := filepath.Join(t.TempDir(), "app.log")
	if err := OpenAppLogFile(path); err != nil {
		t.Fatal(err)
	}
	defer CloseAppLogFile()
	Info("rotation", "before close")
	old, now := appLogFile, time.Now()
	done := make(chan struct{})
	go func() {
		defer close(done)
		old.rotateOnce(1, 7, 3, now)
	}()
	CloseAppLogFile()
	err := OpenAppLogFile(path)
	<-done
	if err != nil {
		t.Fatal(err)
	}
	Info("rotation", "after reopen")
	// A delayed tick from the closed sink must never rotate the new file.
	old.rotateOnce(1, 7, 3, now.Add(time.Second))
	active, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(active), "after reopen") {
		t.Fatalf("active = %q, err = %v", active, err)
	}
	archive, err := os.ReadFile(rotatedPath(path, now))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if strings.Count(string(archive)+string(active), "before close") != 1 {
		t.Fatalf("lost or duplicated line: archive = %q, active = %q", archive, active)
	}
}
