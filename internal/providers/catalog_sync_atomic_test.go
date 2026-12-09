package providers

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSyncModelCatalog_WritesWholeFile pins the persistence contract of the
// synced catalog: the file is replaced through a temp file in its own
// directory, so an interrupted sync cannot leave a truncated catalog behind,
// and the temp never survives the write.
func TestSyncModelCatalog_WritesWholeFile(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.MarshalWrite(w, map[string]any{
			"anthropic": map[string]any{
				"models": map[string]any{
					"claude-sonnet-4": map[string]any{"limit": map[string]int{"context": 200000, "output": 64000}},
				},
			},
		})
	}))
	defer mock.Close()
	base, err := url.Parse(mock.URL)
	if err != nil {
		t.Fatalf("parse mock url: %v", err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "model-catalog.json")
	// A previous catalog with a mode the operator chose: the rewrite keeps it.
	if err := os.WriteFile(path, []byte(`{"syncedAt":"old"}`), 0o640); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	client := &http.Client{Transport: rewriteTransport{base: base}}
	if err := SyncModelCatalog(context.Background(), client, path); err != nil {
		t.Fatalf("SyncModelCatalog: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read catalog: %v", err)
	}
	var got SyncedCatalog
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("catalog is not the synced document: %v\n%s", err, raw)
	}
	if got.SyncedAt == "old" || got.SyncedAt == "" {
		t.Errorf("syncedAt = %q, want the new sync time", got.SyncedAt)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o640 {
		t.Errorf("mode = %o, want 640 preserved", perm)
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
