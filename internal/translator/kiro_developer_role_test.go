package translator

import (
	json "encoding/json/v2"
	"strings"
	"testing"
)

func TestOpenAIToKiro_DeveloperBecomesInstructionsInUserTurn(t *testing.T) {
	t.Run("developer_plus_user", func(t *testing.T) {
		body := []byte(`{"messages":[{"role":"developer","content":"Always reply in JSON."},{"role":"user","content":"hello"}]}`)
		out, err := OpenAIToKiro(body, KiroTranslateOptions{Model: "claude-sonnet-4.5"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		var m map[string]any
		if err := json.Unmarshal(out, &m); err != nil {
			t.Fatalf("unmarshal kiro envelope: %v", err)
		}
		cs := m["conversationState"].(map[string]any)
		if hist, _ := cs["history"].([]any); len(hist) != 0 {
			t.Fatalf("expected developer+user to merge with empty history, got %d history turns", len(hist))
		}
		uim := cs["currentMessage"].(map[string]any)["userInputMessage"].(map[string]any)
		content, _ := uim["content"].(string)
		if !strings.Contains(content, "<instructions>\nAlways reply in JSON.\n</instructions>") {
			t.Fatalf("developer message missing from current user turn: %q", content)
		}
		if !strings.Contains(content, "hello") {
			t.Fatalf("user text missing from current user turn: %q", content)
		}
	})

	t.Run("developer_only", func(t *testing.T) {
		body := []byte(`{"messages":[{"role":"developer","content":"Only developer guidance."}]}`)
		out, err := OpenAIToKiro(body, KiroTranslateOptions{Model: "claude-sonnet-4.5"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		var m map[string]any
		if err := json.Unmarshal(out, &m); err != nil {
			t.Fatalf("unmarshal kiro envelope: %v", err)
		}
		cs := m["conversationState"].(map[string]any)
		uim := cs["currentMessage"].(map[string]any)["userInputMessage"].(map[string]any)
		content, _ := uim["content"].(string)
		if !strings.Contains(content, "<instructions>\nOnly developer guidance.\n</instructions>") {
			t.Fatalf("developer-only message dropped: %q", content)
		}
	})

	t.Run("multi_turn_with_developer", func(t *testing.T) {
		body := []byte(`{"messages":[
			{"role":"developer","content":"Keep concise."},
			{"role":"user","content":"first"},
			{"role":"assistant","content":"ans1"},
			{"role":"user","content":"second"}
		]}`)
		out, err := OpenAIToKiro(body, KiroTranslateOptions{Model: "claude-sonnet-4.5"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		var m map[string]any
		if err := json.Unmarshal(out, &m); err != nil {
			t.Fatalf("unmarshal kiro envelope: %v", err)
		}
		cs := m["conversationState"].(map[string]any)
		hist, _ := cs["history"].([]any)
		if len(hist) != 2 {
			t.Fatalf("len(history) = %d, want 2: %s", len(hist), string(out))
		}
		firstUser := hist[0].(map[string]any)["userInputMessage"].(map[string]any)["content"].(string)
		if !strings.Contains(firstUser, "<instructions>\nKeep concise.\n</instructions>") || !strings.Contains(firstUser, "first") {
			t.Fatalf("first history turn = %q, want developer instructions and first", firstUser)
		}
		if _, ok := hist[1].(map[string]any)["assistantResponseMessage"]; !ok {
			t.Fatalf("second history turn must be assistantResponseMessage: %+v", hist[1])
		}
		cur := cs["currentMessage"].(map[string]any)["userInputMessage"].(map[string]any)["content"].(string)
		if !strings.Contains(cur, "second") {
			t.Fatalf("current turn = %q, want second", cur)
		}
	})
}
