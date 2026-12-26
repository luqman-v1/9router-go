package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/db"
)

func TestJailbreakPreviewMatchesPositionAndMode(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	r := setupTestRouter(repo)

	seed := func(doc *db.JailbreakDoc, modelID string) {
		t.Helper()
		if err := repo.SaveJailbreakPreset(doc); err != nil {
			t.Fatalf("save preset %s: %v", doc.ID, err)
		}
		if err := repo.SetJailbreakModelPreset(modelID, doc.ID, true); err != nil {
			t.Fatalf("arm model %s: %v", modelID, err)
		}
	}
	seed(&db.JailbreakDoc{ID: "chatp", Name: "Chat Preset", Prompt: "CHAT RULE", Mode: "chat", Position: "append"}, "preview/chat")
	seed(&db.JailbreakDoc{ID: "appendp", Name: "Append Preset", Prompt: "APPEND RULE", Position: "append"}, "preview/append")
	seed(&db.JailbreakDoc{ID: "systemp", Name: "System Preset", Prompt: "SYSTEM RULE"}, "preview/system")
	seed(&db.JailbreakDoc{ID: "emptyp", Name: "Empty Preset", Prompt: ""}, "preview/empty")

	type previewOut struct {
		Injected   bool             `json:"injected"`
		Reason     string           `json:"reason"`
		PresetID   string           `json:"presetId"`
		PresetName string           `json:"presetName"`
		Prompt     string           `json:"prompt"`
		Messages   []map[string]any `json:"messages"`
	}
	preview := func(modelID string) previewOut {
		t.Helper()
		payload, _ := json.Marshal(map[string]any{
			"id":       modelID,
			"messages": []map[string]any{{"role": "user", "content": "hi"}},
		})
		req := httptest.NewRequest(http.MethodPost, "/api/jailbreak/preview", bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("preview %s status = %d, want 200: %s", modelID, rec.Code, rec.Body.String())
		}
		var out previewOut
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode preview %s: %v", modelID, err)
		}
		return out
	}

	chat := preview("preview/chat")
	if !chat.Injected || chat.Reason != "exact-binding" || chat.PresetID != "chatp" || chat.PresetName != "Chat Preset" || chat.Prompt != "CHAT RULE" {
		t.Fatalf("chat preview metadata = %+v", chat)
	}
	if len(chat.Messages) != 2 {
		t.Fatalf("chat preview messages = %+v, want two turns", chat.Messages)
	}
	if chat.Messages[0]["role"] != "user" || chat.Messages[0]["content"] != "hi" {
		t.Errorf("chat preview first message = %#v, want original user message", chat.Messages[0])
	}
	if chat.Messages[1]["role"] != "user" || chat.Messages[1]["content"] != "CHAT RULE" {
		t.Errorf("chat preview second message = %#v, want trailing user prompt", chat.Messages[1])
	}

	appendOut := preview("preview/append")
	if len(appendOut.Messages) != 2 {
		t.Fatalf("append preview messages = %+v, want two messages", appendOut.Messages)
	}
	if appendOut.Messages[0]["role"] != "user" || appendOut.Messages[0]["content"] != "hi" {
		t.Errorf("append preview first message = %#v, want original user message", appendOut.Messages[0])
	}
	if appendOut.Messages[1]["role"] != "system" || appendOut.Messages[1]["content"] != "APPEND RULE" {
		t.Errorf("append preview second message = %#v, want appended system prompt", appendOut.Messages[1])
	}

	systemOut := preview("preview/system")
	if len(systemOut.Messages) != 2 {
		t.Fatalf("system preview messages = %+v, want two messages", systemOut.Messages)
	}
	if systemOut.Messages[0]["role"] != "system" || systemOut.Messages[0]["content"] != "SYSTEM RULE" {
		t.Errorf("system preview first message = %#v, want prepended system prompt", systemOut.Messages[0])
	}
	if systemOut.Messages[1]["role"] != "user" || systemOut.Messages[1]["content"] != "hi" {
		t.Errorf("system preview second message = %#v, want original user message", systemOut.Messages[1])
	}

	empty := preview("preview/empty")
	if empty.Injected || empty.Reason != "empty-prompt" || empty.Prompt != "" {
		t.Fatalf("empty preview = %+v, want no injection with empty-prompt", empty)
	}
	if len(empty.Messages) != 1 || empty.Messages[0]["content"] != "hi" {
		t.Errorf("empty preview mutated messages: %+v", empty.Messages)
	}
}

func TestJailbreakPresetEditPreservesEveryOmittedField(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	r := setupTestRouter(repo)

	on := true
	const createdAt = "2020-01-02T03:04:05Z"
	if err := repo.SaveJailbreakPreset(&db.JailbreakDoc{
		ID:           "full",
		Name:         "Full Preset",
		Prompt:       "ORIGINAL PROMPT",
		GeminiSafety: true,
		Source:       "agents.md",
		Kind:         "PERSONA",
		Keywords:     []db.JailbreakKeyword{{Text: "full-kw"}},
		Excludes:     []db.JailbreakKeyword{{Text: "full-ex"}},
		Position:     "system",
		Mode:         "chat",
		Enabled:      &on,
		Order:        4,
		SyncOrigin:   "owner/repo@main",
		SyncPath:     "Stealth Models/Full.md",
		CreatedAt:    createdAt,
	}); err != nil {
		t.Fatalf("seed full preset: %v", err)
	}

	put := func(payload map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPut, "/api/jailbreak/presets", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("PUT preset status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
	}

	// Partial edit: only id and prompt are sent; everything else must survive.
	put(map[string]any{"id": "full", "prompt": "UPDATED PROMPT"})
	got, err := repo.GetJailbreakPreset("full")
	if err != nil {
		t.Fatalf("read edited preset: %v", err)
	}
	if got.Prompt != "UPDATED PROMPT" {
		t.Errorf("prompt = %q, want UPDATED PROMPT", got.Prompt)
	}
	if got.Name != "Full Preset" || !got.GeminiSafety || got.Source != "agents.md" || got.Kind != "PERSONA" {
		t.Errorf("omitted metadata not preserved: name=%q safety=%v source=%q kind=%q", got.Name, got.GeminiSafety, got.Source, got.Kind)
	}
	if len(got.Keywords) != 1 || got.Keywords[0].Text != "full-kw" {
		t.Errorf("omitted keywords = %+v, want full-kw", got.Keywords)
	}
	if len(got.Excludes) != 1 || got.Excludes[0].Text != "full-ex" {
		t.Errorf("omitted excludes = %+v, want full-ex", got.Excludes)
	}
	if got.Position != "system" || got.Mode != "chat" || got.Order != 4 {
		t.Errorf("omitted placement/order not preserved: position=%q mode=%q order=%d", got.Position, got.Mode, got.Order)
	}
	if got.Enabled == nil || !*got.Enabled {
		t.Errorf("omitted enabled not preserved: %v", got.Enabled)
	}
	if got.SyncOrigin != "owner/repo@main" || got.SyncPath != "Stealth Models/Full.md" || got.CreatedAt != createdAt {
		t.Errorf("omitted ownership/timestamps not preserved: origin=%q path=%q createdAt=%q", got.SyncOrigin, got.SyncPath, got.CreatedAt)
	}

	// Explicit values, including false, empty strings/lists and zero order,
	// still overwrite the stored values.
	put(map[string]any{
		"id":           "full",
		"name":         "Full Renamed",
		"prompt":       "SECOND PROMPT",
		"geminiSafety": false,
		"source":       "",
		"kind":         "",
		"keywords":     []any{},
		"excludes":     []any{},
		"position":     "system",
		"mode":         "",
		"enabled":      false,
		"order":        0,
	})
	got, err = repo.GetJailbreakPreset("full")
	if err != nil {
		t.Fatalf("read explicitly updated preset: %v", err)
	}
	if got.Name != "Full Renamed" || got.Prompt != "SECOND PROMPT" || got.GeminiSafety {
		t.Errorf("explicit metadata not applied: name=%q prompt=%q safety=%v", got.Name, got.Prompt, got.GeminiSafety)
	}
	if got.Source != "" || got.Kind != "" || len(got.Keywords) != 0 || len(got.Excludes) != 0 {
		t.Errorf("explicit clears not applied: source=%q kind=%q keywords=%+v excludes=%+v", got.Source, got.Kind, got.Keywords, got.Excludes)
	}
	if got.Position != "system" || got.Mode != "" || got.Order != 0 {
		t.Errorf("explicit placement/order not applied: position=%q mode=%q order=%d", got.Position, got.Mode, got.Order)
	}
	if got.Enabled == nil || *got.Enabled {
		t.Errorf("explicit enabled=false not applied: %v", got.Enabled)
	}
	if got.SyncOrigin != "owner/repo@main" || got.SyncPath != "Stealth Models/Full.md" || got.CreatedAt != createdAt {
		t.Errorf("omitted ownership/timestamps lost on explicit edit: origin=%q path=%q createdAt=%q", got.SyncOrigin, got.SyncPath, got.CreatedAt)
	}
}

func TestJailbreakDuplicatePresetValidationAndFields(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	r := setupTestRouter(repo)

	postDuplicate := func(id string, body []byte) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/jailbreak/presets/"+id+"/duplicate", bytes.NewReader(body))
		if len(body) > 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// Missing source must be 404, not a blank duplicate.
	if rec := postDuplicate("missing", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("missing source duplicate status = %d, want 404: %s", rec.Code, rec.Body.String())
	}

	on := true
	if err := repo.SaveJailbreakPreset(&db.JailbreakDoc{
		ID:           "blank",
		Name:         "Blank",
		Prompt:       "",
		GeminiSafety: true,
		Source:       "blank.md",
		Kind:         "PERSONA",
		Keywords:     []db.JailbreakKeyword{{Text: "blank-kw"}},
		Excludes:     []db.JailbreakKeyword{{Text: "blank-ex"}},
		Position:     "append",
		Mode:         "chat",
		Enabled:      &on,
		SyncOrigin:   "owner/repo@main",
		SyncPath:     "Blank.md",
	}); err != nil {
		t.Fatalf("seed blank preset: %v", err)
	}
	if err := repo.SaveJailbreakPreset(&db.JailbreakDoc{ID: "taken", Name: "Taken", Prompt: "TAKEN RULE"}); err != nil {
		t.Fatalf("seed taken preset: %v", err)
	}

	var out struct {
		Ok     bool            `json:"ok"`
		Preset db.JailbreakDoc `json:"preset"`
	}
	rec := postDuplicate("blank", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("empty-prompt source duplicate status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode duplicate: %v", err)
	}
	clone := out.Preset
	if clone.ID != "blank-copy" || clone.Name != "Blank (copy)" || clone.Prompt != "" {
		t.Errorf("clone identity = id=%q name=%q prompt=%q", clone.ID, clone.Name, clone.Prompt)
	}
	if !clone.GeminiSafety || clone.Source != "blank.md" || clone.Kind != "PERSONA" {
		t.Errorf("clone metadata lost: safety=%v source=%q kind=%q", clone.GeminiSafety, clone.Source, clone.Kind)
	}
	if len(clone.Keywords) != 1 || clone.Keywords[0].Text != "blank-kw" {
		t.Errorf("clone keywords = %+v, want blank-kw", clone.Keywords)
	}
	if len(clone.Excludes) != 1 || clone.Excludes[0].Text != "blank-ex" {
		t.Errorf("clone excludes = %+v, want blank-ex", clone.Excludes)
	}
	if clone.Position != "append" || clone.Mode != "chat" {
		t.Errorf("clone placement = position=%q mode=%q, want append/chat", clone.Position, clone.Mode)
	}
	if clone.Enabled == nil || !*clone.Enabled {
		t.Errorf("clone enabled = %v, want explicit true preserved", clone.Enabled)
	}
	if clone.SyncOrigin != "" || clone.SyncPath != "" {
		t.Errorf("clone copied sync ownership: origin=%q path=%q", clone.SyncOrigin, clone.SyncPath)
	}

	// Second auto-generated name skips the taken copy id.
	rec = postDuplicate("blank", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("second duplicate status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	out = struct {
		Ok     bool            `json:"ok"`
		Preset db.JailbreakDoc `json:"preset"`
	}{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode second duplicate: %v", err)
	}
	if out.Preset.ID != "blank-copy-2" {
		t.Errorf("second duplicate id = %q, want blank-copy-2", out.Preset.ID)
	}

	// Explicit ids: same as source is 400, an existing target is 409, and a
	// free target succeeds.
	if rec := postDuplicate("blank", []byte(`{"id":"blank"}`)); rec.Code != http.StatusBadRequest {
		t.Errorf("explicit same-as-source status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if rec := postDuplicate("blank", []byte(`{"id":"taken"}`)); rec.Code != http.StatusConflict {
		t.Errorf("explicit existing target status = %d, want 409: %s", rec.Code, rec.Body.String())
	}
	rec = postDuplicate("blank", []byte(`{"id":"blank-explicit"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("explicit free target status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	got, err := repo.GetJailbreakPreset("blank-explicit")
	if err != nil {
		t.Fatalf("read explicit duplicate: %v", err)
	}
	if got.ID != "blank-explicit" || got.Position != "append" || got.Mode != "chat" {
		t.Errorf("explicit duplicate = %+v, want id blank-explicit with copied placement", got)
	}
}

func TestJailbreakPreviewVariantAndEmptyMessages(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	r := setupTestRouter(repo)

	if err := repo.CreateVariant(context.Background(), "stealth-artful", "openai/gpt-4o", "VARIANT RULE"); err != nil {
		t.Fatalf("CreateVariant: %v", err)
	}

	post := func(payload map[string]any) map[string]json.RawMessage {
		t.Helper()
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/jailbreak/preview", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("preview status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		var out map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode preview: %v", err)
		}
		return out
	}

	// A variant resolves by its own name and previews its prompt as the
	// prepended system message.
	out := post(map[string]any{
		"id":       "stealth-artful",
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	})
	for key, want := range map[string]string{
		"injected":   "true",
		"reason":     `"variant"`,
		"presetId":   `"stealth-artful"`,
		"presetName": `"stealth-artful"`,
		"prompt":     `"VARIANT RULE"`,
	} {
		if string(out[key]) != want {
			t.Errorf("variant preview %s = %s, want %s", key, out[key], want)
		}
	}
	var msgs []map[string]any
	if err := json.Unmarshal(out["messages"], &msgs); err != nil {
		t.Fatalf("decode variant messages: %v", err)
	}
	if len(msgs) != 2 || msgs[0]["role"] != "system" || msgs[0]["content"] != "VARIANT RULE" || msgs[1]["content"] != "hi" {
		t.Errorf("variant preview messages = %+v, want prepended system prompt before original", msgs)
	}

	// No messages still answers with an array rather than JSON null.
	out = post(map[string]any{"id": "unmatched-model"})
	if string(out["injected"]) != "false" || string(out["messages"]) != "[]" {
		t.Errorf("empty-message preview injected=%s messages=%s, want false and []", out["injected"], out["messages"])
	}
}
