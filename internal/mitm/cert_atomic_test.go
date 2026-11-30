package mitm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSaveRootCA_AtomicReplace pins the persistence contract of the generated
// root CA: cert and key are replaced through temp files, the key stays 0600, an
// existing mode survives, and no temp is left behind. A truncated key file would
// break every later TLS interception.
func TestSaveRootCA_AtomicReplace(t *testing.T) {
	dir := t.TempDir()
	certPath := filepath.Join(dir, "cert.pem")
	keyPath := filepath.Join(dir, "key.pem")
	cert, key, err := generateRootCA()
	if err != nil {
		t.Fatalf("generateRootCA: %v", err)
	}
	if err := saveRootCA(certPath, keyPath, cert, key); err != nil {
		t.Fatalf("saveRootCA: %v", err)
	}
	fi, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("stat key: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("key mode = %o, want 600", perm)
	}
	// A second save keeps the mode the operator chose on the cert.
	if err := os.Chmod(certPath, 0o640); err != nil {
		t.Fatalf("chmod cert: %v", err)
	}
	if err := saveRootCA(certPath, keyPath, cert, key); err != nil {
		t.Fatalf("saveRootCA (second): %v", err)
	}
	fi, err = os.Stat(certPath)
	if err != nil {
		t.Fatalf("stat cert: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o640 {
		t.Errorf("cert mode = %o, want 640 preserved", perm)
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
