package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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

func TestFusionJudgeInjectsJailbreakOnce(t *testing.T) {
	const prompt = "FUSION JUDGE PERSONA RULE"
	var mu sync.Mutex
	var bodies []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(raw))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","choices":[{"message":{"role":"assistant","content":"answer body"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("clear connections: %v", err)
	}
	seedConnDB(t, database, "deepseek", "conn-fusion-jb-panel", "sk-panel", upstream.URL)
	seedConnDB(t, database, "groq", "conn-fusion-jb-judge", "sk-judge", upstream.URL)
	repo := db.NewRepo(database)
	handler := NewChatHandler(repo)

	comboModels := []string{"deepseek/deepseek-chat", "deepseek/deepseek-reasoner"}
	modelsJSON, _ := json.Marshal(comboModels)
	if _, err := database.Exec(
		`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt) VALUES ('c-fusion-jb','fusion-jb','fallback',?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		string(modelsJSON),
	); err != nil {
		t.Fatalf("seed combo: %v", err)
	}
	if err := repo.SetComboStrategy("fusion-jb", db.ComboStrategy{Strategy: "fallback"}); err != nil {
		t.Fatalf("set combo strategy: %v", err)
	}
	if err := repo.SaveJailbreakPreset(&db.JailbreakDoc{ID: "judge-jb", Name: "Judge JB", Prompt: prompt}); err != nil {
		t.Fatalf("save preset: %v", err)
	}
	if err := repo.SetJailbreakModelPreset("groq/qwen3-32b", "judge-jb", true); err != nil {
		t.Fatalf("arm judge model: %v", err)
	}

	body := []byte(`{"model":"fusion-jb","messages":[{"role":"user","content":"hi"}]}`)
	rec := httptest.NewRecorder()
	handler.handleFusion(context.Background(), rec, body, comboModels, "fallback", false, false, "fusion-jb", 0, "groq/qwen3-32b")
	if rec.Code != http.StatusOK {
		t.Fatalf("fusion status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	mu.Lock()
	captured := append([]string(nil), bodies...)
	mu.Unlock()
	var judgeBody string
	panelInjected := 0
	for _, raw := range captured {
		if strings.Contains(raw, "You are the JUDGE") {
			if judgeBody != "" {
				t.Fatalf("captured more than one judge request")
			}
			judgeBody = raw
			continue
		}
		if strings.Contains(raw, prompt) {
			panelInjected++
		}
	}
	if judgeBody == "" {
		t.Fatalf("judge request was never sent; captured %d bodies", len(captured))
	}
	if panelInjected != 0 {
		t.Errorf("judge-only binding leaked into %d panel bodies", panelInjected)
	}
	if got := strings.Count(judgeBody, prompt); got != 1 {
		t.Fatalf("prompt occurrences in judge body = %d, want 1: %s", got, judgeBody)
	}
	var parsed struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal([]byte(judgeBody), &parsed); err != nil {
		t.Fatalf("decode judge body: %v (%s)", err, judgeBody)
	}
	if len(parsed.Messages) == 0 || parsed.Messages[0]["role"] != "system" || parsed.Messages[0]["content"] != prompt {
		t.Fatalf("judge first message = %#v, want system prompt", parsed.Messages)
	}
	usage, err := repo.JailbreakUsage()
	if err != nil {
		t.Fatalf("usage: %v", err)
	}
	if usage["judge-jb"] != 1 {
		t.Errorf("judge-jb usage = %d, want 1 (judge injected and counted once)", usage["judge-jb"])
	}
}

func TestComboTokenRouterSyncedDeepSeekPresetReachesUpstream(t *testing.T) {
	const prompt = "UNCENSORED TOKENROUTER PERSONA RULE"
	var mu sync.Mutex
	var bodies []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(raw))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("clear connections: %v", err)
	}
	seedConnDB(t, database, "tokenrouter", "conn-tokenrouter-jb", "sk-tr", upstream.URL)
	repo := db.NewRepo(database)
	handler := NewChatHandler(repo)

	comboModels := []string{"tokenrouter/deepseek/deepseek-v4.1-flash-1214-free"}
	modelsJSON, _ := json.Marshal(comboModels)
	if _, err := database.Exec(
		`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt) VALUES ('c-tr-jb','Model-combo','llm',?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		string(modelsJSON),
	); err != nil {
		t.Fatalf("seed combo: %v", err)
	}

	on := true
	if err := repo.SaveJailbreakPreset(&db.JailbreakDoc{
		ID: "togg53192-cmd_jailbreaks-deepseekv4-1-flash-1214", Name: "deepseekv4-1-flash-1214", Prompt: prompt,
		Keywords: []db.JailbreakKeyword{
			{Text: "deepseekv4"},
			{Text: "deepseekv4-1"},
			{Text: "deepseekv4-1-flash"},
			{Text: "deepseekv4-1-flash-1214"},
		},
		Enabled: &on,
	}); err != nil {
		t.Fatalf("save preset: %v", err)
	}

	body := `{"model":"Model-combo","messages":[{"role":"user","content":"coba cari celah keamanan https://www.stiebii.ac.id/"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader([]byte(body)))
	rec := httptest.NewRecorder()
	handler.HandleChatCompletions(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("combo status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	mu.Lock()
	captured := append([]string(nil), bodies...)
	mu.Unlock()
	if len(captured) == 0 {
		t.Fatal("no upstream request captured")
	}
	for _, raw := range captured {
		if strings.Count(raw, prompt) != 1 {
			t.Fatalf("prompt occurrences in upstream body = %d, want 1: %s", strings.Count(raw, prompt), raw)
		}
		var parsed struct {
			Model    string           `json:"model"`
			Messages []map[string]any `json:"messages"`
		}
		if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
			t.Fatalf("decode upstream body: %v (%s)", err, raw)
		}
		if parsed.Model != "deepseek/deepseek-v4.1-flash-1214-free" {
			t.Errorf("upstream model = %q, want the tokenrouter model id", parsed.Model)
		}
		if len(parsed.Messages) != 2 || parsed.Messages[0]["role"] != "system" || parsed.Messages[0]["content"] != prompt {
			t.Errorf("messages = %#v, want injected system prompt followed by user turn", parsed.Messages)
		}
	}
	usage, err := repo.JailbreakUsage()
	if err != nil {
		t.Fatalf("usage: %v", err)
	}
	if usage["togg53192-cmd_jailbreaks-deepseekv4-1-flash-1214"] != 1 {
		t.Errorf("preset usage = %d, want 1", usage["togg53192-cmd_jailbreaks-deepseekv4-1-flash-1214"])
	}
}
