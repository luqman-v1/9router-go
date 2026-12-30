//go:build integration

package integration

import (
	"context"
	"net/http"
	"testing"
)

// An account whose plan lacks the model answers 400 model_not_found. The client
// must still get its turn from the account that holds the model, and the next
// turn must not redial the one that refused.
func TestCodexUnentitledAccountFailsOver(t *testing.T) {
	for _, path := range []string{"/v1/chat/completions", "/v1/messages"} {
		t.Run(path, func(t *testing.T) {
			env := newEnv(t)
			free := env.NewUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"The 'gpt-6.3-astra' model is not supported when using Codex with a ChatGPT account.","code":"model_not_found"}}`))
			})
			team := env.NewUpstream(t, codexTierUpstream)
			for i, c := range []struct{ id, data string }{
				{"conn-free", `{"apiKey":"sk-free","baseUrl":"` + free.URL + `/responses"}`},
				{"conn-team", `{"apiKey":"sk-team","baseUrl":"` + team.URL + `/responses","providerSpecificData":{"enabledModels":["gpt-6.3-astra"]}}`},
			} {
				priority := i + 1
				if err := env.Repo.CreateProviderConnectionFull(context.Background(), c.id, "codex", "apikey", c.id, &priority, c.data); err != nil {
					t.Fatalf("create %s: %v", c.id, err)
				}
			}
			for i := range 2 {
				res := env.Post(t, path, map[string]any{
					"model":      "cx/gpt-6.3-astra(fast)",
					"stream":     true,
					"max_tokens": 64,
					"messages":   []map[string]any{{"role": "user", "content": "ping"}},
				})
				if res.Status != http.StatusOK {
					t.Fatalf("turn %d: status = %d, body = %s", i+1, res.Status, truncate(res.Body))
				}
			}
			if got := free.Count(); got != 1 {
				t.Errorf("unentitled account dialled %d times, want 1", got)
			}
			if got := team.Count(); got != 2 {
				t.Errorf("entitled account served %d turns, want 2", got)
			}
		})
	}
}
