package agy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestWriteCredentials_AtomicReplace pins the persistence contract of agy's
// file-backed OAuth credential: the token file and the ACP auth state are
// replaced through a temp file, keep the mode they already had, stay 0600 when
// new, and leave nothing behind. A truncated token file would make every later
// agy spawn fail to authenticate.
func TestWriteCredentials_AtomicReplace(t *testing.T) {
	root := t.TempDir()
	dir, err := NewAccountDir(root)
	if err != nil {
		t.Fatalf("NewAccountDir: %v", err)
	}
	appData := filepath.Join(root, ".gemini", "antigravity-cli")
	tokenFile := filepath.Join(appData, "antigravity-oauth-token")
	stateFile := filepath.Join(appData, "cache", "acp-auth-state.json")
	// A previous token file with an operator-chosen mode: the rewrite keeps it.
	if err := os.WriteFile(tokenFile, []byte(`{"token":{}}`), 0o640); err != nil {
		t.Fatalf("seed token: %v", err)
	}
	if err := os.Chmod(tokenFile, 0o640); err != nil {
		t.Fatalf("chmod token: %v", err)
	}
	creds := Credentials{AccessToken: "synthetic-access", RefreshToken: "synthetic-refresh", ExpiresAt: time.Now().Add(time.Hour)}
	if err := dir.WriteCredentials(creds); err != nil {
		t.Fatalf("WriteCredentials: %v", err)
	}
	fi, err := os.Stat(tokenFile)
	if err != nil {
		t.Fatalf("stat token: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o640 {
		t.Errorf("token mode = %o, want 640 preserved", perm)
	}
	raw, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatalf("read token: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("token file is not the credential document: %v", err)
	}
	fi, err = os.Stat(stateFile)
	if err != nil {
		t.Fatalf("stat state: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("state mode = %o, want 600", perm)
	}
	for _, dir := range []string{appData, filepath.Join(appData, "cache")} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("readdir %s: %v", dir, err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".tmp-") || strings.HasSuffix(e.Name(), ".tmp") {
				t.Errorf("temp file left behind: %s", e.Name())
			}
		}
	}
}
