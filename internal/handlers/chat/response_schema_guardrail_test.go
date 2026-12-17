package chat

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
)

// schemaRequestBody is a chat completion request asking for a structured
// answer: response_format json_schema with a one-property object schema.
func schemaRequestBody(model string) string {
	body, _ := json.Marshal(map[string]any{
		"model":    model,
		"messages": []any{map[string]any{"role": "user", "content": "name a city"}},
		"stream":   false,
		"response_format": map[string]any{
			"type": "json_schema",
			"json_schema": map[string]any{
				"name":   "answer",
				"strict": true,
				"schema": map[string]any{
					"type":                 "object",
					"properties":           map[string]any{"city": map[string]any{"type": "string"}},
					"required":             []string{"city"},
					"additionalProperties": false,
				},
			},
		},
	})
	return string(body)
}

// schemaCompletion renders a chat completion whose message content is the
// given string, the shape every upstream in this file answers with.
func schemaCompletion(content string) string {
	encoded, _ := json.Marshal(content)
	return fmt.Sprintf(`{"choices":[{"index":0,"message":{"role":"assistant","content":%s},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`, encoded)
}

// seedSchemaTarget seeds one openai connection behind a one-member combo and,
// when policyConfig is non-empty, a global guardrail policy carrying it. It
// returns the repo and the raw database handle for log assertions.
func seedSchemaTarget(t *testing.T, upstreamURL, policyConfig string) (*db.Repo, *sql.DB) {
	t.Helper()
	database, cleanup := setupChatTestDB(t)
	t.Cleanup(cleanup)
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("clear connections: %v", err)
	}
	if _, err := database.Exec(`DELETE FROM combos`); err != nil {
		t.Fatalf("clear combos: %v", err)
	}

	data, _ := json.Marshal(map[string]any{"apiKey": "sk-mock", "baseUrl": upstreamURL})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt)
		VALUES ('conn-schema', 'openai', 'apikey', 'schema', 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, string(data)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	models, _ := json.Marshal([]string{"openai/gpt-4o-mini"})
	if _, err := database.Exec(`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt)
		VALUES ('c-schema', 'schema-combo', 'fallback', ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, string(models)); err != nil {
		t.Fatalf("seed combo: %v", err)
	}

	repo := db.NewRepo(database)
	_ = repo.SetComboStrategy("schema-combo", db.ComboStrategy{Strategy: "fallback"})

	if policyConfig != "" {
		if _, err := database.Exec(`INSERT INTO guardrail_policies (id, tenant_id, scope, scope_id, name, enabled, config, created_at, updated_at)
			VALUES ('pol-schema', 'default', 'global', '', 'schema-guard', 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, policyConfig); err != nil {
			t.Fatalf("seed policy: %v", err)
		}
	}
	return repo, database
}

// schemaLogActions lists the actions of the outbound guardrail log rows the
// schema check wrote.
func schemaLogActions(t *testing.T, database *sql.DB) []string {
	t.Helper()
	rows, err := database.Query(`SELECT action FROM guardrail_logs WHERE detector = 'json_schema' AND direction = 'outbound'`)
	if err != nil {
		t.Fatalf("read guardrail logs: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var action string
		if err := rows.Scan(&action); err != nil {
			t.Fatalf("scan: %v", err)
		}
		out = append(out, action)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	return out
}

// runSchemaRequest sends one schema-bearing request through the real
// /chat/completions handler against an upstream that answers with the given
// message content, and returns the client's view of the answer.
func runSchemaRequest(t *testing.T, upstreamContent, policyConfig string) (*httptest.ResponseRecorder, *sql.DB) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(schemaCompletion(upstreamContent)))
	}))
	t.Cleanup(upstream.Close)

	repo, database := seedSchemaTarget(t, upstream.URL, policyConfig)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/chat/completions", strings.NewReader(schemaRequestBody("schema-combo")))
	NewChatHandler(repo).HandleChatCompletions(rec, req)
	return rec, database
}

// A request carrying response_format json_schema with no policy configured
// must still have its answer checked: the violating content passes through,
// and the verdict is a GuardrailLog row (the flag action).
func TestResponseSchemaFlagsViolatingAnswerWithoutPolicy(t *testing.T) {
	rec, database := runSchemaRequest(t, `{"city":123}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 pass-through under the default flag action: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "city") {
		t.Errorf("violating answer did not reach the client: %s", rec.Body.String())
	}
	actions := schemaLogActions(t, database)
	if len(actions) != 1 || actions[0] != "log_only" {
		t.Errorf("guardrail_logs rows = %v, want exactly one log_only verdict for the schema violation", actions)
	}
}

// A policy naming the json_schema detector with action block turns the same
// violation into the guardrail refusal the policy asked for.
func TestResponseSchemaBlocksViolatingAnswerUnderPolicy(t *testing.T) {
	rec, _ := runSchemaRequest(t, `{"city":123}`, `{"detectors":["json_schema"],"action":"block"}`)
	if rec.Code != http.StatusUnavailableForLegalReasons {
		t.Fatalf("status = %d, want 451 guardrail block: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "city") {
		t.Errorf("the violating content reached the client despite the block: %s", rec.Body.String())
	}
}

// The control: a conforming answer passes untouched under a blocking policy,
// and costs no audit row.
func TestResponseSchemaPassesConformingAnswer(t *testing.T) {
	rec, database := runSchemaRequest(t, `{"city":"Paris"}`, `{"detectors":["json_schema"],"action":"block"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 for a schema-conforming answer: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Paris") {
		t.Errorf("conforming answer did not reach the client: %s", rec.Body.String())
	}
	if actions := schemaLogActions(t, database); len(actions) != 0 {
		t.Errorf("conforming answer wrote %d guardrail rows, want none", len(actions))
	}
}

// A completion whose content is not JSON at all is the loudest way a model
// ignores the schema: the answer is a JSON-parseable response carrying a
// content no parser can read. Under a blocking policy it is refused like any
// other violation.
func TestResponseSchemaBlocksNonJSONContent(t *testing.T) {
	rec, _ := runSchemaRequest(t, "The city is Paris.", `{"detectors":["json_schema"],"action":"block"}`)
	if rec.Code != http.StatusUnavailableForLegalReasons {
		t.Fatalf("status = %d, want 451 for a non-JSON content under a block policy: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "Paris") {
		t.Errorf("the non-JSON content reached the client despite the block: %s", rec.Body.String())
	}
}
