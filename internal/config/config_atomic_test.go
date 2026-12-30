package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestLoadJWTSecret_WritesOwnerOnlyNoTemp pins the persistence contract of the
// generated JWT secret: the file is created 0600 through a temp file that never
// survives, so a crash mid-write cannot leave a truncated secret behind.
func TestLoadJWTSecret_WritesOwnerOnlyNoTemp(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("DATA_DIR", dataDir)
	t.Setenv("JWT_SECRET", "")
	cfg := LoadConfigFromViper(NewViper())
	if cfg.JWTSecret == "" {
		t.Fatal("expected a generated JWT secret")
	}
	path := filepath.Join(dataDir, "jwt-secret")
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat secret: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("mode = %o, want 600", perm)
	}
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
	// The bytes on disk are the secret that was returned, not a partial write.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read secret: %v", err)
	}
	if string(raw) != cfg.JWTSecret {
		t.Errorf("file content = %q, want the returned secret", raw)
	}
}
