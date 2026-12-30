package media

import (
	json "encoding/json/v2"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Codex CLI model profiles (upstream decolua/9router@0249464d,
// src/app/api/cli-tools/codex-profiles/route.js). Every test runs against a
// temp HOME so the operator's real ~/.codex is never touched.

func codexProfilesCall(t *testing.T, method string, body any) map[string]any {
	t.Helper()
	var reqBody string
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reqBody = string(raw)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, "/api/cli-tools/codex-profiles", strings.NewReader(reqBody))
	h := NewCodexProfilesHandler()
	switch method {
	case "GET":
		h.HandleProfiles(rec, req)
	case "POST":
		h.HandleCreateProfile(rec, req)
	case "DELETE":
		h.HandleDeleteProfile(rec, req)
	}
	if rec.Code != 200 {
		t.Fatalf("%s status = %d, want 200: %s", method, rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s unmarshal: %v (%s)", method, err, rec.Body.String())
	}
	return out
}

func codexProfilesSeed(t *testing.T, files map[string]string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := filepath.Join(home, ".codex")
	for name, content := range files {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	return home
}

func TestCodexProfiles_ListEmpty(t *testing.T) {
	// No ~/.codex at all: an empty list is the answer, not an error.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	out := codexProfilesCall(t, "GET", nil)
	profiles, ok := out["profiles"].([]any)
	if !ok || len(profiles) != 0 {
		t.Fatalf("profiles = %#v, want an empty list", out["profiles"])
	}
}

func TestCodexProfiles_ListAndModel(t *testing.T) {
	codexProfilesSeed(t, map[string]string{
		"fast.config.toml":  "# codex -p fast\nmodel = \"gpt-5.5\"\nmodel_provider = \"9router\"\n",
		"slow.config.toml":  "# codex -p slow\nmodel = 'claude-opus-5'\nmodel_provider = \"9router\"\n",
		"config.toml":       "model = \"the-default-profile\"\n", // never listed
		"hand-written.toml": "model = \"ignored\"\n",             // not a profile file
	})
	out := codexProfilesCall(t, "GET", nil)
	profiles, _ := out["profiles"].([]any)
	if len(profiles) != 2 {
		t.Fatalf("profiles = %d entries, want 2 (config.toml and non-profile files excluded): %s", len(profiles), out["profiles"])
	}
	// Sorted by name; the model comes out of the TOML in both quote styles.
	first := profiles[0].(map[string]any)
	if first["name"] != "fast" || first["model"] != "gpt-5.5" || first["command"] != "codex -p fast" {
		t.Errorf("first profile = %#v, want fast / gpt-5.5 / codex -p fast", first)
	}
	second := profiles[1].(map[string]any)
	if second["name"] != "slow" || second["model"] != "claude-opus-5" {
		t.Errorf("second profile = %#v, want slow / claude-opus-5", second)
	}
}

func TestCodexProfiles_Create(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	out := codexProfilesCall(t, "POST", map[string]any{"name": "Fast", "model": " gpt-5.5 "})
	profile, _ := out["profile"].(map[string]any)
	if out["success"] != true || profile["name"] != "fast" || profile["model"] != "gpt-5.5" {
		t.Fatalf("create response = %#v", out)
	}
	if profile["command"] != "codex -p fast" {
		t.Errorf("command = %v, want codex -p fast", profile["command"])
	}

	// The exact upstream file: comment, model, provider pin.
	raw, err := os.ReadFile(filepath.Join(home, ".codex", "fast.config.toml"))
	if err != nil {
		t.Fatalf("read written file: %v", err)
	}
	wantContent := "model = \"gpt-5.5\"\n"
	if !strings.Contains(string(raw), "# codex -p fast") {
		t.Errorf("file = %q, want the command comment", raw)
	}
	if !strings.Contains(string(raw), wantContent) {
		t.Errorf("file = %q, want %q", raw, wantContent)
	}
	if !strings.Contains(string(raw), "model_provider = \"9router\"") {
		t.Errorf("file = %q, want the provider pin", raw)
	}

	// A second create over the same name rewrites, not duplicates.
	codexProfilesCall(t, "POST", map[string]any{"name": "fast", "model": "claude-opus-5"})
	listed := codexProfilesCall(t, "GET", nil)
	profiles, _ := listed["profiles"].([]any)
	if len(profiles) != 1 || profiles[0].(map[string]any)["model"] != "claude-opus-5" {
		t.Errorf("rewrite did not take: %s", listed["profiles"])
	}
}

func TestCodexProfiles_CreateValidation(t *testing.T) {
	for _, tt := range []struct {
		name string
		body map[string]any
		want string
	}{
		{"empty name", map[string]any{"name": "  ", "model": "m"}, "alphanumeric"},
		{"path traversal", map[string]any{"name": "../evil", "model": "m"}, "alphanumeric"},
		{"separator", map[string]any{"name": "a/b", "model": "m"}, "alphanumeric"},
		{"dot in name", map[string]any{"name": "a.toml", "model": "m"}, "alphanumeric"},
		{"too long", map[string]any{"name": strings.Repeat("a", 65), "model": "m"}, "alphanumeric"},
		{"reserved config", map[string]any{"name": "config", "model": "m"}, "cannot be 'config'"},
		{"reserved CONFIG", map[string]any{"name": "CONFIG", "model": "m"}, "cannot be 'config'"},
		{"empty model", map[string]any{"name": "ok", "model": "   "}, "Invalid model name"},
		{"quote in model", map[string]any{"name": "ok", "model": "mo\"del"}, "Invalid model name"},
		{"newline in model", map[string]any{"name": "ok", "model": "mo\ndel"}, "Invalid model name"},
		{"model too long", map[string]any{"name": "ok", "model": strings.Repeat("m", 257)}, "Invalid model name"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)

			rec := httptest.NewRecorder()
			raw, _ := json.Marshal(tt.body)
			req := httptest.NewRequest("POST", "/api/cli-tools/codex-profiles", strings.NewReader(string(raw)))
			NewCodexProfilesHandler().HandleCreateProfile(rec, req)

			if rec.Code != 400 {
				t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tt.want) {
				t.Errorf("body = %s, want it to name %q", rec.Body.String(), tt.want)
			}
			// Nothing was written for a rejected body.
			if _, err := os.Stat(filepath.Join(home, ".codex")); err == nil {
				t.Error("codex directory created for a rejected body")
			}
		})
	}
}

func TestCodexProfiles_Delete(t *testing.T) {
	home := codexProfilesSeed(t, map[string]string{
		"fast.config.toml": "model = \"gpt-5.5\"\n",
	})

	out := codexProfilesCall(t, "DELETE", map[string]any{"name": "Fast"})
	if out["message"] != "Profile fast deleted" {
		t.Errorf("message = %v, want 'Profile fast deleted'", out["message"])
	}
	if _, err := os.Stat(filepath.Join(home, ".codex", "fast.config.toml")); !os.IsNotExist(err) {
		t.Error("profile file still present after delete")
	}

	// Deleting an absent profile is a 404 with the upstream message.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("DELETE", "/api/cli-tools/codex-profiles", strings.NewReader(`{"name":"fast"}`))
	NewCodexProfilesHandler().HandleDeleteProfile(rec, req)
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), "Profile not found") {
		t.Errorf("second delete = %d %s, want 404 'Profile not found'", rec.Code, rec.Body.String())
	}

	// An invalid name never reaches the filesystem.
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest("DELETE", "/api/cli-tools/codex-profiles", strings.NewReader(`{"name":"../etc"}`))
	NewCodexProfilesHandler().HandleDeleteProfile(rec2, req2)
	if rec2.Code != 400 {
		t.Errorf("traversal delete = %d, want 400", rec2.Code)
	}
}

func TestCodexProfiles_ModelRE(t *testing.T) {
	for _, tt := range []struct {
		name    string
		content string
		want    string
	}{
		{"double quotes", "model = \"gpt-5.5\"\n", "gpt-5.5"},
		{"single quotes", "model = 'claude-opus-5'\n", "claude-opus-5"},
		{"leading space", "  model = \"m\"\n", "m"},
		{"no model line", "# just a comment\n", ""},
		{"hand-edited extra keys", "model = \"m\"\nfoo = \"bar\"\n", "m"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			match := codexProfileModelRE.FindSubmatch([]byte(tt.content))
			got := ""
			if match != nil {
				got = string(match[1])
			}
			if got != tt.want {
				t.Errorf("model = %q, want %q", got, tt.want)
			}
		})
	}
}
