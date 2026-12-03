package oauth

import (
	json "encoding/json/v2"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// GET /api/oauth/commandcode/auto-import reads the CLI credential from
// ~/.commandcode/auth.json on the server host (upstream
// decolua/9router@b114fa9f parity) and returns the fields the dashboard fills
// into the API-key form.
func TestHandleCommandcodeAutoImport_Found(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	authDir := filepath.Join(home, ".commandcode")
	if err := os.MkdirAll(authDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	authJSON := `{"apiKey":"user_abc123","userId":"u-1","userName":"lwx","keyName":"legion5","authenticatedAt":"2026-12-01T00:00:00Z"}`
	if err := os.WriteFile(filepath.Join(authDir, "auth.json"), []byte(authJSON), 0o600); err != nil {
		t.Fatalf("write auth.json: %v", err)
	}

	handler := NewOAuthHandler(nil)
	req := httptest.NewRequest("GET", "/api/oauth/commandcode/auto-import", nil)
	rec := httptest.NewRecorder()
	handler.HandleCommandcodeAutoImport(rec, req)

	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp["found"] != true {
		t.Fatalf("found = %v, want true: %s", resp["found"], rec.Body.String())
	}
	if resp["apiKey"] != "user_abc123" {
		t.Errorf("apiKey = %v, want user_abc123", resp["apiKey"])
	}
	for k, want := range map[string]string{
		"userId":          "u-1",
		"userName":        "lwx",
		"keyName":         "legion5",
		"authenticatedAt": "2026-12-01T00:00:00Z",
	} {
		if resp[k] != want {
			t.Errorf("%s = %v, want %v", k, resp[k], want)
		}
	}
	if resp["source"] == "" || resp["source"] == nil {
		t.Error("source is empty; the route must name the file it read")
	}
}

func TestHandleCommandcodeAutoImport_MissingFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	handler := NewOAuthHandler(nil)
	req := httptest.NewRequest("GET", "/api/oauth/commandcode/auto-import", nil)
	rec := httptest.NewRecorder()
	handler.HandleCommandcodeAutoImport(rec, req)

	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp["found"] != false {
		t.Errorf("found = %v, want false with no auth file", resp["found"])
	}
	if resp["error"] == "" || resp["error"] == nil {
		t.Error("error message is empty; the operator needs the paths that were checked")
	}
}

func TestHandleCommandcodeAutoImport_UnusableFiles(t *testing.T) {
	for _, tt := range []struct {
		name string
		body string
	}{
		{name: "empty apiKey", body: `{"apiKey":"","userId":"u-1"}`},
		{name: "blank apiKey", body: `{"apiKey":"   "}`},
		{name: "apiKey not a string", body: `{"apiKey":42}`},
		{name: "corrupt json", body: `{not json`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			authDir := filepath.Join(home, ".commandcode")
			if err := os.MkdirAll(authDir, 0o700); err != nil {
				t.Fatalf("mkdir: %v", err)
			}
			if err := os.WriteFile(filepath.Join(authDir, "auth.json"), []byte(tt.body), 0o600); err != nil {
				t.Fatalf("write auth.json: %v", err)
			}

			handler := NewOAuthHandler(nil)
			req := httptest.NewRequest("GET", "/api/oauth/commandcode/auto-import", nil)
			rec := httptest.NewRecorder()
			handler.HandleCommandcodeAutoImport(rec, req)

			var resp map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if resp["found"] != false {
				t.Errorf("found = %v, want false for an unusable auth file (%s)", resp["found"], tt.body)
			}
		})
	}
}
