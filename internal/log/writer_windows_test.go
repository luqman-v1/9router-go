package log

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAppLogWindowsPath(t *testing.T) {
	long := strings.Repeat(`directory\`, 30) + "app.log"
	for _, tc := range []struct{ name, path, want string }{
		{"short", `C:\app.log`, `C:\app.log`},
		{"drive", `C:\` + long, `\\?\C:\` + long},
		{"UNC", `\\server\share\` + long, `\\?\UNC\server\share\` + long},
		{"extended", `\\?\C:\` + long, `\\?\C:\` + long},
		{"device", `\\.\pipe\` + long, `\\.\pipe\` + long},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := appLogWindowsPath(tc.path); got != tc.want {
				t.Errorf("path = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestOpenAppLogFileLongPath(t *testing.T) {
	defer SetLevel(GetLevel())
	SetLevel(LevelInfo)
	t.Setenv("APP_LOG_ROTATION_CHECK_INTERVAL_MS", "60000")
	part := strings.Repeat("a", 110)
	path := filepath.Join(t.TempDir(), part, part, part, "app.log")
	if err := OpenAppLogFile(path); err != nil {
		t.Fatal(err)
	}
	defer CloseAppLogFile()
	Info("rotation", "first")
	now := time.Now()
	appLogFile.rotateOnce(1, 7, 3, now)
	Info("rotation", "second")
	for name, line := range map[string]string{rotatedPath(path, now): "first", path: "second"} {
		if got, err := os.ReadFile(name); err != nil || !strings.Contains(string(got), line) {
			t.Errorf("wanted %q, got %q, err = %v", line, got, err)
		}
	}
}
