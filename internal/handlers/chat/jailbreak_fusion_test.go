package chat

import (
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
