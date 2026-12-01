package media

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestPiSettingsPost_KeepsFileModeAndLeavesNoTemp pins the two properties the
// write path owes pi's models.json: an operator's mode survives the rewrite,
// and the temp file the replace goes through never stays behind.
func TestPiSettingsPost_KeepsFileModeAndLeavesNoTemp(t *testing.T) {
	piTestHome(t)
	path := piWriteConfig(t, filepath.Join(".pi", "agent", "models.json"), `{"providers":{}}`)
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	rec := httptest.NewRecorder()
	body := `{"baseUrl":"http://127.0.0.1:20130","apiKey":"sk-test"}`
	NewPiHandler(nil).HandlePost(rec, httptest.NewRequest(http.MethodPost, "/api/cli-tools/pi-settings", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o640 {
		t.Errorf("mode = %o, want 640 preserved", perm)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}

// TestWriteHermesConfig_KeepsFileMode covers config.yaml and .env: the env file
// holds OPENAI_API_KEY and must stay 0600, while a config the operator made
// group-readable keeps its mode.
func TestWriteHermesConfig_KeepsFileMode(t *testing.T) {
	dir := t.TempDir()
	home := hermesHome{Name: "work", Dir: dir, ConfigPath: filepath.Join(dir, "config.yaml"), EnvPath: filepath.Join(dir, ".env")}
	if err := os.WriteFile(home.ConfigPath, []byte("telemetry: false\n"), 0o640); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	if err := os.Chmod(home.ConfigPath, 0o640); err != nil {
		t.Fatalf("chmod config: %v", err)
	}
	if err := writeHermesConfig(home, "telemetry: true\n"); err != nil {
		t.Fatalf("writeHermesConfig: %v", err)
	}
	fi, err := os.Stat(home.ConfigPath)
	if err != nil {
		t.Fatalf("stat config: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o640 {
		t.Errorf("config mode = %o, want 640 preserved", perm)
	}
	if err := writeHermesEnv(home, "sk-test"); err != nil {
		t.Fatalf("writeHermesEnv: %v", err)
	}
	fi, err = os.Stat(home.EnvPath)
	if err != nil {
		t.Fatalf("stat env: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("env mode = %o, want 600", perm)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}
