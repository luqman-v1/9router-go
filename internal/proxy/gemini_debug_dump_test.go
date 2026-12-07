package proxy

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"9router/proxy/internal/providers"
)

// tmpDumpPaths are the fixed, world-readable paths the 400 debug dump used to
// write the full request body to (issue #2034). Nothing may write there again.
var tmpDumpPaths = []string{"/tmp/9router-gemini-400.json", "/tmp/9router-ag-debug.json"}

// clearTmpDumpPaths removes leftovers from an earlier run on the unfixed
// binary, so a stale file cannot make a passing run look red or a red run
// look clean.
func clearTmpDumpPaths(t *testing.T) {
	t.Helper()
	for _, path := range tmpDumpPaths {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("clear %s: %v", path, err)
		}
	}
	t.Cleanup(func() {
		for _, path := range tmpDumpPaths {
			_ = os.Remove(path)
		}
	})
}

func assertNoTmpDump(t *testing.T) {
	t.Helper()
	for _, path := range tmpDumpPaths {
		if _, statErr := os.Stat(path); !errors.Is(statErr, fs.ErrNotExist) {
			t.Errorf("%s exists after a 400 (stat err: %v); the request body must not reach a shared path", path, statErr)
		}
	}
}

// TestForwardGemini400WritesNoTmpFile: the request body carries the user's
// prompts and can carry credentials. A 400 must produce a log preview only —
// never a file at a predictable world-readable path.
func TestForwardGemini400WritesNoTmpFile(t *testing.T) {
	tests := []struct {
		name    string
		errBody string
	}{
		{
			name:    "invalid argument 400",
			errBody: `{"error":{"status":"INVALID_ARGUMENT","message":"items.items: missing field."}}`,
		},
		{
			name:    "thought signature 400",
			errBody: `{"error":{"status":"INVALID_ARGUMENT","message":"thought signature is missing"}}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearTmpDumpPaths(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(tt.errBody))
			}))
			defer srv.Close()

			cfg := &providers.ProviderConfig{BaseURL: srv.URL}
			body := `{"model":"gemini-3.8-flash-medium","messages":[{"role":"user","content":"hi"}]}`
			_, err := ForwardGemini(context.Background(), srv.Client(), cfg, "ya29.fake", body, false, "proj-1", "gemini-3.8-flash-medium", "")
			if err == nil {
				t.Fatal("ForwardGemini() error = nil, want 400 UpstreamError")
			}
			assertNoTmpDump(t)
		})
	}
}

// TestForwardGemini400SymlinkTargetUntouched: /tmp is world-writable and the
// dump name was fixed, so a local user could pre-create it as a symlink and
// have the gateway truncate and overwrite the target. The symlink target must
// keep its content.
func TestForwardGemini400SymlinkTargetUntouched(t *testing.T) {
	clearTmpDumpPaths(t)
	scratch := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(scratch, []byte("original"), 0o600); err != nil {
		t.Fatalf("write scratch: %v", err)
	}
	victim := tmpDumpPaths[0]
	if err := os.Symlink(scratch, victim); err != nil {
		t.Fatalf("symlink %s: %v", victim, err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"status":"INVALID_ARGUMENT","message":"items.items: missing field."}}`))
	}))
	defer srv.Close()

	cfg := &providers.ProviderConfig{BaseURL: srv.URL}
	body := `{"model":"gemini-3.8-flash-medium","messages":[{"role":"user","content":"hi"}]}`
	_, err := ForwardGemini(context.Background(), srv.Client(), cfg, "ya29.fake", body, false, "proj-1", "gemini-3.8-flash-medium", "")
	if err == nil {
		t.Fatal("ForwardGemini() error = nil, want 400 UpstreamError")
	}
	got, readErr := os.ReadFile(scratch)
	if readErr != nil {
		t.Fatalf("read scratch: %v", readErr)
	}
	if string(got) != "original" {
		t.Errorf("symlink target was overwritten by the 400 path: %q", string(got))
	}
}
