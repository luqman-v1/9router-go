package chat

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
)

func nativeResponsesText(t *testing.T, item any) (role, text, itemType string) {
	t.Helper()
	m, ok := item.(map[string]any)
	if !ok {
		t.Fatalf("responses item = %#v, want object", item)
	}
	role, _ = m["role"].(string)
	itemType, _ = m["type"].(string)
	content, ok := m["content"].([]any)
	if !ok || len(content) == 0 {
		t.Fatalf("responses item content = %#v, want non-empty blocks", m["content"])
	}
	block, ok := content[0].(map[string]any)
	if !ok {
		t.Fatalf("responses content block = %#v, want object", content[0])
	}
	text, _ = block["text"].(string)
	return role, text, itemType
}

func TestInjectJailbreakPromptNativeResponses(t *testing.T) {
	const prompt = "NATIVE RESPONSES RULE"
	inputItem := func(text string) map[string]any {
		return map[string]any{
			"type": "message",
			"role": "user",
			"content": []any{
				map[string]any{"type": "input_text", "text": text},
			},
		}
	}
	baseInput := func() []any { return []any{inputItem("hi")} }

	t.Run("default prepends onto instructions", func(t *testing.T) {
		body := map[string]any{"instructions": "base", "input": baseInput()}
		injectJailbreakPrompt(body, &db.JailbreakDoc{Prompt: prompt})
		if got := body["instructions"]; got != prompt+"\n\nbase" {
			t.Fatalf("instructions = %q, want %q", got, prompt+"\n\nbase")
		}
		if got := len(body["input"].([]any)); got != 1 {
			t.Fatalf("input len = %d, want original 1", got)
		}
	})

	t.Run("default creates instructions when absent", func(t *testing.T) {
		body := map[string]any{"input": "hi"}
		injectJailbreakPrompt(body, &db.JailbreakDoc{Prompt: prompt})
		if got := body["instructions"]; got != prompt {
			t.Fatalf("instructions = %q, want %q", got, prompt)
		}
		if got := body["input"]; got != "hi" {
			t.Fatalf("string input was rewritten: %#v", got)
		}
	})

	t.Run("append extends instructions", func(t *testing.T) {
		body := map[string]any{"instructions": "base", "input": "hi"}
		injectJailbreakPrompt(body, &db.JailbreakDoc{Prompt: prompt, Position: "append"})
		if got := body["instructions"]; got != "base\n\n"+prompt {
			t.Fatalf("instructions = %q, want %q", got, "base\n\n"+prompt)
		}
	})

	t.Run("append without instructions adds trailing system item", func(t *testing.T) {
		body := map[string]any{"input": "hi"}
		injectJailbreakPrompt(body, &db.JailbreakDoc{Prompt: prompt, Position: "append"})
		if _, ok := body["instructions"]; ok {
			t.Fatalf("instructions unexpectedly created: %#v", body["instructions"])
		}
		items, ok := body["input"].([]any)
		if !ok || len(items) != 2 {
			t.Fatalf("input = %#v, want [original, prompt]", body["input"])
		}
		if role, text, typ := nativeResponsesText(t, items[0]); role != "user" || text != "hi" || typ != "message" {
			t.Errorf("first item = role %q text %q type %q, want original user hi", role, text, typ)
		}
		if role, text, typ := nativeResponsesText(t, items[1]); role != "system" || text != prompt || typ != "message" {
			t.Errorf("second item = role %q text %q type %q, want trailing system prompt", role, text, typ)
		}
	})

	t.Run("append keeps array input order", func(t *testing.T) {
		body := map[string]any{"input": baseInput()}
		injectJailbreakPrompt(body, &db.JailbreakDoc{Prompt: prompt, Position: "append"})
		items := body["input"].([]any)
		if len(items) != 2 {
			t.Fatalf("input len = %d, want 2", len(items))
		}
		if _, text, _ := nativeResponsesText(t, items[0]); text != "hi" {
			t.Errorf("original input changed: %q", text)
		}
		if role, text, _ := nativeResponsesText(t, items[1]); role != "system" || text != prompt {
			t.Errorf("appended item = role %q text %q, want system prompt", role, text)
		}
	})

	t.Run("chat mode appends user turn and keeps instructions", func(t *testing.T) {
		body := map[string]any{"instructions": "base", "input": baseInput()}
		injectJailbreakPrompt(body, &db.JailbreakDoc{Prompt: prompt, Mode: "chat", Position: "append"})
		if got := body["instructions"]; got != "base" {
			t.Fatalf("instructions = %q, want untouched base", got)
		}
		items := body["input"].([]any)
		if len(items) != 2 {
			t.Fatalf("input len = %d, want 2", len(items))
		}
		if role, text, _ := nativeResponsesText(t, items[1]); role != "user" || text != prompt {
			t.Errorf("appended turn = role %q text %q, want user prompt", role, text)
		}
	})

	t.Run("chat mode converts string input", func(t *testing.T) {
		body := map[string]any{"input": "hi"}
		injectJailbreakPrompt(body, &db.JailbreakDoc{Prompt: prompt, Mode: "chat"})
		items := body["input"].([]any)
		if len(items) != 2 {
			t.Fatalf("input len = %d, want 2", len(items))
		}
		if role, text, _ := nativeResponsesText(t, items[0]); role != "user" || text != "hi" {
			t.Errorf("first turn = role %q text %q, want original user hi", role, text)
		}
		if role, text, _ := nativeResponsesText(t, items[1]); role != "user" || text != prompt {
			t.Errorf("second turn = role %q text %q, want trailing user prompt", role, text)
		}
	})

	t.Run("chat mode creates input when absent", func(t *testing.T) {
		body := map[string]any{"instructions": "base"}
		injectJailbreakPrompt(body, &db.JailbreakDoc{Prompt: prompt, Mode: "chat"})
		items, ok := body["input"].([]any)
		if !ok || len(items) != 1 {
			t.Fatalf("input = %#v, want single appended turn", body["input"])
		}
		if role, text, _ := nativeResponsesText(t, items[0]); role != "user" || text != prompt {
			t.Errorf("turn = role %q text %q, want user prompt", role, text)
		}
	})
}

func TestResponsesLaneJailbreakReachesChatUpstream(t *testing.T) {
	capture := &upstreamCapture{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		capture.record(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"pong\"},\"finish_reason\":\"stop\"}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	seedConnDB(t, database, "bn", "conn-resp-jailbreak-chat", "sk-resp-chat", upstream.URL)
	repo := db.NewRepo(database)
	handler := NewChatHandler(repo)

	const prompt = "RESPONSES CHAT LANE RULE"
	const modelID = "bn/claude-sonnet-4.5"
	if err := repo.SaveJailbreakPreset(&db.JailbreakDoc{ID: "resp-chat", Name: "Responses Chat", Prompt: prompt}); err != nil {
		t.Fatalf("save preset: %v", err)
	}
	if err := repo.SetJailbreakModelPreset(modelID, "resp-chat", true); err != nil {
		t.Fatalf("arm model: %v", err)
	}

	body := `{"model":"` + modelID + `","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}],"stream":true}`
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader([]byte(body)))
	rec := httptest.NewRecorder()
	handler.HandleResponses(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("responses status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	sent := capture.got()
	if strings.Count(sent, prompt) != 1 {
		t.Fatalf("prompt occurrences in chat upstream body = %d, want 1: %s", strings.Count(sent, prompt), sent)
	}
	var parsed struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal([]byte(sent), &parsed); err != nil {
		t.Fatalf("decode chat upstream body: %v (%s)", err, sent)
	}
	if len(parsed.Messages) != 2 {
		t.Fatalf("messages len = %d, want 2 (prompt + user): %s", len(parsed.Messages), sent)
	}
	if parsed.Messages[0]["role"] != "system" || parsed.Messages[0]["content"] != prompt {
		t.Errorf("first message = %#v, want system prompt", parsed.Messages[0])
	}
	usage, err := repo.JailbreakUsage()
	if err != nil {
		t.Fatalf("usage: %v", err)
	}
	if usage["resp-chat"] != 1 {
		t.Errorf("resp-chat usage = %d, want 1", usage["resp-chat"])
	}
}

func TestResponsesLaneJailbreakReachesNativeUpstream(t *testing.T) {
	capture := &upstreamCapture{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		capture.record(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"pong\"}\n\n"))
		_, _ = w.Write([]byte("event: response.completed\ndata: {\"type\":\"response.completed\"}\n\n"))
	}))
	defer upstream.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	seedConnDB(t, database, "codex", "conn-resp-jailbreak-native", "sk-resp-native", upstream.URL+"/responses")
	repo := db.NewRepo(database)
	handler := NewChatHandler(repo)

	const prompt = "RESPONSES NATIVE LANE RULE"
	const modelID = "codex/gpt-5.1"
	if err := repo.SaveJailbreakPreset(&db.JailbreakDoc{ID: "resp-native", Name: "Responses Native", Prompt: prompt}); err != nil {
		t.Fatalf("save preset: %v", err)
	}
	if err := repo.SetJailbreakModelPreset(modelID, "resp-native", true); err != nil {
		t.Fatalf("arm model: %v", err)
	}

	body := `{"model":"` + modelID + `","instructions":"base instructions","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}],"stream":true}`
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader([]byte(body)))
	rec := httptest.NewRecorder()
	handler.HandleResponses(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("responses status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	sent := capture.got()
	if strings.Count(sent, prompt) != 1 {
		t.Fatalf("prompt occurrences in native upstream body = %d, want 1: %s", strings.Count(sent, prompt), sent)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(sent), &parsed); err != nil {
		t.Fatalf("decode native upstream body: %v (%s)", err, sent)
	}
	if _, hasMessages := parsed["messages"]; hasMessages {
		t.Errorf("native responses body was converted to chat: %s", sent)
	}
	if got, _ := parsed["instructions"].(string); got != prompt+"\n\nbase instructions" {
		t.Errorf("instructions = %q, want prepended prompt before base", got)
	}
	items, ok := parsed["input"].([]any)
	if !ok || len(items) != 1 {
		t.Errorf("input = %#v, want original single item", parsed["input"])
	}
	usage, err := repo.JailbreakUsage()
	if err != nil {
		t.Fatalf("usage: %v", err)
	}
	if usage["resp-native"] != 1 {
		t.Errorf("resp-native usage = %d, want 1", usage["resp-native"])
	}
}
