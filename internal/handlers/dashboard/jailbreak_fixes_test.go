package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"9router/proxy/internal/db"
)

func jbSetup(t *testing.T) (*db.Repo, http.Handler) {
	repo, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)
	return repo, setupTestRouter(repo)
}

func jbRequest(t *testing.T, h http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func jbOK(t *testing.T, rec *httptest.ResponseRecorder) []byte {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	return rec.Body.Bytes()
}

func jbDecode(t *testing.T, body []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(body, v); err != nil {
		t.Fatal(err)
	}
}

type jbPreview struct {
	Injected   bool             `json:"injected"`
	Reason     string           `json:"reason"`
	PresetID   string           `json:"presetId"`
	PresetName string           `json:"presetName"`
	Prompt     string           `json:"prompt"`
	Messages   []map[string]any `json:"messages"`
}

func TestJailbreakPreviewMatchesPositionAndMode(t *testing.T) {
	repo, r := jbSetup(t)
	for _, s := range []struct{ id, model, prompt, position, mode string }{
		{"chatp", "preview/chat", "CHAT RULE", "append", "chat"},
		{"appendp", "preview/append", "APPEND RULE", "append", ""},
		{"systemp", "preview/system", "SYSTEM RULE", "", ""},
	} {
		if err := repo.SaveJailbreakPreset(&db.JailbreakDoc{ID: s.id, Name: s.id, Prompt: s.prompt, Position: s.position, Mode: s.mode}); err != nil {
			t.Fatal(err)
		}
		if err := repo.SetJailbreakModelPreset(s.model, s.id, true); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		id, prompt, preset string
		msgs               []map[string]any
	}{
		{"preview/chat", "CHAT RULE", "chatp", []map[string]any{{"role": "user", "content": "hi"}, {"role": "user", "content": "CHAT RULE"}}},
		{"preview/append", "APPEND RULE", "appendp", []map[string]any{{"role": "user", "content": "hi"}, {"role": "system", "content": "APPEND RULE"}}},
		{"preview/system", "SYSTEM RULE", "systemp", []map[string]any{{"role": "system", "content": "SYSTEM RULE"}, {"role": "user", "content": "hi"}}},
	} {
		body := jbOK(t, jbRequest(t, r, http.MethodPost, "/api/jailbreak/preview", map[string]any{"id": tc.id, "messages": []map[string]any{{"role": "user", "content": "hi"}}}))
		var out jbPreview
		jbDecode(t, body, &out)
		if !out.Injected || out.Reason != "exact-binding" || out.PresetID != tc.preset || out.PresetName != tc.preset || out.Prompt != tc.prompt {
			t.Errorf("%s metadata = %+v", tc.id, out)
		}
		if !reflect.DeepEqual(out.Messages, tc.msgs) {
			t.Errorf("%s messages = %#v, want %#v", tc.id, out.Messages, tc.msgs)
		}
	}
}
func TestJailbreakPresetEditPreservesOmittedFields(t *testing.T) {
	repo, r := jbSetup(t)
	on := true
	const createdAt = "2020-01-02T03:04:05Z"
	if err := repo.SaveJailbreakPreset(&db.JailbreakDoc{ID: "full", Name: "Full Preset", Prompt: "ORIGINAL PROMPT", GeminiSafety: true, Source: "agents.md", Kind: "PERSONA", Keywords: []db.JailbreakKeyword{{Text: "full-kw"}}, Excludes: []db.JailbreakKeyword{{Text: "full-ex"}}, Position: "system", Mode: "chat", Enabled: &on, Order: 4, SyncOrigin: "owner/repo@main", SyncPath: "Stealth Models/Full.md", CreatedAt: createdAt}); err != nil {
		t.Fatal(err)
	}
	jbOK(t, jbRequest(t, r, http.MethodPut, "/api/jailbreak/presets", map[string]any{"id": "full", "prompt": "UPDATED PROMPT"}))
	got, err := repo.GetJailbreakPreset("full")
	if err != nil {
		t.Fatal(err)
	}
	if got.Prompt != "UPDATED PROMPT" || got.Name != "Full Preset" || !got.GeminiSafety || got.Source != "agents.md" || got.Kind != "PERSONA" || len(got.Keywords) != 1 || got.Keywords[0].Text != "full-kw" || len(got.Excludes) != 1 || got.Excludes[0].Text != "full-ex" || got.Position != "system" || got.Mode != "chat" || got.Order != 4 || got.Enabled == nil || !*got.Enabled || got.SyncOrigin != "owner/repo@main" || got.SyncPath != "Stealth Models/Full.md" || got.CreatedAt != createdAt {
		t.Errorf("partial edit lost omitted fields: %+v", got)
	}
	jbOK(t, jbRequest(t, r, http.MethodPut, "/api/jailbreak/presets", map[string]any{"id": "full", "name": "Full Renamed", "prompt": "SECOND PROMPT", "geminiSafety": false, "source": "", "kind": "", "keywords": []any{}, "excludes": []any{}, "position": "system", "mode": "", "enabled": false, "order": 0}))
	got, err = repo.GetJailbreakPreset("full")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Full Renamed" || got.Prompt != "SECOND PROMPT" || got.GeminiSafety || got.Source != "" || got.Kind != "" || len(got.Keywords) != 0 || len(got.Excludes) != 0 || got.Mode != "" || got.Order != 0 || got.Enabled == nil || *got.Enabled || got.SyncOrigin != "owner/repo@main" || got.SyncPath != "Stealth Models/Full.md" || got.CreatedAt != createdAt {
		t.Errorf("explicit edit applied wrong fields: %+v", got)
	}
}
func TestJailbreakDuplicatePresetValidationAndFields(t *testing.T) {
	repo, r := jbSetup(t)
	post := func(id, body string) *httptest.ResponseRecorder {
		var payload any
		if body != "" {
			if err := json.Unmarshal([]byte(body), &payload); err != nil {
				t.Fatal(err)
			}
		}
		return jbRequest(t, r, http.MethodPost, "/api/jailbreak/presets/"+id+"/duplicate", payload)
	}
	if rec := post("missing", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("missing source status = %d: %s", rec.Code, rec.Body)
	}
	on := true
	if err := repo.SaveJailbreakPreset(&db.JailbreakDoc{ID: "blank", Name: "Blank", Prompt: "", GeminiSafety: true, Source: "blank.md", Kind: "PERSONA", Keywords: []db.JailbreakKeyword{{Text: "blank-kw"}}, Excludes: []db.JailbreakKeyword{{Text: "blank-ex"}}, Position: "append", Mode: "chat", Enabled: &on, SyncOrigin: "owner/repo@main", SyncPath: "Blank.md"}); err != nil {
		t.Fatal(err)
	}
	if err := repo.SaveJailbreakPreset(&db.JailbreakDoc{ID: "taken", Name: "Taken", Prompt: "TAKEN RULE"}); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Preset db.JailbreakDoc `json:"preset"`
	}
	jbDecode(t, jbOK(t, post("blank", "")), &out)
	c := out.Preset
	if c.ID != "blank-copy" || c.Name != "Blank (copy)" || c.Prompt != "" || !c.GeminiSafety || c.Source != "blank.md" || c.Kind != "PERSONA" || c.Position != "append" || c.Mode != "chat" || c.Enabled == nil || !*c.Enabled || c.SyncOrigin != "" || c.SyncPath != "" || len(c.Keywords) != 1 || len(c.Excludes) != 1 {
		t.Errorf("clone fields = %+v", c)
	}
	jbDecode(t, jbOK(t, post("blank", "")), &out)
	if out.Preset.ID != "blank-copy-2" {
		t.Errorf("second duplicate id = %q", out.Preset.ID)
	}
	for _, tc := range []struct {
		body string
		code int
	}{{`{"id":"blank"}`, http.StatusBadRequest}, {`{"id":"taken"}`, http.StatusConflict}, {`{"id":"blank-explicit"}`, http.StatusOK}} {
		if rec := post("blank", tc.body); rec.Code != tc.code {
			t.Errorf("duplicate %s status = %d, want %d: %s", tc.body, rec.Code, tc.code, rec.Body)
		}
	}
	got, err := repo.GetJailbreakPreset("blank-explicit")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "blank-explicit" || got.Position != "append" || got.Mode != "chat" {
		t.Errorf("explicit duplicate = %+v", got)
	}
}
func TestJailbreakPreviewVariantAndEmptyMessages(t *testing.T) {
	repo, r := jbSetup(t)
	if err := repo.CreateVariant(context.Background(), "stealth-artful", "openai/gpt-4o", "VARIANT RULE"); err != nil {
		t.Fatal(err)
	}
	body := jbOK(t, jbRequest(t, r, http.MethodPost, "/api/jailbreak/preview", map[string]any{"id": "stealth-artful", "messages": []map[string]any{{"role": "user", "content": "hi"}}}))
	var out jbPreview
	jbDecode(t, body, &out)
	want := []map[string]any{{"role": "system", "content": "VARIANT RULE"}, {"role": "user", "content": "hi"}}
	if !out.Injected || out.Reason != "variant" || out.PresetID != "stealth-artful" || out.PresetName != "stealth-artful" || out.Prompt != "VARIANT RULE" || !reflect.DeepEqual(out.Messages, want) {
		t.Errorf("variant preview = %+v, want messages %#v", out, want)
	}
	var raw map[string]json.RawMessage
	jbDecode(t, jbOK(t, jbRequest(t, r, http.MethodPost, "/api/jailbreak/preview", map[string]any{"id": "unmatched-model"})), &raw)
	if string(raw["injected"]) != "false" || string(raw["messages"]) != "[]" {
		t.Errorf("empty-message preview = %v", raw)
	}
}
