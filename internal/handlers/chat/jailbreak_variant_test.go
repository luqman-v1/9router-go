package chat

import (
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
)

// seedVariantChatDB builds a DB whose every piece a variant request touches:
// one openai connection on a fake upstream, the generated single-member combo
// "gpt4o-artful" (backed by openai/gpt-4o) plus its variant record, an outer
// combo that uses the variant as a member, and a global jailbreak binding on
// the backing model id so the tier order has something to outrank.
func seedVariantChatDB(t *testing.T, upstream *httptest.Server) (*db.Repo, func()) {
	t.Helper()
	database, cleanup := setupChatTestDB(t)

	data, _ := json.Marshal(map[string]any{"apiKey": "sk-test", "baseUrl": upstream.URL})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt)
		VALUES ('conn-variant', 'openai', 'apikey', 'Variant Test', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, string(data)); err != nil {
		cleanup()
		t.Fatalf("seed connection: %v", err)
	}

	// The backing model carries its own preset and binding: a variant request
	// must not fall through to it.
	if _, err := database.Exec(`INSERT INTO kv (scope, key, value) VALUES ('jailbreak', 'doc:backpreset', ?)`,
		`{"prompt":"BACKING MODEL BINDING"}`); err != nil {
		cleanup()
		t.Fatalf("seed backpreset: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO kv (scope, key, value) VALUES ('jailbreak', 'model:openai/gpt-4o', ?)`,
		`{"enabled":true,"presetId":"backpreset"}`); err != nil {
		cleanup()
		t.Fatalf("seed backing binding: %v", err)
	}

	// The generated combo: one member, kind "variant".
	if _, err := database.Exec(`INSERT INTO combos (id, name, kind, models, customPrompt, createdAt, updatedAt)
		VALUES ('var1', 'gpt4o-artful', 'variant', '["openai/gpt-4o"]', '', '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`); err != nil {
		cleanup()
		t.Fatalf("seed variant combo: %v", err)
	}
	// The variant record itself.
	if _, err := database.Exec(`INSERT INTO kv (scope, key, value) VALUES ('variant', 'gpt4o-artful', ?)`,
		`{"name":"gpt4o-artful","comboId":"var1","prompt":"VARIANT PROMPT"}`); err != nil {
		cleanup()
		t.Fatalf("seed variant record: %v", err)
	}
	// An outer combo that uses the variant as a member.
	if _, err := database.Exec(`INSERT INTO combos (id, name, kind, models, customPrompt, createdAt, updatedAt)
		VALUES ('outer1', 'outer-combo', '', '["gpt4o-artful"]', '', '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`); err != nil {
		cleanup()
		t.Fatalf("seed outer combo: %v", err)
	}

	repo := db.NewRepo(database)
	return repo, cleanup
}

func postVariantChat(t *testing.T, h *ChatHandler, model string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"`+model+`","messages":[{"role":"user","content":"hello"}],"stream":false}`))
	rec := httptest.NewRecorder()
	h.HandleChatCompletions(rec, req)
	return rec
}

// Requesting the variant by name injects its prompt, and the backing model's
// own binding stays out of it: the variant tier outranks model+key.
func TestVariantNameInjectsPrompt(t *testing.T) {
	var captured string
	upstream := echoUpstream(t, &captured)
	repo, cleanup := seedVariantChatDB(t, upstream)
	defer cleanup()

	h := NewChatHandler(repo)
	rec := postVariantChat(t, h, "gpt4o-artful")
	if rec.Code != http.StatusOK {
		t.Fatalf("variant request expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	system := capturedOpenAISystemText(captured)
	if !strings.Contains(system, "VARIANT PROMPT") {
		t.Errorf("variant prompt not injected:\nsystem=%q body=%s", system, captured)
	}
	if strings.Contains(captured, "BACKING MODEL BINDING") {
		t.Errorf("backing model binding must not ride a variant request:\n%s", captured)
	}
}

// The raw model id is its own address: no variant prompt, and its own binding
// still fires.
func TestRawModelDoesNotInjectVariantPrompt(t *testing.T) {
	var captured string
	upstream := echoUpstream(t, &captured)
	repo, cleanup := seedVariantChatDB(t, upstream)
	defer cleanup()

	h := NewChatHandler(repo)
	rec := postVariantChat(t, h, "openai/gpt-4o")
	if rec.Code != http.StatusOK {
		t.Fatalf("raw model request expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(captured, "VARIANT PROMPT") {
		t.Errorf("raw model must not carry the variant prompt:\n%s", captured)
	}
	if !strings.Contains(captured, "BACKING MODEL BINDING") {
		t.Errorf("raw model kept its own binding:\n%s", captured)
	}
}

// A variant used inside another combo is a leg, not the requested name: it
// expands to its backing model and injects nothing of its own.
func TestVariantInsideComboDoesNotInject(t *testing.T) {
	var captured string
	upstream := echoUpstream(t, &captured)
	repo, cleanup := seedVariantChatDB(t, upstream)
	defer cleanup()

	h := NewChatHandler(repo)
	rec := postVariantChat(t, h, "outer-combo")
	if rec.Code != http.StatusOK {
		t.Fatalf("outer combo request expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(captured, "VARIANT PROMPT") {
		t.Errorf("variant used as a combo member must not inject:\n%s", captured)
	}
}

// The global exclude list outranks every tier, the variant included.
func TestGlobalExcludeDeniesVariant(t *testing.T) {
	var captured string
	upstream := echoUpstream(t, &captured)
	repo, cleanup := seedVariantChatDB(t, upstream)
	defer cleanup()

	if err := repo.SaveJailbreakExcludes([]db.JailbreakKeyword{{Text: "gpt4o-artful"}}); err != nil {
		t.Fatalf("SaveJailbreakExcludes: %v", err)
	}
	h := NewChatHandler(repo)
	rec := postVariantChat(t, h, "gpt4o-artful")
	if rec.Code != http.StatusOK {
		t.Fatalf("variant request expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(captured, "VARIANT PROMPT") || strings.Contains(captured, "BACKING MODEL BINDING") {
		t.Errorf("global exclude must deny a variant request:\n%s", captured)
	}
}
