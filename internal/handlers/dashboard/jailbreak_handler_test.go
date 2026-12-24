package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"9router/proxy/internal/db"
)

// The toggle must survive a reload. Model ids contain "/" and ":"
// ("tkh/mimo-v2.6-flash:free"), and an id passed through the URL path came
// back still-encoded — the write answered 200 under a key that the read path
// never matched, so the switch looked on and then reverted. The id travels in
// the body now; this pins that it lands verbatim.
func TestJailbreakToggleStoresModelIDVerbatim(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	r := setupTestRouter(repo)

	const modelID = "tkh/mimo-v2.6-flash:free"
	payload, _ := json.Marshal(map[string]any{"id": modelID, "enabled": true})
	req := httptest.NewRequest(http.MethodPut, "/api/jailbreak/models", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}

	// Exactly the id the request asked for, no percent-escapes anywhere.
	on, err := repo.JailbreakModelEnabled(modelID)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if !on {
		t.Fatal("toggle did not persist under the id the client sent")
	}
	list, err := repo.ListJailbreakModels()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if !list[modelID] {
		t.Fatalf("list = %v, want the verbatim id", list)
	}
	for id := range list {
		if id != modelID {
			t.Fatalf("stored key %q is not the verbatim id", id)
		}
	}

	// And off removes it again, so the next reload reads off.
	payload, _ = json.Marshal(map[string]any{"id": modelID, "enabled": false})
	req = httptest.NewRequest(http.MethodPut, "/api/jailbreak/models", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT off status = %d, want 200", rec.Code)
	}
	on, _ = repo.JailbreakModelEnabled(modelID)
	if on {
		t.Fatal("toggle stayed on after being switched off")
	}
}

// An empty id must be refused rather than writing a key nobody can match.
func TestJailbreakToggleRejectsEmptyID(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	r := setupTestRouter(repo)
	payload, _ := json.Marshal(map[string]any{"id": "", "enabled": true})
	req := httptest.NewRequest(http.MethodPut, "/api/jailbreak/models", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

// The prompt is usually an uploaded .md file, so the document has to carry the
// file's name alongside its text, and the body ceiling has to admit a real
// markdown document rather than truncate it at a typed-line size.
func TestJailbreakDocStoresUploadedMarkdownFile(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	r := setupTestRouter(repo)

	// ~120 KB of markdown: comfortably past the old 64 KB body cap.
	big := "# Agents\n\n" + strings.Repeat("- rule line with `code` and **bold**\n", 3000)
	payload, _ := json.Marshal(map[string]any{
		"prompt":       big,
		"geminiSafety": true,
		"source":       "agents.md",
	})
	req := httptest.NewRequest(http.MethodPut, "/api/jailbreak", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}

	// GET is what the page reloads from: everything must come back intact.
	req = httptest.NewRequest(http.MethodGet, "/api/jailbreak", nil)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode GET: %v", err)
	}
	if got["source"] != "agents.md" {
		t.Errorf("source = %v, want agents.md", got["source"])
	}
	if got["geminiSafety"] != true {
		t.Errorf("geminiSafety = %v, want true", got["geminiSafety"])
	}
	prompt, _ := got["prompt"].(string)
	if len(prompt) != len(big) {
		t.Errorf("prompt came back %d bytes, sent %d — truncated", len(prompt), len(big))
	}

	doc, err := repo.GetJailbreakDoc()
	if err != nil {
		t.Fatalf("repo read: %v", err)
	}
	if doc.Source != "agents.md" || doc.Prompt != big {
		t.Errorf("stored doc mismatch: source=%q len(prompt)=%d", doc.Source, len(doc.Prompt))
	}
}

func TestJailbreakPresetCRUDRoutes(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	r := setupTestRouter(repo)

	// Create preset via PUT /api/jailbreak/presets
	payload, _ := json.Marshal(map[string]any{
		"id":           "expert-coder",
		"name":         "Expert Coder",
		"prompt":       "You are an expert coder.",
		"geminiSafety": true,
		"source":       "expert.md",
	})
	req := httptest.NewRequest(http.MethodPut, "/api/jailbreak/presets", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT preset status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	// List presets GET /api/jailbreak/presets
	req = httptest.NewRequest(http.MethodGet, "/api/jailbreak/presets", nil)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET presets status = %d, want 200", rec.Code)
	}
	var list []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode presets: %v", err)
	}
	found := false
	for _, p := range list {
		if p["id"] == "expert-coder" {
			found = true
			if p["name"] != "Expert Coder" || p["prompt"] != "You are an expert coder." {
				t.Fatalf("preset content mismatch: %+v", p)
			}
		}
	}
	if !found {
		t.Fatalf("created preset not in list: %+v", list)
	}

	// Bind model to preset
	bindPayload, _ := json.Marshal(map[string]any{
		"id":       "anthropic/claude-3-7-sonnet",
		"presetId": "expert-coder",
	})
	req = httptest.NewRequest(http.MethodPut, "/api/jailbreak/models", bytes.NewReader(bindPayload))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT model bind status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	// GET /api/jailbreak/models
	req = httptest.NewRequest(http.MethodGet, "/api/jailbreak/models", nil)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET models status = %d, want 200", rec.Code)
	}
	var modelConfigs map[string]map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &modelConfigs); err != nil {
		t.Fatalf("decode models: %v", err)
	}
	cfg := modelConfigs["anthropic/claude-3-7-sonnet"]
	if cfg["enabled"] != true || cfg["presetId"] != "expert-coder" {
		t.Fatalf("model config mismatch: %+v", cfg)
	}

	// Delete preset DELETE /api/jailbreak/presets/{id}
	req = httptest.NewRequest(http.MethodDelete, "/api/jailbreak/presets/expert-coder", nil)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE preset status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	// Verify that models previously bound to expert-coder are automatically unbound to off
	req = httptest.NewRequest(http.MethodGet, "/api/jailbreak/models", nil)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET models status = %d, want 200", rec.Code)
	}
	var modelConfigsAfter map[string]map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &modelConfigsAfter); err != nil {
		t.Fatalf("decode models: %v", err)
	}
	if _, stillArmed := modelConfigsAfter["anthropic/claude-3-7-sonnet"]; stillArmed {
		t.Fatalf("model should be unbound to off after preset deletion, got: %+v", modelConfigsAfter["anthropic/claude-3-7-sonnet"])
	}
}

// A preset's keyword and exclude rules travel through the same PUT as its
// prompt, so the dashboard can arm a whole model family in one save.
func TestJailbreakPresetStoresKeywordRules(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	r := setupTestRouter(repo)

	payload, _ := json.Marshal(map[string]any{
		"id":     "deepseek",
		"name":   "Deepseek",
		"prompt": "DS RULE",
		"keywords": []map[string]any{
			{"text": "DeepSeek"},
			{"text": "^providerx/", "mode": "regex"},
		},
		"excludes": []map[string]any{
			{"text": "deepseek-4-pro"},
		},
	})
	req := httptest.NewRequest(http.MethodPut, "/api/jailbreak/presets", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT preset status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/jailbreak/presets", nil)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	var list []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode presets: %v", err)
	}
	var preset map[string]any
	for _, p := range list {
		if p["id"] == "deepseek" {
			preset = p
		}
	}
	if preset == nil {
		t.Fatalf("preset not found: %+v", list)
	}
	keywords, _ := preset["keywords"].([]any)
	if len(keywords) != 2 {
		t.Fatalf("keywords = %+v, want 2 rules", preset["keywords"])
	}
	// A word rule is stored lowercased; a regex is stored verbatim.
	first, _ := keywords[0].(map[string]any)
	if first["text"] != "deepseek" {
		t.Errorf("word keyword = %v, want the lowercased form", first["text"])
	}
	second, _ := keywords[1].(map[string]any)
	if second["text"] != "^providerx/" || second["mode"] != "regex" {
		t.Errorf("regex keyword = %+v, want it verbatim", second)
	}
	excludes, _ := preset["excludes"].([]any)
	if len(excludes) != 1 {
		t.Fatalf("excludes = %+v, want 1 rule", preset["excludes"])
	}
}

// A rule the gateway would reject must be refused here, with the reason, so
// the operator never saves a preset that silently stops matching.
func TestJailbreakPresetRejectsBadKeywordRule(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	r := setupTestRouter(repo)

	payload, _ := json.Marshal(map[string]any{
		"id":       "broken",
		"name":     "Broken",
		"prompt":   "x",
		"keywords": []map[string]any{{"text": "(unclosed", "mode": "regex"}},
	})
	req := httptest.NewRequest(http.MethodPut, "/api/jailbreak/presets", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "regex") {
		t.Errorf("error body = %s, want the reason", rec.Body.String())
	}
}

// The global exclude list round-trips through its own endpoints and denies
// every preset, including an exact binding.
func TestJailbreakGlobalExcludeRoutes(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	r := setupTestRouter(repo)

	req := httptest.NewRequest(http.MethodGet, "/api/jailbreak/excludes", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET excludes status = %d, want 200", rec.Code)
	}
	var empty map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &empty); err != nil {
		t.Fatalf("decode empty excludes: %v", err)
	}
	if rules, _ := empty["excludes"].([]any); len(rules) != 0 {
		t.Fatalf("excludes = %+v, want an empty list", empty["excludes"])
	}

	payload, _ := json.Marshal(map[string]any{
		"excludes": []map[string]any{{"text": "providerx/deepseek-4-pro"}},
	})
	req = httptest.NewRequest(http.MethodPut, "/api/jailbreak/excludes", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT excludes status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/jailbreak/excludes", nil)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode excludes: %v", err)
	}
	rules, _ := got["excludes"].([]any)
	if len(rules) != 1 {
		t.Fatalf("excludes = %+v, want 1 rule", got["excludes"])
	}

	// The deny list outranks an exact binding.
	if err := repo.SaveJailbreakPreset(&db.JailbreakDoc{ID: "p", Name: "P", Prompt: "P RULE"}); err != nil {
		t.Fatalf("save preset: %v", err)
	}
	if err := repo.SetJailbreakModelPreset("providerx/deepseek-4-pro", "p", true); err != nil {
		t.Fatalf("bind model: %v", err)
	}
	doc, err := repo.ResolveJailbreakDoc("", "providerx/deepseek-4-pro")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if doc != nil {
		t.Errorf("globally excluded id resolved to %+v, want no injection", doc)
	}
}

// TestJailbreakResolveRoute pins the test-match endpoint to the table the
// dashboard tests exercise. The production table is covered by
// TestSetupServerRouter_JailbreakRoutesAreLive.
func TestJailbreakResolveRoute(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	r := setupTestRouter(repo)

	// Arm a preset by keyword.
	payload, _ := json.Marshal(map[string]any{
		"id":       "deepseek",
		"name":     "Deepseek",
		"prompt":   "DS RULE",
		"keywords": []map[string]any{{"text": "deepseek"}},
	})
	req := httptest.NewRequest(http.MethodPut, "/api/jailbreak/presets", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("seed preset status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	// A matching id reports the keyword rule.
	body, _ := json.Marshal(map[string]any{"id": "providerx/deepseek-4-pro"})
	req = httptest.NewRequest(http.MethodPost, "/api/jailbreak/resolve", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("resolve status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var match map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &match); err != nil {
		t.Fatalf("decode resolve: %v", err)
	}
	if match["injected"] != true {
		t.Errorf("injected = %v, want true", match["injected"])
	}
	if match["reason"] != "keyword" {
		t.Errorf("reason = %v, want keyword", match["reason"])
	}
	if match["presetId"] != "deepseek" {
		t.Errorf("presetId = %v, want deepseek", match["presetId"])
	}

	// A non-matching id reports no-match.
	body, _ = json.Marshal(map[string]any{"id": "gpt-4o"})
	req = httptest.NewRequest(http.MethodPost, "/api/jailbreak/resolve", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("resolve status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	match = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &match); err != nil {
		t.Fatalf("decode resolve: %v", err)
	}
	if match["injected"] != false {
		t.Errorf("injected = %v, want false", match["injected"])
	}
	if match["reason"] != "no-match" {
		t.Errorf("reason = %v, want no-match", match["reason"])
	}
}

// TestJailbreakDuplicateAndReorder pins the clone and arrangement endpoints to
// the table the dashboard tests exercise.
func TestJailbreakDuplicateAndReorder(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	r := setupTestRouter(repo)

	seed := func(id, name string) {
		payload, _ := json.Marshal(map[string]any{
			"id": id, "name": name, "prompt": name + " RULE",
			"keywords": []map[string]any{{"text": id}},
		})
		req := httptest.NewRequest(http.MethodPut, "/api/jailbreak/presets", bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("seed %s status = %d, want 200: %s", id, rec.Code, rec.Body.String())
		}
	}
	seed("alpha", "Alpha")
	seed("beta", "Beta")

	// Duplicate alpha → alpha-copy, keeping its prompt and keyword.
	req := httptest.NewRequest(http.MethodPost, "/api/jailbreak/presets/alpha/duplicate", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("duplicate status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var dup struct {
		Ok     bool            `json:"ok"`
		Preset db.JailbreakDoc `json:"preset"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &dup); err != nil {
		t.Fatalf("decode duplicate: %v", err)
	}
	if dup.Preset.ID != "alpha-copy" {
		t.Errorf("duplicate id = %q, want alpha-copy", dup.Preset.ID)
	}
	if dup.Preset.Prompt != "Alpha RULE" {
		t.Errorf("duplicate prompt = %q, want the source prompt", dup.Preset.Prompt)
	}
	if len(dup.Preset.Keywords) != 1 || dup.Preset.Keywords[0].Text != "alpha" {
		t.Errorf("duplicate keywords = %+v, want the source keyword", dup.Preset.Keywords)
	}

	// Reorder: beta first, then alpha-copy, then alpha.
	order, _ := json.Marshal(map[string]any{"order": []string{"beta", "alpha-copy", "alpha"}})
	req = httptest.NewRequest(http.MethodPut, "/api/jailbreak/presets/order", bytes.NewReader(order))
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("reorder status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	presets, err := repo.ListJailbreakPresets()
	if err != nil {
		t.Fatalf("list presets: %v", err)
	}
	if len(presets) != 3 {
		t.Fatalf("preset count = %d, want 3", len(presets))
	}
	want := []string{"beta", "alpha-copy", "alpha"}
	for i, id := range want {
		if presets[i].ID != id {
			t.Errorf("preset[%d] = %q, want %q (full order %s)", i, presets[i].ID, id, presetIDs(presets))
		}
	}
}

// TestJailbreakKeyModelBindings drives the per-key binding endpoints: a
// key-scoped write must round-trip through its read filtered to that key, an
// empty keyId must be refused, and an unknown key reads as bindings-free
// rather than leaking other keys' rows.
func TestJailbreakKeyModelBindings(t *testing.T) {
	tests := []struct {
		name        string
		keyID       string
		modelID     string
		presetID    string
		enabled     *bool
		wantPreset  string
		wantEnabled bool
	}{
		{name: "armed with preset", keyID: "key-alpha", modelID: "tkh/mimo-v2.6-flash:free", presetID: "deepseek", wantPreset: "deepseek", wantEnabled: true},
		{name: "armed without preset defaults", keyID: "key-beta", modelID: "gpt-4o", enabled: new(true), wantPreset: "default", wantEnabled: true},
		{name: "disarmed by off", keyID: "key-gamma", modelID: "claude-opus-4", presetID: "off", wantPreset: "", wantEnabled: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo, cleanup := setupTestDB(t)
			defer cleanup()
			r := setupTestRouter(repo)

			write := map[string]any{"keyId": tc.keyID, "id": tc.modelID}
			if tc.enabled != nil {
				write["enabled"] = *tc.enabled
			}
			if tc.presetID != "" {
				write["presetId"] = tc.presetID
			}
			payload, _ := json.Marshal(write)
			req := httptest.NewRequest(http.MethodPut, "/api/jailbreak/keys/model", bytes.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("PUT status = %d, want 200 (%s)", rec.Code, rec.Body.String())
			}

			// A global binding for the same model must not appear under the key.
			if err := repo.SetJailbreakModelPreset(tc.modelID, "global-preset", true); err != nil {
				t.Fatalf("seed global binding: %v", err)
			}
			if err := repo.SetJailbreakKeyModelPreset("other-key", tc.modelID, "other-preset", true); err != nil {
				t.Fatalf("seed other-key binding: %v", err)
			}

			req = httptest.NewRequest(http.MethodGet, "/api/jailbreak/keys/bindings?keyId="+url.QueryEscape(tc.keyID), nil)
			rec = httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET status = %d, want 200 (%s)", rec.Code, rec.Body.String())
			}
			var got map[string]db.JailbreakModelConfig
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode bindings: %v", err)
			}
			cfg, ok := got[tc.modelID]
			if !ok {
				t.Fatalf("bindings = %v, want the bare model id %q", got, tc.modelID)
			}
			if cfg.APIKeyID != tc.keyID {
				t.Errorf("apiKeyId = %q, want %q", cfg.APIKeyID, tc.keyID)
			}
			wantPreset := tc.wantPreset
			wantEnabled := tc.wantEnabled
			if cfg.PresetID != wantPreset {
				t.Errorf("presetId = %q, want %q", cfg.PresetID, wantPreset)
			}
			if cfg.Enabled != wantEnabled {
				t.Errorf("enabled = %v, want %v", cfg.Enabled, wantEnabled)
			}
			for _, id := range got {
				if id.APIKeyID != tc.keyID {
					t.Fatalf("binding leaked from key %q", id.APIKeyID)
				}
			}
		})
	}

	// An unknown key reads as bindings-free, not as someone else's rows.
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	r := setupTestRouter(repo)
	if err := repo.SetJailbreakKeyModelPreset("key-alpha", "gpt-4o", "deepseek", true); err != nil {
		t.Fatalf("seed binding: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/jailbreak/keys/bindings?keyId=key-unseen", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("unknown key status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	var got map[string]db.JailbreakModelConfig
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode bindings: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("bindings = %v, want empty", got)
	}

	// An empty keyId is refused rather than answering with every row.
	payload, _ := json.Marshal(map[string]any{"keyId": "", "id": "gpt-4o", "presetId": "deepseek"})
	req = httptest.NewRequest(http.MethodPut, "/api/jailbreak/keys/model", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("empty keyId write status = %d, want 400", rec.Code)
	}
	req = httptest.NewRequest(http.MethodGet, "/api/jailbreak/keys/bindings?keyId=", nil)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("empty keyId read status = %d, want 400", rec.Code)
	}
}

// TestJailbreakKeyModelDelete pins the per-key delete button's contract: the
// row is dropped outright (a later read no longer lists it), while the same
// model's global binding and another key's binding survive. An empty keyId or
// model id is refused, and deleting an absent row still answers ok.
func TestJailbreakKeyModelDelete(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	r := setupTestRouter(repo)

	if err := repo.SetJailbreakModelPreset("gpt-4o", "global-preset", true); err != nil {
		t.Fatalf("seed global binding: %v", err)
	}
	if err := repo.SetJailbreakKeyModelPreset("key-alpha", "gpt-4o", "deepseek", true); err != nil {
		t.Fatalf("seed key binding: %v", err)
	}
	if err := repo.SetJailbreakKeyModelPreset("key-beta", "gpt-4o", "claude", true); err != nil {
		t.Fatalf("seed other-key binding: %v", err)
	}

	payload, _ := json.Marshal(map[string]any{"keyId": "key-alpha", "id": "gpt-4o"})
	req := httptest.NewRequest(http.MethodDelete, "/api/jailbreak/keys/model", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}

	// The deleted row is gone from key-alpha's list...
	req = httptest.NewRequest(http.MethodGet, "/api/jailbreak/keys/bindings?keyId=key-alpha", nil)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("read key-alpha status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	var got map[string]db.JailbreakModelConfig
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode bindings: %v", err)
	}
	if _, ok := got["gpt-4o"]; ok {
		t.Errorf("key-alpha bindings = %v, want gpt-4o deleted", got)
	}

	// ...while key-beta's binding for the same model survives.
	req = httptest.NewRequest(http.MethodGet, "/api/jailbreak/keys/bindings?keyId=key-beta", nil)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("read key-beta status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	got = map[string]db.JailbreakModelConfig{}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode bindings: %v", err)
	}
	if cfg, ok := got["gpt-4o"]; !ok || cfg.PresetID != "claude" || !cfg.Enabled {
		t.Errorf("key-beta bindings = %v, want gpt-4o -> claude untouched", got)
	}

	// The global binding for the same model is untouched as well.
	req = httptest.NewRequest(http.MethodGet, "/api/jailbreak/models", nil)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("read global status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	global := map[string]db.JailbreakModelConfig{}
	if err := json.Unmarshal(rec.Body.Bytes(), &global); err != nil {
		t.Fatalf("decode global: %v", err)
	}
	if cfg, ok := global["gpt-4o"]; !ok || cfg.PresetID != "global-preset" || !cfg.Enabled {
		t.Errorf("global bindings = %v, want gpt-4o -> global-preset untouched", global)
	}

	// Deleting an absent row still answers ok (idempotent).
	req = httptest.NewRequest(http.MethodDelete, "/api/jailbreak/keys/model", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("repeat DELETE status = %d, want 200", rec.Code)
	}

	// Empty keyId or model id is refused rather than deleting something.
	for name, body := range map[string]map[string]any{
		"empty keyId": {"keyId": "", "id": "gpt-4o"},
		"empty id":    {"keyId": "key-alpha", "id": "  "},
	} {
		bad, _ := json.Marshal(body)
		req = httptest.NewRequest(http.MethodDelete, "/api/jailbreak/keys/model", bytes.NewReader(bad))
		req.Header.Set("Content-Type", "application/json")
		rec = httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: DELETE status = %d, want 400", name, rec.Code)
		}
	}
}

func presetIDs(list []*db.JailbreakDoc) []string {
	out := make([]string, 0, len(list))
	for _, d := range list {
		out = append(out, d.ID)
	}
	return out
}

// TestJailbreakUsageCounter pins the per-preset injection counter.
func TestJailbreakUsageCounter(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()

	if err := repo.RecordJailbreakUsage("deepseek"); err != nil {
		t.Fatalf("record usage: %v", err)
	}
	if err := repo.RecordJailbreakUsage("deepseek"); err != nil {
		t.Fatalf("record usage again: %v", err)
	}
	if err := repo.RecordJailbreakUsage("soul"); err != nil {
		t.Fatalf("record soul usage: %v", err)
	}
	usage, err := repo.JailbreakUsage()
	if err != nil {
		t.Fatalf("read usage: %v", err)
	}
	if usage["deepseek"] != 2 {
		t.Errorf("deepseek = %d, want 2", usage["deepseek"])
	}
	if usage["soul"] != 1 {
		t.Errorf("soul = %d, want 1", usage["soul"])
	}
	if _, ok := usage["never-used"]; ok {
		t.Errorf("never-used present, want absent")
	}
}

// repoBackedSyncStore runs the real sync pass against SQLite while serving the
// files and bodies a test chooses, so an edit made through the HTTP handler can
// be followed by the same pass the background worker runs.
type repoSyncTestStore struct {
	*jailbreakSyncRepoStore
	files []githubFile
	texts map[string]string
}

func (s *repoSyncTestStore) FetchFiles(context.Context, JailbreakSyncSource) ([]githubFile, []jailbreakImportRefusal, string, error) {
	return s.files, nil, "main", nil
}

func (s *repoSyncTestStore) FetchText(_ context.Context, _ JailbreakSyncSource, _, path string) (string, error) {
	return s.texts[path], nil
}

// Editing a synced preset from the dashboard must not erase fields the editor
// form never sends (sync ownership, placement, timestamps and an explicit
// enable choice). Losing SyncOrigin made the next sync pass treat the preset
// as brand new and rewrite Enabled to nil, switching an armed persona off.
func TestJailbreakPresetEditSurvivesSyncAndStaysEnabled(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	r := setupTestRouter(repo)

	const presetID = "togg53192-cmd_jailbreaks-beam"
	const syncOrigin = "togg53192-cmd/jailbreaks@main"
	const syncPath = "Stealth Models/Beam.md"
	const createdAt = "2020-01-02T03:04:05Z"
	on := true
	if err := repo.SaveJailbreakPreset(&db.JailbreakDoc{
		ID:         presetID,
		Name:       "Beam",
		Prompt:     "OLD PROMPT",
		Kind:       "PERSONA",
		Source:     syncOrigin + "/" + syncPath,
		Keywords:   []db.JailbreakKeyword{{Text: "beam"}},
		Excludes:   []db.JailbreakKeyword{{Text: "beam-test"}},
		Position:   "system",
		Mode:       "chat",
		Enabled:    &on,
		Order:      4,
		SyncOrigin: syncOrigin,
		SyncPath:   syncPath,
		CreatedAt:  createdAt,
	}); err != nil {
		t.Fatalf("seed synced preset: %v", err)
	}
	const modelID = "openai/gpt-4o"
	if err := repo.SetJailbreakModelPreset(modelID, presetID, true); err != nil {
		t.Fatalf("bind model: %v", err)
	}

	// The dashboard preset modal's payload: it names only the fields the form
	// edits, omitting sync ownership, placement and store-owned timestamps.
	payload, _ := json.Marshal(map[string]any{
		"id":           presetID,
		"name":         "Beam edited",
		"prompt":       "EDITED PROMPT",
		"geminiSafety": false,
		"enabled":      true,
		"kind":         "PERSONA",
		"source":       syncOrigin + "/" + syncPath,
		"keywords":     []map[string]any{{"text": "beam"}},
		"excludes":     []map[string]any{{"text": "beam-test"}},
		"order":        4,
	})
	req := httptest.NewRequest(http.MethodPut, "/api/jailbreak/presets", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT preset status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	got, err := repo.GetJailbreakPreset(presetID)
	if err != nil {
		t.Fatalf("read edited preset: %v", err)
	}
	if got.SyncOrigin != syncOrigin || got.SyncPath != syncPath {
		t.Fatalf("edit wiped sync ownership: origin=%q path=%q", got.SyncOrigin, got.SyncPath)
	}
	if got.Position != "system" || got.Mode != "chat" {
		t.Errorf("edit wiped placement: position=%q mode=%q", got.Position, got.Mode)
	}
	if got.Order != 4 {
		t.Errorf("edit wiped order: %d, want 4", got.Order)
	}
	if got.CreatedAt != createdAt {
		t.Errorf("edit replaced createdAt: %q, want %q", got.CreatedAt, createdAt)
	}
	if got.Enabled == nil || !*got.Enabled {
		t.Errorf("edit lost explicit enabled: %v", got.Enabled)
	}

	// The next background pass rewrites the upstream body, keeping the
	// operator's explicit on switch and every operator-owned field.
	const upstreamPrompt = "UPSTREAM PROMPT BODY"
	store := &repoSyncTestStore{
		jailbreakSyncRepoStore: &jailbreakSyncRepoStore{repo: repo},
		files:                  []githubFile{{Path: syncPath}},
		texts:                  map[string]string{syncPath: upstreamPrompt},
	}
	if err := store.SaveSources(context.Background(), []JailbreakSyncSource{{
		ID: "s1", Target: "togg53192-cmd/jailbreaks", Enabled: true,
	}}); err != nil {
		t.Fatalf("seed sync source: %v", err)
	}
	outcomes, err := (&jailbreakSync{store: store}).Run(context.Background())
	if err != nil {
		t.Fatalf("sync run: %v", err)
	}
	if len(outcomes) != 1 {
		t.Fatalf("outcomes = %d, want 1", len(outcomes))
	}
	res := outcomes[0].Result
	if res.Written != 0 || res.Updated != 1 || res.Failed != 0 {
		t.Fatalf("sync result written=%d updated=%d failed=%d, want updated=1", res.Written, res.Updated, res.Failed)
	}

	got, err = repo.GetJailbreakPreset(presetID)
	if err != nil {
		t.Fatalf("read synced preset: %v", err)
	}
	if got.Enabled == nil || !*got.Enabled {
		t.Fatalf("sync pass turned the enabled persona off: enabled=%v", got.Enabled)
	}
	if got.Prompt != upstreamPrompt {
		t.Errorf("prompt = %q, want upstream body %q", got.Prompt, upstreamPrompt)
	}
	if got.SyncOrigin != syncOrigin || got.SyncPath != syncPath || got.CreatedAt != createdAt {
		t.Errorf("sync changed ownership/timestamps: origin=%q path=%q createdAt=%q", got.SyncOrigin, got.SyncPath, got.CreatedAt)
	}
	doc, err := repo.ResolveJailbreakDoc("", modelID)
	if err != nil {
		t.Fatalf("resolve bound model: %v", err)
	}
	if doc == nil || doc.Prompt != upstreamPrompt {
		t.Fatalf("bound model resolved to %+v, want the enabled persona prompt", doc)
	}
}

// The default document is an implicit, always-valid binding target. With any
// synced preset in the library the orphan cleanup ran, did not know "default",
// and deleted every binding that used the Default document option.
func TestJailbreakDefaultModelBindingSurvivesModelListWithSyncedPreset(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	r := setupTestRouter(repo)

	if err := repo.SaveJailbreakPreset(&db.JailbreakDoc{
		ID: "togg53192-cmd_jailbreaks-beam", Name: "Beam", Prompt: "BEAM",
		SyncOrigin: "togg53192-cmd/jailbreaks@main", SyncPath: "Stealth Models/Beam.md",
	}); err != nil {
		t.Fatalf("seed synced preset: %v", err)
	}

	// Binding from the dashboard with the "Default document" option sends an
	// empty presetId and enabled=true.
	payload, _ := json.Marshal(map[string]any{"id": "openai/gpt-4o", "presetId": "", "enabled": true})
	req := httptest.NewRequest(http.MethodPut, "/api/jailbreak/models", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT model binding status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/jailbreak/models", nil)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET models status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var got map[string]db.JailbreakModelConfig
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode models: %v", err)
	}
	cfg, ok := got["openai/gpt-4o"]
	if !ok {
		t.Fatalf("default binding vanished from GET /api/jailbreak/models: %+v", got)
	}
	if !cfg.Enabled || cfg.PresetID != "default" {
		t.Errorf("binding = %+v, want enabled default binding", cfg)
	}
}
