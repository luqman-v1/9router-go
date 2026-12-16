package proxy

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"

	"9router/proxy/internal/providers"
)

// tmpDumpPaths are the fixed, world-readable paths the 400 debug dump used to
// write the full request body to (issue #2034). Nothing may write there again.
var tmpDumpPaths = []string{"/tmp/9router-gemini-400.json", "/tmp/9router-ag-debug.json"}

// Never clear shared paths. Even a dangling link can belong to someone else.
func requireNoTmpDump(t *testing.T, phase string) {
	t.Helper()
	for _, path := range tmpDumpPaths {
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%s must be absent %s a 400 (lstat err: %v)", path, phase, err)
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
			requireNoTmpDump(t, "before")
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(tt.errBody))
			}))
			defer srv.Close()

			cfg := &providers.ProviderConfig{BaseURL: srv.URL}
			body := `{"model":"gemini-3.8-flash-medium","messages":[{"role":"user","content":"hi"}]}`
			_, err := ForwardGemini(context.Background(), srv.Client(), cfg, "ya29.fake", body, false, "proj-1", "gemini-3.8-flash-medium", "")
			var upstream *UpstreamError
			if !errors.As(err, &upstream) || upstream.StatusCode != http.StatusBadRequest {
				t.Fatalf("ForwardGemini() error = %v, want 400 UpstreamError", err)
			}
			requireNoTmpDump(t, "after")
		})
	}
}

// TestForwardGemini400SymlinkTargetUntouched: /tmp is world-writable and the
// dump name was fixed, so a local user could pre-create it as a symlink and
// have the gateway truncate and overwrite the target. The symlink target must
// keep its content.
func TestForwardGemini400SymlinkTargetUntouched(t *testing.T) {
	requireNoTmpDump(t, "before")
	scratch := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(scratch, []byte("original"), 0o600); err != nil {
		t.Fatalf("write scratch: %v", err)
	}
	victim := tmpDumpPaths[0]
	if runtime.GOOS == "windows" {
		// Probe privately so a missing /tmp cannot mask the privilege error.
		const errorPrivilegeNotHeld = syscall.Errno(1314) // Windows ERROR_PRIVILEGE_NOT_HELD
		err := os.Symlink(scratch, scratch+".probe")
		if errors.Is(err, errorPrivilegeNotHeld) {
			t.Skipf("Windows symlink privilege unavailable: %v", err)
		}
		if err != nil {
			t.Fatalf("Windows symlink probe: %v", err)
		}
	}
	if err := os.Symlink(scratch, victim); err != nil {
		t.Fatalf("symlink %s: %v", victim, err)
	}
	owned, err := os.Lstat(victim)
	if err != nil {
		t.Fatalf("stat test symlink: %v", err)
	}
	// Windows resolves file IDs lazily; capture the link's identity before the request.
	if owned.Mode()&os.ModeSymlink == 0 || !os.SameFile(owned, owned) {
		t.Fatalf("cannot verify test symlink identity: %s", victim)
	}
	t.Cleanup(func() {
		if target, err := os.Readlink(victim); err != nil || target != scratch {
			t.Errorf("test symlink changed; leaving %s untouched (readlink err: %v)", victim, err)
			return
		}
		if current, err := os.Lstat(victim); err != nil || !os.SameFile(owned, current) {
			t.Errorf("test symlink replaced; leaving %s untouched (lstat err: %v)", victim, err)
			return
		}
		if err := os.Remove(victim); err != nil {
			t.Errorf("remove test symlink: %v", err)
		}
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"status":"INVALID_ARGUMENT","message":"items.items: missing field."}}`))
	}))
	defer srv.Close()

	cfg := &providers.ProviderConfig{BaseURL: srv.URL}
	body := `{"model":"gemini-3.8-flash-medium","messages":[{"role":"user","content":"hi"}]}`
	_, err = ForwardGemini(context.Background(), srv.Client(), cfg, "ya29.fake", body, false, "proj-1", "gemini-3.8-flash-medium", "")
	var upstream *UpstreamError
	if !errors.As(err, &upstream) || upstream.StatusCode != http.StatusBadRequest {
		t.Fatalf("ForwardGemini() error = %v, want 400 UpstreamError", err)
	}
	got, readErr := os.ReadFile(scratch)
	if readErr != nil {
		t.Fatalf("read scratch: %v", readErr)
	}
	if string(got) != "original" {
		t.Errorf("symlink target was overwritten by the 400 path: %q", string(got))
	}
}
