package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	json "9router/proxy/internal/fastjson"

	"9router/proxy/internal/db"
)

// newPromptTemplatesHandler builds a handler over a database that carries the
// prompt_templates table (issue #2706).
func newPromptTemplatesHandler(t *testing.T) (*ChatHandler, *db.Repo) {
	t.Helper()
	database, cleanup := setupChatTestDB(t)
	t.Cleanup(cleanup)
	if err := db.EnsurePromptTemplateTables(database); err != nil {
		t.Fatalf("EnsurePromptTemplateTables: %v", err)
	}
	repo := db.NewRepo(database)
	return NewChatHandler(repo, nil), repo
}

func mustSaveTemplate(t *testing.T, repo *db.Repo, slug, content string) {
	t.Helper()
	if _, err := repo.SavePromptTemplate(context.Background(), slug, content, nil, nil); err != nil {
		t.Fatalf("save template %s: %v", slug, err)
	}
}

func chatBody(model, content string, extra string) string {
	var b strings.Builder
	b.WriteString(`{"model":"` + model + `","stream":false,"messages":[{"role":"user","content":"` + content + `"}]`)
	if extra != "" {
		b.WriteString("," + extra)
	}
	b.WriteString("}")
	return b.String()
}

func decodeError(t *testing.T, body string) (code, message string) {
	t.Helper()
	var resp struct {
		Error struct {
			Code    any    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("decode error response %q: %v", body, err)
	}
	switch v := resp.Error.Code.(type) {
	case string:
		return v, resp.Error.Message
	case float64:
		return "400", resp.Error.Message
	}
	return "", resp.Error.Message
}

// TestExpandChatTemplatesFlagOffLeavesBodyUntouched pins the default-OFF
// contract: with the flag off, a template:// message passes through exactly as
// it arrived and template_params rides along as an unknown field.
func TestExpandChatTemplatesFlagOffLeavesBodyUntouched(t *testing.T) {
	h, _ := newPromptTemplatesHandler(t)
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"template://greeting"}],"template_params":{"name":"Ada"}}`)
	out, ok, errMsg := h.expandChatTemplates(body)
	if !ok || errMsg != "" {
		t.Fatalf("flag-off expansion = (%v,%q), want a no-op", ok, errMsg)
	}
	if string(out) != string(body) {
		t.Fatalf("flag-off body changed:\n got %s\nwant %s", out, body)
	}
}

// TestExpandChatTemplatesEnvWinsOverSettings pins the env override: the env
// variable decides when it is set — truthy enables, falsy disables — and the
// settings flag only decides when the env is unset.
func TestExpandChatTemplatesEnvWinsOverSettings(t *testing.T) {
	h, repo := newPromptTemplatesHandler(t)
	mustSaveTemplate(t, repo, "greeting", "Hello {{name}}!")
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"template://greeting"}],"template_params":{"name":"Ada"}}`)

	// Settings on, env unset → expanded.
	if err := repo.UpdateSettingsRaw(map[string]any{"promptTemplatesEnabled": true}); err != nil {
		t.Fatalf("settings: %v", err)
	}
	out, ok, errMsg := h.expandChatTemplates(body)
	if !ok || errMsg != "" {
		t.Fatalf("settings-on expansion = (%v,%q), want ok", ok, errMsg)
	}
	if !strings.Contains(string(out), "Hello Ada!") {
		t.Fatalf("settings-on body = %s, want expanded content", out)
	}

	// Env falsy wins over settings-on → disabled.
	t.Setenv("9ROUTER_PROMPT_TEMPLATES", "0")
	out, ok, errMsg = h.expandChatTemplates(body)
	if !ok || errMsg != "" || string(out) != string(body) {
		t.Fatalf("env-falsy = (%v,%q,%s), want untouched", ok, errMsg, out)
	}

	// Env truthy wins over settings-off → enabled.
	if err := repo.UpdateSettingsRaw(map[string]any{"promptTemplatesEnabled": false}); err != nil {
		t.Fatalf("settings: %v", err)
	}
	t.Setenv("9ROUTER_PROMPT_TEMPLATES", "1")
	out, ok, errMsg = h.expandChatTemplates(body)
	if !ok || errMsg != "" || !strings.Contains(string(out), "Hello Ada!") {
		t.Fatalf("env-truthy = (%v,%q,%s), want expanded", ok, errMsg, out)
	}
}

// TestExpandChatTemplatesUnknownSlug pins the unknown-slug contract: a 400
// naming the slug, never a literal template:// reaching upstream.
func TestExpandChatTemplatesUnknownSlug(t *testing.T) {
	h, _ := newPromptTemplatesHandler(t)
	t.Setenv("9ROUTER_PROMPT_TEMPLATES", "1")
	_, ok, errMsg := h.expandChatTemplates([]byte(`{"model":"m","messages":[{"role":"user","content":"template://nope"}]}`))
	if ok || errMsg != "Unknown template: nope" {
		t.Fatalf("unknown slug = (%v,%q), want 400 Unknown template: nope", ok, errMsg)
	}
}

// TestExpandChatTemplatesExpandsFullContentMatch pins the happy path: only a
// message whose ENTIRE content is template://<slug> expands, slots fill from
// template_params, and the consumed field leaves the body.
func TestExpandChatTemplatesExpandsFullContentMatch(t *testing.T) {
	h, repo := newPromptTemplatesHandler(t)
	mustSaveTemplate(t, repo, "greeting", "Hello {{name}}, {{ greeting2 }}!")
	t.Setenv("9ROUTER_PROMPT_TEMPLATES", "1")
	// The whitespace-padded slot reads the same params as the bare one; a
	// second template saved under another slug is not consulted by slots.
	mustSaveTemplate(t, repo, "other", "unused")
	body := []byte(`{"model":"m","temperature":1,"messages":[{"role":"user","content":"template://greeting"},{"role":"user","content":"plain"}],"template_params":{"name":"Ada","greeting2":"welcome"}}`)
	out, ok, errMsg := h.expandChatTemplates(body)
	if !ok || errMsg != "" {
		t.Fatalf("expansion = (%v,%q), want ok", ok, errMsg)
	}
	got := string(out)
	if !strings.Contains(got, `"content":"Hello Ada, welcome!"`) {
		t.Fatalf("expanded body = %s, want filled slots", got)
	}
	if !strings.Contains(got, `"content":"plain"`) {
		t.Fatalf("expanded body = %s, want the plain message kept", got)
	}
	if strings.Contains(got, "template_params") {
		t.Fatalf("expanded body = %s, want template_params consumed", got)
	}
	if !strings.Contains(got, `"temperature":1`) {
		t.Fatalf("expanded body = %s, want untouched sibling fields kept", got)
	}
}

// TestExpandChatTemplatesLeavesPartialMatches pins the whole-content rule: a
// message that merely mentions template:// inside longer text is left alone.
func TestExpandChatTemplatesLeavesPartialMatches(t *testing.T) {
	h, _ := newPromptTemplatesHandler(t)
	t.Setenv("9ROUTER_PROMPT_TEMPLATES", "1")
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"see template://greeting for details"}]}`)
	out, ok, errMsg := h.expandChatTemplates(body)
	if !ok || errMsg != "" {
		t.Fatalf("partial match = (%v,%q), want ok", ok, errMsg)
	}
	if string(out) != string(body) {
		t.Fatalf("partial match body changed:\n got %s\nwant %s", out, body)
	}
}

// TestExpandChatTemplatesMissingParamIs400 pins the missing-slot contract: a
// slot with no provided value is an error, never a literal {{var}} upstream.
func TestExpandChatTemplatesMissingParamIs400(t *testing.T) {
	h, repo := newPromptTemplatesHandler(t)
	mustSaveTemplate(t, repo, "greeting", "Hello {{name}} from {{city}}")
	t.Setenv("9ROUTER_PROMPT_TEMPLATES", "1")
	_, ok, errMsg := h.expandChatTemplates([]byte(`{"model":"m","messages":[{"role":"user","content":"template://greeting"}],"template_params":{"name":"Ada"}}`))
	if ok || errMsg != "Missing template parameters: city" {
		t.Fatalf("missing param = (%v,%q), want Missing template parameters: city", ok, errMsg)
	}
	// Several missing slots list in sorted order.
	_, ok, errMsg = h.expandChatTemplates([]byte(`{"model":"m","messages":[{"role":"user","content":"template://greeting"}]}`))
	if ok || errMsg != "Missing template parameters: city, name" {
		t.Fatalf("missing params = (%v,%q), want sorted list", ok, errMsg)
	}
}

// TestExpandChatTemplatesSinglePass pins the injection rule: inserted values
// are data in one pass and are never re-scanned for slots.
func TestExpandChatTemplatesSinglePass(t *testing.T) {
	h, repo := newPromptTemplatesHandler(t)
	mustSaveTemplate(t, repo, "t", "Value: {{a}}")
	t.Setenv("9ROUTER_PROMPT_TEMPLATES", "1")
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"template://t"}],"template_params":{"a":"{{b}}","b":"gotcha"}}`)
	out, ok, errMsg := h.expandChatTemplates(body)
	if !ok || errMsg != "" {
		t.Fatalf("single pass = (%v,%q), want ok", ok, errMsg)
	}
	if !strings.Contains(string(out), "Value: {{b}}") || strings.Contains(string(out), "gotcha") {
		t.Fatalf("single pass body = %s, want the inserted value left as data", out)
	}
}

// TestExpandChatTemplatesParamsValidation pins the template_params shape
// contract: a non-object and a non-string value are 400s naming the key.
func TestExpandChatTemplatesParamsValidation(t *testing.T) {
	h, repo := newPromptTemplatesHandler(t)
	mustSaveTemplate(t, repo, "greeting", "Hello {{name}}")
	t.Setenv("9ROUTER_PROMPT_TEMPLATES", "1")
	cases := []struct {
		name   string
		params string
		want   string
	}{
		{"non-object", `"template_params":"x"`, "template_params: Expected an object of string values"},
		{"array", `"template_params":["x"]`, "template_params: Expected an object of string values"},
		{"null", `"template_params":null`, "template_params: Expected an object of string values"},
		{"number value", `"template_params":{"name":5}`, "template_params.name: Expected a string"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"model":"m","messages":[{"role":"user","content":"template://greeting"}],` + tc.params + `}`)
			_, ok, errMsg := h.expandChatTemplates(body)
			if ok || errMsg != tc.want {
				t.Fatalf("params validation = (%v,%q), want %q", ok, errMsg, tc.want)
			}
		})
	}
}

// TestExpandChatTemplatesNonStringContentUntouched pins the content-shape rule:
// a block-array message that mentions template:// in one of its text blocks is
// never expanded — only whole string content matches.
func TestExpandChatTemplatesNonStringContentUntouched(t *testing.T) {
	h, _ := newPromptTemplatesHandler(t)
	t.Setenv("9ROUTER_PROMPT_TEMPLATES", "1")
	body := []byte(`{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"template://greeting"}]}]}`)
	out, ok, errMsg := h.expandChatTemplates(body)
	if !ok || errMsg != "" {
		t.Fatalf("block content = (%v,%q), want ok", ok, errMsg)
	}
	if !strings.Contains(string(out), "template://greeting") {
		t.Fatalf("block content body = %s, want untouched", out)
	}
}

// TestHandleChatCompletionsUnknownTemplateRejected drives the wire-in through
// the OpenAI entry point: with the flag on, a template:// message naming an
// unknown slug answers 400 invalid_template before model resolution runs.
func TestHandleChatCompletionsUnknownTemplateRejected(t *testing.T) {
	h, _ := newPromptTemplatesHandler(t)
	t.Setenv("9ROUTER_PROMPT_TEMPLATES", "1")
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(chatBody("m1", "template://nope", "")))
	rec := httptest.NewRecorder()
	h.HandleChatCompletions(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body %s, want 400", rec.Code, rec.Body.String())
	}
	code, message := decodeError(t, rec.Body.String())
	if code != "invalid_template" || message != "Unknown template: nope" {
		t.Fatalf("error = (%q,%q), want (invalid_template, Unknown template: nope)", code, message)
	}
}

// TestHandleMessagesUnknownTemplateRejected is the same wire-in on the Claude
// lane: the expansion runs before translation, so a template:// string content
// is refused with the same envelope.
func TestHandleMessagesUnknownTemplateRejected(t *testing.T) {
	h, _ := newPromptTemplatesHandler(t)
	t.Setenv("9ROUTER_PROMPT_TEMPLATES", "1")
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(chatBody("m1", "template://nope", "")))
	rec := httptest.NewRecorder()
	h.HandleMessages(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body %s, want 400", rec.Code, rec.Body.String())
	}
	code, message := decodeError(t, rec.Body.String())
	if code != "invalid_template" || message != "Unknown template: nope" {
		t.Fatalf("error = (%q,%q), want (invalid_template, Unknown template: nope)", code, message)
	}
}

// TestHandleChatCompletionsFlagOffPassthrough pins the OFF default on the
// entry point: with the flag off, the same request is NOT refused as a
// template error. What answers instead belongs to resolution/dispatch (the
// fixture's capacity adapter forwards any model name), so only the envelope
// code is asserted.
func TestHandleChatCompletionsFlagOffPassthrough(t *testing.T) {
	h, _ := newPromptTemplatesHandler(t)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(chatBody("no-such-model-xyz", "template://nope", "")))
	rec := httptest.NewRecorder()
	h.HandleChatCompletions(rec, req)
	code, message := decodeError(t, rec.Body.String())
	if code == "invalid_template" || message == "Unknown template: nope" {
		t.Fatalf("flag-off request answered a template error (code %q, message %q); the expansion must stay off", code, message)
	}
}
