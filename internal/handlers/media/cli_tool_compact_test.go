package media

import (
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The compact-model preference (upstream decolua/9router@ad5ba898) reaches
// Claude Code through the only header an operator can add:
// ANTHROPIC_CUSTOM_HEADERS. These tests pin what the settings route writes,
// what it leaves alone, and what a reset takes back off.

func readClaudeSettings(t *testing.T, home string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("parse settings: %v\n%s", err, b)
	}
	return out
}

func envOf(t *testing.T, cfg map[string]any) map[string]any {
	t.Helper()
	env, ok := cfg["env"].(map[string]any)
	if !ok {
		t.Fatalf("settings has no env object: %v", cfg)
	}
	return env
}

func postClaudeSettings(t *testing.T, h *CLIToolHandler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/cli-tools/claude-settings", strings.NewReader(body))
	req.URL.Path = "/api/cli-tools/claude-settings"
	rec := httptest.NewRecorder()
	h.HandleCLIToolPost(rec, req)
	return rec
}

func TestCLIToolPostWritesCompactModelHeader(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	rec := postClaudeSettings(t, NewCLIToolHandler(nil, nil),
		`{"baseUrl":"http://127.0.0.1:20128","apiKey":"sk-compact-test","compactModel":"groq/llama-3.3-70b"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	cfg := readClaudeSettings(t, home)
	env := envOf(t, cfg)
	headers, _ := env["ANTHROPIC_CUSTOM_HEADERS"].(string)
	if !strings.Contains(headers, "x-9router-compact-model: groq/llama-3.3-70b") {
		t.Errorf("ANTHROPIC_CUSTOM_HEADERS = %q, want the compact-model line", headers)
	}
	if got, _ := env["CLAUDE_CODE_GATEWAY_HINT_HEADERS"].(string); got != "1" {
		t.Errorf("CLAUDE_CODE_GATEWAY_HINT_HEADERS = %q, want \"1\" — without it Claude Code forwards no custom headers", got)
	}
	if got, ok := cfg["precomputeCompactionEnabled"].(bool); !ok || got {
		t.Errorf("precomputeCompactionEnabled = %v, want false — a separate compact model cannot use the CLI's precomputation", cfg["precomputeCompactionEnabled"])
	}
}

// A header the user wrote by hand is theirs: the compact line is added beside
// it, never instead of it.
func TestCLIToolPostKeepsOtherCustomHeaders(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	seed := `{"env":{"ANTHROPIC_BASE_URL":"http://127.0.0.1:20128","ANTHROPIC_CUSTOM_HEADERS":"x-keep-me: yes"}}`
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(seed), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := postClaudeSettings(t, NewCLIToolHandler(nil, nil),
		`{"baseUrl":"http://127.0.0.1:20128","compactModel":"groq/llama-3.3-70b"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	env := envOf(t, readClaudeSettings(t, home))
	headers, _ := env["ANTHROPIC_CUSTOM_HEADERS"].(string)
	if !strings.Contains(headers, "x-keep-me: yes") {
		t.Errorf("ANTHROPIC_CUSTOM_HEADERS = %q, the user's own line was dropped", headers)
	}
	if !strings.Contains(headers, "x-9router-compact-model: groq/llama-3.3-70b") {
		t.Errorf("ANTHROPIC_CUSTOM_HEADERS = %q, want the compact-model line beside it", headers)
	}
}

// Clearing the preference removes our line and restores what it displaced: the
// values we wrote come back off, and the user's previous value goes back on.
func TestCLIToolPostClearsCompactModelAndRestoresIt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	seed := `{
		"env": {
			"ANTHROPIC_BASE_URL": "http://127.0.0.1:20128",
			"ANTHROPIC_CUSTOM_HEADERS": "x-keep-me: yes\nx-9router-compact-model: groq/llama-3.3-70b",
			"CLAUDE_CODE_GATEWAY_HINT_HEADERS": "1"
		},
		"precomputeCompactionEnabled": false,
		"_9routerCompactRestore": {"precompute": true}
	}`
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(seed), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := postClaudeSettings(t, NewCLIToolHandler(nil, nil), `{"baseUrl":"http://127.0.0.1:20128","compactModel":""}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	cfg := readClaudeSettings(t, home)
	env := envOf(t, cfg)
	headers, _ := env["ANTHROPIC_CUSTOM_HEADERS"].(string)
	if strings.Contains(headers, "x-9router-compact-model") {
		t.Errorf("ANTHROPIC_CUSTOM_HEADERS = %q, the compact line survived the clear", headers)
	}
	if !strings.Contains(headers, "x-keep-me: yes") {
		t.Errorf("ANTHROPIC_CUSTOM_HEADERS = %q, the user's own line was dropped", headers)
	}
	if _, ok := env["CLAUDE_CODE_GATEWAY_HINT_HEADERS"]; ok {
		t.Errorf("CLAUDE_CODE_GATEWAY_HINT_HEADERS = %v, want removed — nothing else asked for it", env["CLAUDE_CODE_GATEWAY_HINT_HEADERS"])
	}
	if got, ok := cfg["precomputeCompactionEnabled"].(bool); !ok || !got {
		t.Errorf("precomputeCompactionEnabled = %v, want the restored true", cfg["precomputeCompactionEnabled"])
	}
	if _, ok := cfg["_9routerCompactRestore"]; ok {
		t.Errorf("_9routerCompactRestore survived the clear: %v", cfg["_9routerCompactRestore"])
	}
}

// An absent field leaves the setting exactly as it is: a client that never
// configured a compact model must not gain one from an unrelated apply.
func TestCLIToolPostWithoutCompactModelLeavesItAlone(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	seed := `{"env":{"ANTHROPIC_BASE_URL":"http://127.0.0.1:20128","ANTHROPIC_CUSTOM_HEADERS":"x-keep-me: yes"}}`
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(seed), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := postClaudeSettings(t, NewCLIToolHandler(nil, nil), `{"baseUrl":"http://127.0.0.1:20128","model":"opus"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	env := envOf(t, readClaudeSettings(t, home))
	headers, _ := env["ANTHROPIC_CUSTOM_HEADERS"].(string)
	if headers != "x-keep-me: yes" {
		t.Errorf("ANTHROPIC_CUSTOM_HEADERS = %q, want it untouched", headers)
	}
	if _, ok := env["CLAUDE_CODE_GATEWAY_HINT_HEADERS"]; ok {
		t.Errorf("CLAUDE_CODE_GATEWAY_HINT_HEADERS appeared without a compact model: %v", env["CLAUDE_CODE_GATEWAY_HINT_HEADERS"])
	}
}

// An unusable compact model is refused here rather than written as a header the
// router would silently ignore.
func TestCLIToolPostRejectsInvalidCompactModel(t *testing.T) {
	for _, model := range []string{"bad,model", strings.Repeat("m", 513), "[1m]"} {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)

		body, err := json.Marshal(map[string]any{"baseUrl": "http://127.0.0.1:20128", "compactModel": model})
		if err != nil {
			t.Fatal(err)
		}
		rec := postClaudeSettings(t, NewCLIToolHandler(nil, nil), string(body))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("compactModel %q: status = %d, want 400: %s", model, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "Invalid compact model") {
			t.Errorf("compactModel %q: body = %s, want \"Invalid compact model\"", model, rec.Body.String())
		}
		if _, err := os.Stat(filepath.Join(home, ".claude", "settings.json")); err == nil {
			t.Errorf("compactModel %q: a refused apply still wrote the settings file", model)
		}
	}
}

// GET reports the configured compact model, so the form shows what is live.
func TestCLIToolGetReportsCompactModel(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	seed := `{"env":{"ANTHROPIC_BASE_URL":"http://127.0.0.1:20128","ANTHROPIC_CUSTOM_HEADERS":"x-keep-me: yes\nx-9router-compact-model: groq/llama-3.3-70b"}}`
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(seed), 0o644); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/cli-tools/claude-settings", nil)
	req.URL.Path = "/api/cli-tools/claude-settings"
	rec := httptest.NewRecorder()
	NewCLIToolHandler(nil, nil).HandleCLIToolGet(rec, req)

	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("parse: %v", err)
	}
	curr, ok := resp["currentConfig"].(map[string]any)
	if !ok {
		t.Fatalf("missing currentConfig: %v", resp)
	}
	if curr["compactModel"] != "groq/llama-3.3-70b" {
		t.Errorf("compactModel = %v, want groq/llama-3.3-70b", curr["compactModel"])
	}
}
