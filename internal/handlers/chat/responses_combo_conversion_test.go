package chat

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	json "encoding/json/v2"

	"9router/proxy/internal/db"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/translator"
)

func TestEnsureResponsesChatBodyConvertsForChatUpstream(t *testing.T) {
	ctx := translator.WithClientFormat(context.Background(), translator.ClientFormatResponses)
	body := []byte(`{"model":"codex/gpt-6","input":"ping","reasoning":{"effort":"low"}}`)

	outCtx, out, err := ensureResponsesChatBody(ctx, "claude", "claude-sonnet-4.5", &providers.ProviderConfig{
		BaseURL: "https://api.anthropic.com/v1/messages",
	}, body)
	if err != nil {
		t.Fatalf("ensureResponsesChatBody: %v", err)
	}
	if !strings.Contains(string(out), `"messages"`) {
		t.Fatalf("converted body has no messages: %s", out)
	}
	if strings.Contains(string(out), `"input"`) {
		t.Fatalf("converted body still carries input: %s", out)
	}
	if !translator.NeedsResponsesBridge(outCtx) {
		t.Fatal("Responses bridge was not marked for the Chat attempt")
	}
}

func TestEnsureResponsesChatBodySkipsResponsesUpstream(t *testing.T) {
	ctx := translator.WithClientFormat(context.Background(), translator.ClientFormatResponses)
	body := []byte(`{"model":"codex/gpt-6","input":"ping"}`)

	outCtx, out, err := ensureResponsesChatBody(ctx, "codex", "gpt-6", &providers.ProviderConfig{
		BaseURL: "https://api.openai.com/v1/responses",
	}, body)
	if err != nil {
		t.Fatalf("ensureResponsesChatBody: %v", err)
	}
	if string(out) != string(body) {
		t.Fatalf("Responses-native body was rewritten: %s", out)
	}
	if translator.NeedsResponsesBridge(outCtx) {
		t.Fatal("Responses-native attempt must not request a bridge")
	}
}

func TestEnsureResponsesChatBodyNoOpForNonResponsesClient(t *testing.T) {
	body := []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"ping"}]}`)

	outCtx, out, err := ensureResponsesChatBody(context.Background(), "openai", "gpt-4o", &providers.ProviderConfig{
		BaseURL: "https://api.openai.com/v1",
	}, body)
	if err != nil {
		t.Fatalf("ensureResponsesChatBody: %v", err)
	}
	if string(out) != string(body) {
		t.Fatalf("Chat client body was rewritten: %s", out)
	}
	if translator.NeedsResponsesBridge(outCtx) {
		t.Fatal("Chat client must not request a bridge")
	}
}

// TestHandleResponses_ComboConvertsForNonResponsesMemberAfterNativeFirst is the
// regression for the combo case: the first member is Responses-native, so the
// request is left in Responses shape until that member fails. The next member
// is a Chat Completions upstream and must receive a Chat body.
func TestHandleResponses_ComboConvertsForNonResponsesMemberAfterNativeFirst(t *testing.T) {
	capture := &upstreamCapture{}
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer down.Close()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		capture.record(raw)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","model":"fake","choices":[{"index":0,"message":{"role":"assistant","content":"from second"},"finish_reason":"stop"}]}`))
	}))
	defer up.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	seedConnDB(t, database, "codex", "conn-resp-native-down", "sk-codex", down.URL+"/responses")
	seedConnDB(t, database, "bn", "conn-resp-chat-up", "sk-chat", up.URL)
	models, _ := json.Marshal([]string{"codex/gpt-5.1", "bn/second"})
	if _, err := database.Exec(`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt)
		VALUES ('combo-resp-native-first', 'responses-native-combo', 'fallback', ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, models); err != nil {
		t.Fatalf("seed combo: %v", err)
	}
	handler := NewChatHandler(db.NewRepo(database))

	req := httptest.NewRequest("POST", "/v1/responses", bytes.NewReader([]byte(`{"model":"responses-native-combo","input":"hi"}`)))
	rec := httptest.NewRecorder()
	handler.HandleResponses(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	sent := capture.got()
	if !strings.Contains(sent, `"messages"`) {
		t.Errorf("chat fallback member never received a Chat Completions body: %s", sent)
	}
	if strings.Contains(sent, `"input"`) {
		t.Errorf("Responses input[] leaked to the chat fallback member: %s", sent)
	}
	out := rec.Body.String()
	if !strings.Contains(out, "from second") {
		t.Errorf("combo did not fall back to the healthy member: %s", out)
	}
	if strings.Contains(out, "chat.completion") {
		t.Errorf("combo answer left the Responses wire format: %s", out)
	}
}
