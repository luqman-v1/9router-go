package handlers

import (
	"bytes"
	"database/sql"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/chat"
)

// Chaos Mode (OmniRoute parity, issue #2681): fan one task out to the selected
// providers and report one result per provider. These tests drive the three
// /api/chaos/* endpoints through the same mount SetupDashboardRoutes uses, so
// the route table itself is under test alongside the executor.

type chaosStubUpstream struct {
	server *httptest.Server
	mu     sync.Mutex
	bodies []string
}

func newChaosStubUpstream(t *testing.T, status int, content string) *chaosStubUpstream {
	t.Helper()
	stub := &chaosStubUpstream{}
	stub.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		stub.mu.Lock()
		stub.bodies = append(stub.bodies, string(body))
		stub.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if status != http.StatusOK {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":{"message":"upstream exploded"}}`))
			return
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}]}`, content)
	}))
	t.Cleanup(stub.server.Close)
	return stub
}

func (s *chaosStubUpstream) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.bodies...)
}

func newChaosTestEnv(t *testing.T) (chi.Router, *db.Repo, *sql.DB) {
	t.Helper()
	database, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)
	repo := db.NewRepo(database)
	chatH := chat.NewChatHandler(repo)
	r := chi.NewRouter()
	h := NewChaosHandler(repo, chatH)
	// The exact three registrations SetupDashboardRoutes carries.
	r.Get("/api/chaos/config", h.HandleGetChaosConfig)
	r.Put("/api/chaos/config", h.HandlePutChaosConfig)
	r.Delete("/api/chaos/config", h.HandleDeleteChaosConfig)
	r.Post("/api/chaos/run", h.HandleChaosRun)
	return r, repo, database
}

func chaosDo(t *testing.T, r chi.Router, method, path string, payload any) *httptest.ResponseRecorder {
	t.Helper()
	var body *bytes.Reader
	if payload == nil {
		body = bytes.NewReader(nil)
	} else {
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal %s %s: %v", method, path, err)
		}
		body = bytes.NewReader(encoded)
	}
	req := httptest.NewRequest(method, path, body)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func seedChaosConnection(t *testing.T, database *sql.DB, id, provider, name, upstreamURL string, defaultModel string) {
	t.Helper()
	data := map[string]any{
		"apiKey":  "sk-chaos-test",
		"baseUrl": upstreamURL,
	}
	if defaultModel != "" {
		data["defaultModel"] = defaultModel
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("marshal connection data: %v", err)
	}
	_, err = database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		(?, ?, 'apikey', ?, 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		id, provider, name, string(encoded))
	if err != nil {
		t.Fatalf("insert connection %s: %v", id, err)
	}
}

// --- config ---

func TestChaosConfigDefaults(t *testing.T) {
	r, _, _ := newChaosTestEnv(t)
	rec := chaosDo(t, r, "GET", "/api/chaos/config", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/chaos/config = %d, body: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Config struct {
			Enabled           bool             `json:"enabled"`
			DefaultMode       string           `json:"defaultMode"`
			ProviderOverrides []map[string]any `json:"providerOverrides"`
			SystemPrompt      string           `json:"systemPrompt"`
			TimeoutMs         int              `json:"timeoutMs"`
			MaxTokens         int              `json:"maxTokens"`
		} `json:"config"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode config response: %v", err)
	}
	c := resp.Config
	if c.Enabled {
		t.Errorf("enabled = true, want default false")
	}
	if c.DefaultMode != "parallel" {
		t.Errorf("defaultMode = %q, want parallel", c.DefaultMode)
	}
	if len(c.ProviderOverrides) != 0 {
		t.Errorf("providerOverrides = %v, want empty", c.ProviderOverrides)
	}
	if c.SystemPrompt != "" {
		t.Errorf("systemPrompt = %q, want empty", c.SystemPrompt)
	}
	if c.TimeoutMs != 120000 {
		t.Errorf("timeoutMs = %d, want 120000", c.TimeoutMs)
	}
	if c.MaxTokens != 4096 {
		t.Errorf("maxTokens = %d, want 4096", c.MaxTokens)
	}
}

func TestChaosConfigPutRoundTrip(t *testing.T) {
	r, repo, _ := newChaosTestEnv(t)
	put := chaosDo(t, r, "PUT", "/api/chaos/config", map[string]any{
		"enabled":     true,
		"defaultMode": "collaborative",
		"providerOverrides": []map[string]any{
			{"providerId": "deepseek", "modelId": "deepseek/deepseek-chat", "enabled": true},
			{"providerId": "mistral"},
		},
		"systemPrompt": "compare the models",
		"timeoutMs":    600000,
		"maxTokens":    256,
	})
	if put.Code != http.StatusOK {
		t.Fatalf("PUT /api/chaos/config = %d, body: %s", put.Code, put.Body.String())
	}
	// The second override omits enabled: the zod default(true) means an absent
	// flag never disables a provider.
	rec := chaosDo(t, r, "GET", "/api/chaos/config", nil)
	var resp struct {
		Config struct {
			Enabled           bool   `json:"enabled"`
			DefaultMode       string `json:"defaultMode"`
			ProviderOverrides []struct {
				ProviderID string `json:"providerId"`
				ModelID    string `json:"modelId"`
				Enabled    bool   `json:"enabled"`
			} `json:"providerOverrides"`
			SystemPrompt string `json:"systemPrompt"`
			TimeoutMs    int    `json:"timeoutMs"`
			MaxTokens    int    `json:"maxTokens"`
		} `json:"config"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode config response: %v", err)
	}
	c := resp.Config
	if !c.Enabled || c.DefaultMode != "collaborative" || c.SystemPrompt != "compare the models" ||
		c.TimeoutMs != 600000 || c.MaxTokens != 256 {
		t.Errorf("config did not round-trip: %+v", c)
	}
	if len(c.ProviderOverrides) != 2 || c.ProviderOverrides[1].Enabled != true {
		t.Errorf("override enabled default: %+v", c.ProviderOverrides)
	}
	// Persisted in the settings kv under the OmniRoute key.
	raw, err := repo.GetSettingsRaw()
	if err != nil {
		t.Fatalf("GetSettingsRaw: %v", err)
	}
	if _, ok := raw["chaosModeConfig"]; !ok {
		t.Errorf("chaosModeConfig missing from settings kv: %v", raw)
	}
}

func TestChaosConfigPutValidatesBounds(t *testing.T) {
	r, _, _ := newChaosTestEnv(t)
	cases := []struct {
		name   string
		config map[string]any
	}{
		{"timeout below min", map[string]any{"timeoutMs": 4999}},
		{"timeout above max", map[string]any{"timeoutMs": 600001}},
		{"maxTokens below min", map[string]any{"maxTokens": 255}},
		{"maxTokens above max", map[string]any{"maxTokens": 128001}},
		{"bad mode", map[string]any{"defaultMode": "sequential"}},
		{"systemPrompt too long", map[string]any{"systemPrompt": strings.Repeat("x", 10001)}},
		{"too many overrides", map[string]any{"providerOverrides": func() []map[string]any {
			out := make([]map[string]any, 201)
			for i := range out {
				out[i] = map[string]any{"providerId": fmt.Sprintf("p%d", i)}
			}
			return out
		}()}},
		{"override without providerId", map[string]any{"providerOverrides": []map[string]any{{"modelId": "m"}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := chaosDo(t, r, "PUT", "/api/chaos/config", tc.config)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("PUT invalid config = %d, want 400, body: %s", rec.Code, rec.Body.String())
			}
		})
	}
	// A refused write must not persist anything.
	rec := chaosDo(t, r, "GET", "/api/chaos/config", nil)
	if strings.Contains(rec.Body.String(), `"enabled":true`) {
		t.Errorf("a refused PUT changed the stored config: %s", rec.Body.String())
	}
}

func TestChaosConfigDeleteResets(t *testing.T) {
	r, _, _ := newChaosTestEnv(t)
	if put := chaosDo(t, r, "PUT", "/api/chaos/config", map[string]any{"enabled": true, "timeoutMs": 30000}); put.Code != http.StatusOK {
		t.Fatalf("PUT = %d", put.Code)
	}
	if del := chaosDo(t, r, "DELETE", "/api/chaos/config", nil); del.Code != http.StatusOK {
		t.Fatalf("DELETE = %d, body: %s", del.Code, del.Body.String())
	}
	rec := chaosDo(t, r, "GET", "/api/chaos/config", nil)
	if strings.Contains(rec.Body.String(), `"timeoutMs":30000`) || strings.Contains(rec.Body.String(), `"enabled":true`) {
		t.Errorf("DELETE did not reset to defaults: %s", rec.Body.String())
	}
}

// --- run ---

func chaosRunResponse(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("run = %d, body: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode run response: %v (%s)", err, rec.Body.String())
	}
	return resp
}

func TestChaosRunNotEnabled(t *testing.T) {
	r, _, database := newChaosTestEnv(t)
	stub := newChaosStubUpstream(t, http.StatusOK, "hi")
	seedChaosConnection(t, database, "conn-a", "deepseek", "DeepSeek", stub.server.URL, "deepseek/deepseek-chat")
	rec := chaosDo(t, r, "POST", "/api/chaos/run", map[string]any{"task": "say hi"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("run with chaos disabled = %d, want 400", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Chaos Mode is not enabled") {
		t.Errorf("unexpected error body: %s", rec.Body.String())
	}
}

func TestChaosRunRequiresTask(t *testing.T) {
	r, _, database := newChaosTestEnv(t)
	stub := newChaosStubUpstream(t, http.StatusOK, "hi")
	seedChaosConnection(t, database, "conn-a", "deepseek", "DeepSeek", stub.server.URL, "deepseek/deepseek-chat")
	putConfig := chaosDo(t, r, "PUT", "/api/chaos/config", map[string]any{"enabled": true})
	if putConfig.Code != http.StatusOK {
		t.Fatalf("PUT config = %d", putConfig.Code)
	}
	rec := chaosDo(t, r, "POST", "/api/chaos/run", map[string]any{"task": ""})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty task = %d, want 400", rec.Code)
	}
	rec = chaosDo(t, r, "POST", "/api/chaos/run", map[string]any{"task": strings.Repeat("x", 100001)})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized task = %d, want 400", rec.Code)
	}
}

func TestChaosRunParallel(t *testing.T) {
	r, _, database := newChaosTestEnv(t)
	stubA := newChaosStubUpstream(t, http.StatusOK, "answer from deepseek")
	stubB := newChaosStubUpstream(t, http.StatusOK, "answer from mistral")
	seedChaosConnection(t, database, "conn-a", "deepseek", "DeepSeek", stubA.server.URL, "deepseek/deepseek-chat")
	seedChaosConnection(t, database, "conn-b", "mistral", "Mistral", stubB.server.URL, "mistral/mistral-large")
	if put := chaosDo(t, r, "PUT", "/api/chaos/config", map[string]any{"enabled": true}); put.Code != http.StatusOK {
		t.Fatalf("PUT config = %d", put.Code)
	}
	resp := chaosRunResponse(t, chaosDo(t, r, "POST", "/api/chaos/run", map[string]any{"task": "say hi"}))
	if resp["mode"] != "parallel" {
		t.Errorf("mode = %v, want parallel", resp["mode"])
	}
	if resp["task"] != "say hi" {
		t.Errorf("task = %v", resp["task"])
	}
	if n, _ := resp["totalProviders"].(float64); n != 2 {
		t.Errorf("totalProviders = %v, want 2", resp["totalProviders"])
	}
	if n, _ := resp["totalResults"].(float64); n != 2 {
		t.Errorf("totalResults = %v, want 2", resp["totalResults"])
	}
	if _, ok := resp["startedAt"].(string); !ok || resp["startedAt"] == "" {
		t.Errorf("startedAt missing: %v", resp["startedAt"])
	}
	models, _ := resp["models"].([]any)
	if len(models) != 2 {
		t.Fatalf("models = %v, want 2 entries", models)
	}
	statuses := map[string]bool{}
	for _, m := range models {
		entry, _ := m.(map[string]any)
		status, _ := entry["status"].(string)
		statuses[status] = true
		if status != "success" {
			t.Errorf("status = %v, want success (entry: %v)", status, entry)
		}
		if entry["durationMs"] == nil {
			t.Errorf("durationMs missing: %v", entry)
		}
	}
	if len(statuses) != 1 {
		t.Errorf("statuses = %v, want only success", statuses)
	}
	// Each provider's own upstream saw exactly one request, with the OmniRoute
	// dispatch shape: system+user messages, stream off, max_tokens 4096.
	for name, stub := range map[string]*chaosStubUpstream{"deepseek": stubA, "mistral": stubB} {
		reqs := stub.requests()
		if len(reqs) != 1 {
			t.Fatalf("%s upstream got %d requests, want 1", name, len(reqs))
		}
		var sent struct {
			Model     string `json:"model"`
			MaxTokens int    `json:"max_tokens"`
			Stream    bool   `json:"stream"`
			Messages  []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal([]byte(reqs[0]), &sent); err != nil {
			t.Fatalf("decode upstream request: %v", err)
		}
		if !strings.Contains(sent.Model, name) {
			t.Errorf("%s upstream got model %q", name, sent.Model)
		}
		if sent.Stream || sent.MaxTokens != 4096 {
			t.Errorf("%s upstream got stream=%v max_tokens=%d, want stream=false max_tokens=4096", name, sent.Stream, sent.MaxTokens)
		}
		if len(sent.Messages) != 2 || sent.Messages[0].Role != "system" || sent.Messages[1].Role != "user" || sent.Messages[1].Content != "say hi" {
			t.Errorf("%s upstream messages: %+v", name, sent.Messages)
		}
	}
}

func TestChaosRunCollaborativeChainsContext(t *testing.T) {
	r, _, database := newChaosTestEnv(t)
	stubA := newChaosStubUpstream(t, http.StatusOK, "first answer")
	stubB := newChaosStubUpstream(t, http.StatusOK, "second answer")
	seedChaosConnection(t, database, "conn-a", "deepseek", "DeepSeek", stubA.server.URL, "deepseek/deepseek-chat")
	seedChaosConnection(t, database, "conn-b", "mistral", "Mistral", stubB.server.URL, "mistral/mistral-large")
	if put := chaosDo(t, r, "PUT", "/api/chaos/config", map[string]any{"enabled": true}); put.Code != http.StatusOK {
		t.Fatalf("PUT config = %d", put.Code)
	}
	resp := chaosRunResponse(t, chaosDo(t, r, "POST", "/api/chaos/run", map[string]any{
		"task": "design a cache key",
		"mode": "collaborative",
	}))
	models, _ := resp["models"].([]any)
	if len(models) != 2 {
		t.Fatalf("models = %v", models)
	}
	// The second participant builds on the first answer.
	second := stubB.requests()
	if len(second) != 1 {
		t.Fatalf("mistral got %d requests", len(second))
	}
	if !strings.Contains(second[0], "Previous model's output") || !strings.Contains(second[0], "first answer") {
		t.Errorf("collaborative context did not reach the second upstream: %s", second[0])
	}
	// Collaborative runs carry a summary joining the successful answers.
	summary, _ := resp["summary"].(string)
	if !strings.Contains(summary, "first answer") || !strings.Contains(summary, "second answer") {
		t.Errorf("summary = %q, want both answers", summary)
	}
	// Parallel runs carry no summary.
	parallel := chaosRunResponse(t, chaosDo(t, r, "POST", "/api/chaos/run", map[string]any{"task": "design a cache key"}))
	if _, ok := parallel["summary"]; ok {
		t.Errorf("parallel run carried a summary: %v", parallel["summary"])
	}
}

func TestChaosRunOneProviderFailsRunContinues(t *testing.T) {
	r, _, database := newChaosTestEnv(t)
	stubBad := newChaosStubUpstream(t, http.StatusInternalServerError, "")
	stubGood := newChaosStubUpstream(t, http.StatusOK, "fine here")
	seedChaosConnection(t, database, "conn-a", "deepseek", "DeepSeek", stubBad.server.URL, "deepseek/deepseek-chat")
	seedChaosConnection(t, database, "conn-b", "mistral", "Mistral", stubGood.server.URL, "mistral/mistral-large")
	if put := chaosDo(t, r, "PUT", "/api/chaos/config", map[string]any{"enabled": true}); put.Code != http.StatusOK {
		t.Fatalf("PUT config = %d", put.Code)
	}
	resp := chaosRunResponse(t, chaosDo(t, r, "POST", "/api/chaos/run", map[string]any{"task": "say hi"}))
	models, _ := resp["models"].([]any)
	if len(models) != 2 {
		t.Fatalf("models = %v", models)
	}
	sawError, sawSuccess := false, false
	for _, m := range models {
		entry, _ := m.(map[string]any)
		switch entry["status"] {
		case "error":
			sawError = true
			errMsg, _ := entry["error"].(string)
			if !strings.HasPrefix(errMsg, "API 500:") {
				t.Errorf("error = %q, want API 500 prefix", errMsg)
			}
			if entry["content"] != nil {
				t.Errorf("error result carried content: %v", entry)
			}
		case "success":
			sawSuccess = true
		}
	}
	if !sawError || !sawSuccess {
		t.Errorf("statuses incomplete: error=%v success=%v (%v)", sawError, sawSuccess, models)
	}
}

func TestChaosRunDisabledOverrideSkipped(t *testing.T) {
	r, _, database := newChaosTestEnv(t)
	stubA := newChaosStubUpstream(t, http.StatusOK, "answer from deepseek")
	stubB := newChaosStubUpstream(t, http.StatusOK, "answer from mistral")
	seedChaosConnection(t, database, "conn-a", "deepseek", "DeepSeek", stubA.server.URL, "deepseek/deepseek-chat")
	seedChaosConnection(t, database, "conn-b", "mistral", "Mistral", stubB.server.URL, "mistral/mistral-large")
	if put := chaosDo(t, r, "PUT", "/api/chaos/config", map[string]any{
		"enabled": true,
		"providerOverrides": []map[string]any{
			{"providerId": "mistral", "enabled": false},
		},
	}); put.Code != http.StatusOK {
		t.Fatalf("PUT config = %d", put.Code)
	}
	// Explicitly requested but disabled by config: reported skipped, not run.
	resp := chaosRunResponse(t, chaosDo(t, r, "POST", "/api/chaos/run", map[string]any{
		"task":      "say hi",
		"providers": []string{"mistral"},
	}))
	models, _ := resp["models"].([]any)
	if len(models) != 1 {
		t.Fatalf("models = %v, want one skipped entry", models)
	}
	entry, _ := models[0].(map[string]any)
	if entry["status"] != "skipped" {
		t.Errorf("status = %v, want skipped", entry["status"])
	}
	if len(stubB.requests()) != 0 {
		t.Errorf("disabled provider was dispatched upstream")
	}
	// A provider filter naming nothing active is a 400.
	rec := chaosDo(t, r, "POST", "/api/chaos/run", map[string]any{"task": "say hi", "providers": []string{"nope"}})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "None of the specified providers are active") {
		t.Errorf("unknown provider filter = %d %s", rec.Code, rec.Body.String())
	}
}

func TestChaosRunOverrideModelWins(t *testing.T) {
	r, _, database := newChaosTestEnv(t)
	stubA := newChaosStubUpstream(t, http.StatusOK, "answer")
	seedChaosConnection(t, database, "conn-a", "deepseek", "DeepSeek", stubA.server.URL, "deepseek/deepseek-chat")
	if put := chaosDo(t, r, "PUT", "/api/chaos/config", map[string]any{
		"enabled": true,
		"providerOverrides": []map[string]any{
			{"providerId": "deepseek", "modelId": "deepseek/deepseek-reasoner"},
		},
	}); put.Code != http.StatusOK {
		t.Fatalf("PUT config = %d", put.Code)
	}
	chaosRunResponse(t, chaosDo(t, r, "POST", "/api/chaos/run", map[string]any{"task": "say hi"}))
	reqs := stubA.requests()
	if len(reqs) != 1 {
		t.Fatalf("upstream got %d requests", len(reqs))
	}
	var sent struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal([]byte(reqs[0]), &sent); err != nil {
		t.Fatalf("decode upstream request: %v", err)
	}
	// The gateway sends the provider-stripped model on the wire; the override
	// reached the upstream because the default (deepseek-chat) would read
	// differently.
	if sent.Model != "deepseek-reasoner" {
		t.Errorf("model = %q, want the override's deepseek-reasoner", sent.Model)
	}
}

func TestChaosRunSelectionErrors(t *testing.T) {
	r, _, database := newChaosTestEnv(t)
	stub := newChaosStubUpstream(t, http.StatusOK, "answer")
	// No connections at all.
	if put := chaosDo(t, r, "PUT", "/api/chaos/config", map[string]any{"enabled": true}); put.Code != http.StatusOK {
		t.Fatalf("PUT config = %d", put.Code)
	}
	rec := chaosDo(t, r, "POST", "/api/chaos/run", map[string]any{"task": "say hi"})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "No active provider connections found") {
		t.Errorf("no connections = %d %s", rec.Code, rec.Body.String())
	}
	// Connections exist but neither carries a default model.
	seedChaosConnection(t, database, "conn-a", "deepseek", "DeepSeek", stub.server.URL, "")
	rec = chaosDo(t, r, "POST", "/api/chaos/run", map[string]any{"task": "say hi"})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "No provider has a model set") {
		t.Errorf("no model anywhere = %d %s", rec.Code, rec.Body.String())
	}
}
