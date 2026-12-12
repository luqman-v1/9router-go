//go:build integration

package integration

import (
	json "encoding/json/v2"
	"net/http"
	"testing"
)

// A combo whose first member's provider is switched off must hand the next
// Claude member a body in Anthropic format (messages), whatever dialect the
// client spoke.
func TestComboDisabledMemberFallbackKeepsClaudeMessages(t *testing.T) {
	bodies := map[string]struct {
		path string
		body map[string]any
	}{
		"chat":      {"/v1/chat/completions", ChatBody("mix", false)},
		"messages":  {"/v1/messages", claudeMessagesBody("mix", false)},
		"responses": {"/v1/responses", map[string]any{"model": "mix", "input": "Summarize the Go memory model."}},
	}
	for name, tc := range bodies {
		t.Run(name, func(t *testing.T) {
			env := newEnv(t)
			codexUp := env.NewUpstream(t, chatCompletionResponder())
			claudeUp := env.NewUpstream(t, claudeMessagesResponder())
			env.AddConnection(t, "conn-codex", "codex", "Codex", codexUp, "sk-codex")
			if err := env.Repo.SetConnectionStatus("conn-codex", false); err != nil {
				t.Fatal(err)
			}
			addAnthropicConnection(t, env, "conn-claude", claudeUp)
			env.AddCombo(t, "combo-1", "mix", []string{"codex/gpt-5.1-codex", "claude/claude-sonnet-4-5"})
			res := env.Post(t, tc.path, tc.body)
			t.Logf("status=%d body=%s", res.Status, truncate(res.Body))
			if codexUp.Count() != 0 {
				t.Errorf("disabled codex was dialled %d times", codexUp.Count())
			}
			if claudeUp.Count() == 0 {
				t.Fatalf("claude never reached; status %d", res.Status)
			}
			var sent struct {
				Messages []any `json:"messages"`
			}
			if err := json.Unmarshal(claudeUp.Last(t).Body, &sent); err != nil || len(sent.Messages) == 0 {
				t.Errorf("claude upstream body lacks messages: %s", truncate(claudeUp.Last(t).Body))
			}
			if res.Status != http.StatusOK {
				t.Errorf("status = %d", res.Status)
			}
		})
	}
}
