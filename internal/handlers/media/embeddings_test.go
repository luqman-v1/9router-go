package media

import (
	"context"

	"database/sql"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/providers"
)

func newTestMediaHandler(repo *db.Repo) *MediaHandler {
	chatH := chat.NewChatHandler(repo)
	return NewMediaHandler(repo, nil, chatH)
}

func setupEmbeddingsTestDB(t *testing.T) (*sql.DB, func()) {
	t.Helper()

	tmpFile, err := os.CreateTemp("", "test_embeddings_*.sqlite")
	if err != nil {
		t.Fatalf("failed to create temp file: %v", err)
	}
	tmpFile.Close()

	database, err := db.OpenDatabase(tmpFile.Name())
	if err != nil {
		os.Remove(tmpFile.Name())
		t.Fatalf("OpenDatabase failed: %v", err)
	}

	cleanup := func() {
		database.Close()
		os.Remove(tmpFile.Name())
	}

	schemas := []string{
		`CREATE TABLE apiKeys (
			id TEXT PRIMARY KEY,
			key TEXT UNIQUE NOT NULL,
			name TEXT,
			machineId TEXT,
			isActive INTEGER DEFAULT 1,
			createdAt TEXT NOT NULL
		)`,
		`CREATE TABLE providerConnections (
			id TEXT PRIMARY KEY,
			provider TEXT NOT NULL,
			authType TEXT NOT NULL,
			name TEXT,
			email TEXT,
			priority INTEGER,
			isActive INTEGER DEFAULT 1,
			data TEXT NOT NULL,
			createdAt TEXT NOT NULL,
			updatedAt TEXT NOT NULL
		)`,
		`CREATE TABLE kv (
			scope TEXT NOT NULL,
			key TEXT NOT NULL,
			value TEXT NOT NULL,
			PRIMARY KEY (scope, key)
		)`,
		`CREATE TABLE IF NOT EXISTS settings (
			id INTEGER PRIMARY KEY,
			data TEXT NOT NULL
		)`,
	}

	for _, query := range schemas {
		if _, err := database.Exec(query); err != nil {
			cleanup()
			t.Fatalf("failed to create table: %v", err)
		}
	}
	if err := db.EnsureAdditiveColumns(database); err != nil {
		cleanup()
		t.Fatalf("additive columns: %v", err)
	}

	_, err = database.Exec(`INSERT INTO apiKeys (id, key, name, isActive, createdAt) VALUES
		('1', 'test-api-key', 'Test Key', 1, '2026-07-18T00:00:00Z')`)
	if err != nil {
		cleanup()
		t.Fatalf("failed to seed apiKeys: %v", err)
	}

	return database, cleanup
}

func TestHandleEmbeddings_Success(t *testing.T) {
	database, cleanup := setupEmbeddingsTestDB(t)
	defer cleanup()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("expected Content-Type application/json, got %q", ct)
		}
		if auth := r.Header.Get("Authorization"); auth != "Bearer sk-test" {
			t.Errorf("expected Authorization Bearer sk-test, got %q", auth)
		}
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		if err := json.Unmarshal(body, &req); err != nil {
			t.Errorf("failed to parse upstream body: %v", err)
		}
		if model, ok := req["model"].(string); !ok || model != "text-embedding-ada-002" {
			t.Errorf("expected model text-embedding-ada-002, got %v", req["model"])
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"object":"list","data":[{"embedding":[0.1,0.2,0.3]}]}`))
	}))
	defer upstream.Close()

	data, _ := json.Marshal(map[string]any{
		"apiKey":  "sk-test",
		"baseUrl": upstream.URL,
	})
	_, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-1', 'openai', 'apikey', 'OpenAI Test', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, string(data))
	if err != nil {
		t.Fatalf("failed to seed provider connection: %v", err)
	}

	repo := db.NewRepo(database)
	handler := newTestMediaHandler(repo)

	body := `{"model":"openai/text-embedding-ada-002"}`
	req := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.HandleEmbeddings(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to parse response: %v", err)
	}
	if resp["object"] != "list" {
		t.Errorf("expected object 'list', got %v", resp["object"])
	}
	dataArr, _ := resp["data"].([]any)
	if len(dataArr) != 1 {
		t.Fatalf("expected 1 data item, got %d", len(dataArr))
	}
	item, _ := dataArr[0].(map[string]any)
	emb, _ := item["embedding"].([]any)
	if len(emb) != 3 {
		t.Errorf("expected 3 embedding values, got %d", len(emb))
	}
}

func TestHandleEmbeddings_MissingModel(t *testing.T) {
	database, cleanup := setupEmbeddingsTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	handler := newTestMediaHandler(repo)

	body := `{}`
	req := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.HandleEmbeddings(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rec.Code)
	}
	var resp map[string]any
	json.Unmarshal(rec.Body.Bytes(), &resp)
	errObj, _ := resp["error"].(map[string]any)
	if msg, _ := errObj["message"].(string); msg != "missing model" {
		t.Errorf("expected error message 'missing model', got %v", errObj["message"])
	}
}

func TestHandleEmbeddings_InvalidJSON(t *testing.T) {
	database, cleanup := setupEmbeddingsTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	handler := newTestMediaHandler(repo)

	body := `{invalid json}`
	req := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.HandleEmbeddings(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rec.Code)
	}
	var resp map[string]any
	json.Unmarshal(rec.Body.Bytes(), &resp)
	errObj, _ := resp["error"].(map[string]any)
	if msg, _ := errObj["message"].(string); msg != "invalid JSON body" {
		t.Errorf("expected error message 'invalid JSON body', got %v", errObj["message"])
	}
}

func TestHandleEmbeddings_UpstreamError(t *testing.T) {
	database, cleanup := setupEmbeddingsTestDB(t)
	defer cleanup()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error":"upstream failed"}`))
	}))
	defer upstream.Close()

	data, _ := json.Marshal(map[string]any{
		"apiKey":  "sk-test",
		"baseUrl": upstream.URL,
	})
	_, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-1', 'openai', 'apikey', 'OpenAI Test', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, string(data))
	if err != nil {
		t.Fatalf("failed to seed provider connection: %v", err)
	}

	repo := db.NewRepo(database)
	handler := newTestMediaHandler(repo)

	body := `{"model":"openai/text-embedding-ada-002"}`
	req := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.HandleEmbeddings(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rec.Code)
	}
	var resp map[string]any
	json.Unmarshal(rec.Body.Bytes(), &resp)
	errMsg, _ := resp["error"].(string)
	if errMsg != "upstream failed" {
		t.Errorf("expected error 'upstream failed', got %v", resp["error"])
	}
}

func TestHandleEmbeddings_ForwardStaticHeaders(t *testing.T) {
	database, cleanup := setupEmbeddingsTestDB(t)
	defer cleanup()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("expected Content-Type application/json, got %q", ct)
		}
		if auth := r.Header.Get("Authorization"); auth != "Bearer gh-token" {
			t.Errorf("expected Authorization Bearer gh-token, got %q", auth)
		}
		// The registry ships the CLI identity, not the VS Code extension
		// identity: Copilot exposes a wider entitled catalogue to
		// copilot-developer-cli, so the narrow vscode-chat headers made the
		// gateway advertise models the account does not own. See
		// providers.GitHubCopilotChatHeaders.
		if integID := r.Header.Get("copilot-integration-id"); integID != "copilot-developer-cli" {
			t.Errorf("expected copilot-integration-id copilot-developer-cli, got %q", integID)
		}
		if apiVer := r.Header.Get("x-github-api-version"); apiVer != providers.GitHubCopilotAPIVersion {
			t.Errorf("expected x-github-api-version %s, got %q", providers.GitHubCopilotAPIVersion, apiVer)
		}
		if editorVer := r.Header.Get("editor-version"); editorVer != "copilot/"+providers.GitHubCopilotCLIVersionString() {
			t.Errorf("expected editor-version copilot/%s, got %q", providers.GitHubCopilotCLIVersionString(), editorVer)
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"object":"list","data":[{"embedding":[0.1,0.2]}]}`))
	}))
	defer upstream.Close()

	data, _ := json.Marshal(map[string]any{
		"apiKey":     "gh-token",
		"baseUrl":    upstream.URL,
		"authHeader": "Authorization",
		"authScheme": "Bearer",
	})
	_, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-gh', 'github', 'apikey', 'GitHub Copilot', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, string(data))
	if err != nil {
		t.Fatalf("failed to seed provider connection: %v", err)
	}

	repo := db.NewRepo(database)
	handler := newTestMediaHandler(repo)

	body := `{"model":"github/text-embedding-3-small"}`
	req := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.HandleEmbeddings(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

// GitHub Copilot authenticates its embeddings endpoint with the short-lived
// token it hands out alongside the OAuth credential, not with the stored one.
// The request carries that token in place of the Authorization header.
func TestHandleEmbeddings_CopilotTokenOverride(t *testing.T) {
	var mu sync.Mutex
	capturedHeaders := make(http.Header)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		for k, v := range r.Header {
			capturedHeaders[k] = v
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1]}],"model":"text-embedding-3-small","usage":{"prompt_tokens":8,"total_tokens":8}}`))
	}))
	defer upstream.Close()

	origCfg := providers.KnownProviders["github"]
	testCfg := origCfg
	testCfg.BaseURL = upstream.URL + "/embeddings"
	providers.KnownProviders["github"] = testCfg
	defer func() { providers.KnownProviders["github"] = origCfg }()

	d, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	repo := db.NewRepo(d)
	connDataJSON, _ := json.Marshal(map[string]any{
		"apiKey": "sk-token",
		"providerSpecificData": map[string]any{
			"copilotToken": "tid=copilot-token-abc",
		},
	})
	_ = repo.CreateProviderConnectionFull(context.Background(), "conn-copilot-token", "github", "apikey", "Copilot Token Test", nil, string(connDataJSON))

	handler := newTestMediaHandler(repo)
	req := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{"model":"github/text-embedding-3-small","input":"test"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.HandleEmbeddings(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", rec.Code)
	}
	mu.Lock()
	defer mu.Unlock()
	if auth := capturedHeaders.Get("Authorization"); auth != "Bearer tid=copilot-token-abc" {
		t.Fatalf("expected Authorization Bearer tid=copilot-token-abc, got %q", auth)
	}
}

// The Copilot token is a GitHub credential, and upstream sends it only from
// the GitHub embeddings adapter. A connection for any other provider that
// happens to carry the key must keep its own Authorization header — the token
// used to be applied to whichever upstream the connection pointed at, which
// replaced the connection's own key and leaked the GitHub credential.
func TestHandleEmbeddings_CopilotTokenIgnoredForOtherProvider(t *testing.T) {
	var mu sync.Mutex
	capturedHeaders := make(http.Header)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		for k, v := range r.Header {
			capturedHeaders[k] = v
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1]}],"model":"text-embedding-3-small"}`))
	}))
	defer upstream.Close()

	d, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	repo := db.NewRepo(d)
	connDataJSON, _ := json.Marshal(map[string]any{
		"apiKey":  "sk-openai-own-key",
		"baseUrl": upstream.URL + "/chat/completions",
		"providerSpecificData": map[string]any{
			"copilotToken": "tid=should-not-be-here",
		},
	})
	if err := repo.CreateProviderConnectionFull(context.Background(), "conn-openai-copilot-token", "openai", "apikey", "OpenAI With Stray Copilot Token", nil, string(connDataJSON)); err != nil {
		t.Fatalf("failed to seed provider connection: %v", err)
	}

	handler := newTestMediaHandler(repo)
	req := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{"model":"openai/text-embedding-3-small","input":"test"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.HandleEmbeddings(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if auth := capturedHeaders.Get("Authorization"); auth != "Bearer sk-openai-own-key" {
		t.Fatalf("expected Authorization Bearer sk-openai-own-key, got %q", auth)
	}
}

// "gh" is the published alias of the GitHub provider, so a request addressed
// to "gh/<model>" still reaches the GitHub embeddings adapter and still
// authenticates with the Copilot token.
func TestHandleEmbeddings_CopilotTokenOverrideViaAlias(t *testing.T) {
	var mu sync.Mutex
	capturedHeaders := make(http.Header)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		for k, v := range r.Header {
			capturedHeaders[k] = v
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1]}],"model":"text-embedding-3-small"}`))
	}))
	defer upstream.Close()

	origCfg := providers.KnownProviders["github"]
	testCfg := origCfg
	testCfg.BaseURL = upstream.URL + "/embeddings"
	providers.KnownProviders["github"] = testCfg
	defer func() { providers.KnownProviders["github"] = origCfg }()

	d, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	repo := db.NewRepo(d)
	connDataJSON, _ := json.Marshal(map[string]any{
		"apiKey": "sk-token",
		"providerSpecificData": map[string]any{
			"copilotToken": "tid=copilot-token-alias",
		},
	})
	if err := repo.CreateProviderConnectionFull(context.Background(), "conn-copilot-token-alias", "github", "apikey", "Copilot Token Alias Test", nil, string(connDataJSON)); err != nil {
		t.Fatalf("failed to seed provider connection: %v", err)
	}

	handler := newTestMediaHandler(repo)
	req := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{"model":"gh/text-embedding-3-small","input":"test"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.HandleEmbeddings(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if auth := capturedHeaders.Get("Authorization"); auth != "Bearer tid=copilot-token-alias" {
		t.Fatalf("expected Authorization Bearer tid=copilot-token-alias, got %q", auth)
	}
}

func TestEmbeddings_ForwardGeminiOutputDimensions(t *testing.T) {
	database, cleanup := setupEmbeddingsTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	var mu sync.Mutex
	var capturedBody map[string]any

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		_ = json.Unmarshal(body, &capturedBody)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1,0.2]}],"model":"text-embedding-004","usage":{"prompt_tokens":5,"total_tokens":5}}`))
	}))
	defer upstream.Close()

	providers.KnownProviders["gemini"] = providers.ProviderConfig{
		BaseURL:    upstream.URL + "/v1beta/openai/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		Format:     "gemini-openai",
	}

	connDataJSON, _ := json.Marshal(map[string]any{
		"apiKey": "gemini-test-key",
	})
	if err := repo.CreateProviderConnectionFull(context.Background(), "conn-gemini-emb", "gemini", "apikey", "Gemini Emb Test", nil, string(connDataJSON)); err != nil {
		t.Fatalf("failed to seed provider connection: %v", err)
	}

	handler := newTestMediaHandler(repo)

	// Case 1: with dimensions: 1536
	req := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{"model":"gemini/text-embedding-004","input":"hello world","dimensions":1536}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.HandleEmbeddings(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}

	mu.Lock()
	dimVal, ok := capturedBody["outputDimensionality"].(float64)
	mu.Unlock()
	if !ok || int(dimVal) != 1536 {
		t.Errorf("expected outputDimensionality=1536 forwarded to Gemini, got %v", capturedBody["outputDimensionality"])
	}

	// Case 2: without dimensions (omitted)
	mu.Lock()
	capturedBody = nil
	mu.Unlock()
	req2 := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{"model":"gemini/text-embedding-004","input":"hello world"}`))
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	handler.HandleEmbeddings(rec2, req2)

	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec2.Code, rec2.Body.String())
	}

	mu.Lock()
	_, exists := capturedBody["outputDimensionality"]
	mu.Unlock()
	if exists {
		t.Errorf("expected no outputDimensionality when dimensions omitted, got %v", capturedBody["outputDimensionality"])
	}
}

// TestEmbeddings_ForwardGeminiEncodingFormat pins a contract, not a fix: the
// Gemini transform unmarshals the body into a map, adds outputDimensionality and
// re-marshals, so every client field survives by construction. The test exists
// because that construction is easy to break (a struct-based rebuild would drop
// encoding_format silently, and a base64 client would then get float arrays).
func TestEmbeddings_ForwardGeminiEncodingFormat(t *testing.T) {
	var mu sync.Mutex
	var captured map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		_ = json.Unmarshal(body, &captured)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"object":"list","data":[]}`))
	}))
	defer upstream.Close()

	database, cleanup := setupEmbeddingsTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	connDataJSON, _ := json.Marshal(map[string]any{"apiKey": "gemini-key", "baseUrl": upstream.URL + "/v1beta/openai/embeddings"})
	if err := repo.CreateProviderConnectionFull(context.Background(), "conn-gemini-fmt", "gemini", "apikey", "Gemini Fmt", nil, string(connDataJSON)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	handler := newTestMediaHandler(repo)
	req := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{"model":"gemini/text-embedding-004","input":"hello","encoding_format":"base64","dimensions":1536}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.HandleEmbeddings(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if captured["encoding_format"] != "base64" {
		t.Errorf("expected encoding_format=base64 forwarded, got %v", captured["encoding_format"])
	}
	if captured["outputDimensionality"] == nil {
		t.Errorf("expected outputDimensionality forwarded, got %v", captured)
	}
}

// seedCopilotConn inserts a github (Copilot) connection whose BaseURL points at
// the fake upstream.
func seedCopilotConn(t *testing.T, database *sql.DB, baseURL string) {
	t.Helper()
	data, _ := json.Marshal(map[string]any{
		"apiKey":  "sk-token",
		"baseUrl": baseURL,
	})
	if err := repoCreateConnection(t, database, "conn-copilot", "github", data); err != nil {
		t.Fatalf("failed to seed copilot connection: %v", err)
	}
}

// repoCreateConnection inserts a provider connection row.
func repoCreateConnection(t *testing.T, database *sql.DB, id, provider string, data []byte) error {
	_, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		(?, ?, 'apikey', ?, 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, id, provider, provider+" test", string(data))
	return err
}

func TestHandleEmbeddings_CopilotWrapsBareStringInput(t *testing.T) {
	var mu sync.Mutex
	var capturedInput any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		if err := json.Unmarshal(body, &req); err != nil {
			mu.Lock()
			capturedInput = err
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			return
		}
		mu.Lock()
		capturedInput = req["input"]
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1]}],"model":"text-embedding-3-small","usage":{"prompt_tokens":8,"total_tokens":8}}`))
	}))
	defer upstream.Close()

	origCfg := providers.KnownProviders["github"]
	testCfg := origCfg
	testCfg.BaseURL = upstream.URL + "/embeddings"
	providers.KnownProviders["github"] = testCfg
	defer func() { providers.KnownProviders["github"] = origCfg }()

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	seedCopilotConn(t, database, upstream.URL)

	repo := db.NewRepo(database)
	handler := newTestMediaHandler(repo)

	body := `{"model":"github/text-embedding-3-small","input":"hello"}`
	req := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.HandleEmbeddings(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}

	mu.Lock()
	defer mu.Unlock()
	if err, ok := capturedInput.(error); ok {
		t.Fatalf("upstream received invalid JSON: %v", err)
	}
	arr, ok := capturedInput.([]any)
	if !ok || len(arr) != 1 || arr[0] != "hello" {
		t.Errorf("expected input wrapped as [\"hello\"], got %v", capturedInput)
	}
}

func TestHandleEmbeddings_CopilotLeavesArrayInput(t *testing.T) {
	var mu sync.Mutex
	var capturedInput any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		if err := json.Unmarshal(body, &req); err != nil {
			mu.Lock()
			capturedInput = err
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			return
		}
		mu.Lock()
		capturedInput = req["input"]
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1]}],"model":"text-embedding-3-small","usage":{"prompt_tokens":8,"total_tokens":8}}`))
	}))
	defer upstream.Close()

	origCfg := providers.KnownProviders["github"]
	testCfg := origCfg
	testCfg.BaseURL = upstream.URL + "/embeddings"
	providers.KnownProviders["github"] = testCfg
	defer func() { providers.KnownProviders["github"] = origCfg }()

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	seedCopilotConn(t, database, upstream.URL)

	repo := db.NewRepo(database)
	handler := newTestMediaHandler(repo)

	body := `{"model":"github/text-embedding-3-small","input":["hello","world"]}`
	req := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.HandleEmbeddings(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}

	mu.Lock()
	defer mu.Unlock()
	if err, ok := capturedInput.(error); ok {
		t.Fatalf("upstream received invalid JSON: %v", err)
	}
	arr, ok := capturedInput.([]any)
	if !ok || len(arr) != 2 || arr[0] != "hello" || arr[1] != "world" {
		t.Errorf("expected array input untouched [%v %v], got %v", arr[0], arr[1], capturedInput)
	}
}

func TestHandleEmbeddings_NonCopilotLeavesBareStringInput(t *testing.T) {
	var mu sync.Mutex
	var capturedInput any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		if err := json.Unmarshal(body, &req); err != nil {
			mu.Lock()
			capturedInput = err
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			return
		}
		mu.Lock()
		capturedInput = req["input"]
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1]}],"model":"text-embedding-3-small","usage":{"prompt_tokens":8,"total_tokens":8}}`))
	}))
	defer upstream.Close()

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	seedOpenAIConn(t, database, upstream.URL)

	repo := db.NewRepo(database)
	handler := newTestMediaHandler(repo)

	body := `{"model":"openai/text-embedding-3-small","input":"hello"}`
	req := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.HandleEmbeddings(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}

	mu.Lock()
	defer mu.Unlock()
	if err, ok := capturedInput.(error); ok {
		t.Fatalf("upstream received invalid JSON: %v", err)
	}
	if capturedInput != "hello" {
		t.Errorf("expected bare string input untouched, got %v", capturedInput)
	}
}

func seedJSONMediaConn(t *testing.T, rawDB *sql.DB, id, provider, apiKey, baseURL string, priority int) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"apiKey": apiKey, "baseUrl": baseURL})
	if err != nil {
		t.Fatalf("marshal %s conn %s: %v", provider, id, err)
	}
	if _, err := rawDB.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		(?, ?, 'apikey', ?, ?, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, id, provider, provider+"-"+id, priority, string(data)); err != nil {
		t.Fatalf("seed %s connection %s: %v", provider, id, err)
	}
}

func TestHandleEmbeddings_ConnectionRotation(t *testing.T) {
	const okPayload = `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.42]}]}`

	postEmbeddings := func(handler *MediaHandler, headers map[string]string, probe bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/embeddings", strings.NewReader(`{"model":"openai/text-embedding-ada-002","input":"hello"}`))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		if probe {
			req = req.WithContext(handlerutil.WithProbeContext(req.Context()))
		}
		rec := httptest.NewRecorder()
		handler.HandleEmbeddings(rec, req)
		return rec
	}

	t.Run("rotates_on_429_and_locks_failed_connection", func(t *testing.T) {
		var conn1Hits, conn2Hits atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.Header.Get("Authorization") {
			case "Bearer sk-emb-1":
				conn1Hits.Add(1)
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"message":"rate limit exceeded"}}`))
			case "Bearer sk-emb-2":
				conn2Hits.Add(1)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(okPayload))
			default:
				t.Errorf("unexpected auth header: %q", r.Header.Get("Authorization"))
				w.WriteHeader(http.StatusUnauthorized)
			}
		}))
		defer upstream.Close()

		database, cleanup := setupEmbeddingsTestDB(t)
		defer cleanup()
		seedJSONMediaConn(t, database, "conn-emb-1", "openai", "sk-emb-1", upstream.URL, 1)
		seedJSONMediaConn(t, database, "conn-emb-2", "openai", "sk-emb-2", upstream.URL, 2)
		handler := newTestMediaHandler(db.NewRepo(database))

		rec := postEmbeddings(handler, nil, false)
		if rec.Code != http.StatusOK || rec.Body.String() != okPayload {
			t.Fatalf("first response = (%d, %s), want (200, %s)", rec.Code, rec.Body.String(), okPayload)
		}
		if conn1Hits.Load() != 1 || conn2Hits.Load() != 1 {
			t.Fatalf("first hits = (%d, %d), want (1, 1)", conn1Hits.Load(), conn2Hits.Load())
		}

		// Cooled conn-emb-1 must be skipped on the follow-up request.
		rec2 := postEmbeddings(handler, nil, false)
		if rec2.Code != http.StatusOK || rec2.Body.String() != okPayload {
			t.Fatalf("second response = (%d, %s), want (200, %s)", rec2.Code, rec2.Body.String(), okPayload)
		}
		if conn1Hits.Load() != 1 || conn2Hits.Load() != 2 {
			t.Errorf("second hits = (%d, %d), want (1, 2)", conn1Hits.Load(), conn2Hits.Load())
		}
	})

	t.Run("rotates_on_401_invalid_key", func(t *testing.T) {
		var conn1Hits, conn2Hits atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.Header.Get("Authorization") {
			case "Bearer sk-emb-1":
				conn1Hits.Add(1)
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"invalid api key"}}`))
			case "Bearer sk-emb-2":
				conn2Hits.Add(1)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(okPayload))
			}
		}))
		defer upstream.Close()

		database, cleanup := setupEmbeddingsTestDB(t)
		defer cleanup()
		seedJSONMediaConn(t, database, "conn-emb-1", "openai", "sk-emb-1", upstream.URL, 1)
		seedJSONMediaConn(t, database, "conn-emb-2", "openai", "sk-emb-2", upstream.URL, 2)
		handler := newTestMediaHandler(db.NewRepo(database))

		rec := postEmbeddings(handler, nil, false)
		if rec.Code != http.StatusOK || rec.Body.String() != okPayload {
			t.Fatalf("first response = (%d, %s), want (200, %s)", rec.Code, rec.Body.String(), okPayload)
		}
		if conn1Hits.Load() != 1 || conn2Hits.Load() != 1 {
			t.Fatalf("first hits = (%d, %d), want (1, 1)", conn1Hits.Load(), conn2Hits.Load())
		}

		rec2 := postEmbeddings(handler, nil, false)
		if rec2.Code != http.StatusOK {
			t.Fatalf("second status = %d, want 200", rec2.Code)
		}
		if conn1Hits.Load() != 1 || conn2Hits.Load() != 2 {
			t.Errorf("second hits = (%d, %d), want (1, 2)", conn1Hits.Load(), conn2Hits.Load())
		}
	})

	t.Run("does_not_rotate_or_lock_on_non_retryable_400", func(t *testing.T) {
		const clientErr = `{"error":{"message":"invalid input"}}`
		var conn1Hits, conn2Hits atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.Header.Get("Authorization") {
			case "Bearer sk-emb-1":
				conn1Hits.Add(1)
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(clientErr))
			case "Bearer sk-emb-2":
				conn2Hits.Add(1)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(okPayload))
			}
		}))
		defer upstream.Close()

		database, cleanup := setupEmbeddingsTestDB(t)
		defer cleanup()
		seedJSONMediaConn(t, database, "conn-emb-1", "openai", "sk-emb-1", upstream.URL, 1)
		seedJSONMediaConn(t, database, "conn-emb-2", "openai", "sk-emb-2", upstream.URL, 2)
		handler := newTestMediaHandler(db.NewRepo(database))

		rec := postEmbeddings(handler, nil, false)
		if rec.Code != http.StatusBadRequest || rec.Body.String() != clientErr {
			t.Fatalf("first response = (%d, %s), want (400, %s)", rec.Code, rec.Body.String(), clientErr)
		}
		if conn1Hits.Load() != 1 || conn2Hits.Load() != 0 {
			t.Fatalf("first hits = (%d, %d), want (1, 0)", conn1Hits.Load(), conn2Hits.Load())
		}

		rec2 := postEmbeddings(handler, nil, false)
		if rec2.Code != http.StatusBadRequest {
			t.Fatalf("second status = %d, want 400", rec2.Code)
		}
		if conn1Hits.Load() != 2 || conn2Hits.Load() != 0 {
			t.Errorf("second hits = (%d, %d), want (2, 0)", conn1Hits.Load(), conn2Hits.Load())
		}
	})

	t.Run("respects_pinned_x_connection_id_header", func(t *testing.T) {
		var conn1Hits, conn2Hits atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.Header.Get("Authorization") {
			case "Bearer sk-emb-1":
				conn1Hits.Add(1)
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
			case "Bearer sk-emb-2":
				conn2Hits.Add(1)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(okPayload))
			}
		}))
		defer upstream.Close()

		database, cleanup := setupEmbeddingsTestDB(t)
		defer cleanup()
		seedJSONMediaConn(t, database, "conn-emb-1", "openai", "sk-emb-1", upstream.URL, 1)
		seedJSONMediaConn(t, database, "conn-emb-2", "openai", "sk-emb-2", upstream.URL, 2)
		handler := newTestMediaHandler(db.NewRepo(database))

		rec := postEmbeddings(handler, map[string]string{"x-connection-id": "conn-emb-1"}, false)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429: %s", rec.Code, rec.Body.String())
		}
		if conn1Hits.Load() != 1 || conn2Hits.Load() != 0 {
			t.Errorf("pinned hits = (%d, %d), want (1, 0)", conn1Hits.Load(), conn2Hits.Load())
		}
	})

	t.Run("returns_last_upstream_error_when_all_connections_exhausted", func(t *testing.T) {
		const quotaErr = `{"error":{"message":"quota exceeded"}}`
		var conn1Hits, conn2Hits atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Header.Get("Authorization") {
			case "Bearer sk-emb-1":
				conn1Hits.Add(1)
			case "Bearer sk-emb-2":
				conn2Hits.Add(1)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(quotaErr))
		}))
		defer upstream.Close()

		database, cleanup := setupEmbeddingsTestDB(t)
		defer cleanup()
		seedJSONMediaConn(t, database, "conn-emb-1", "openai", "sk-emb-1", upstream.URL, 1)
		seedJSONMediaConn(t, database, "conn-emb-2", "openai", "sk-emb-2", upstream.URL, 2)
		handler := newTestMediaHandler(db.NewRepo(database))

		rec := postEmbeddings(handler, nil, false)
		if rec.Code != http.StatusTooManyRequests || rec.Body.String() != quotaErr {
			t.Fatalf("exhausted response = (%d, %s), want (429, %s)", rec.Code, rec.Body.String(), quotaErr)
		}
		if conn1Hits.Load() != 1 || conn2Hits.Load() != 1 {
			t.Errorf("exhausted hits = (%d, %d), want (1, 1)", conn1Hits.Load(), conn2Hits.Load())
		}
	})

	t.Run("probe_context_rotates_without_persisting_lock", func(t *testing.T) {
		var conn1Hits, conn2Hits atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.Header.Get("Authorization") {
			case "Bearer sk-emb-1":
				conn1Hits.Add(1)
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"message":"quota exceeded"}}`))
			case "Bearer sk-emb-2":
				conn2Hits.Add(1)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(okPayload))
			}
		}))
		defer upstream.Close()

		database, cleanup := setupEmbeddingsTestDB(t)
		defer cleanup()
		seedJSONMediaConn(t, database, "conn-emb-1", "openai", "sk-emb-1", upstream.URL, 1)
		seedJSONMediaConn(t, database, "conn-emb-2", "openai", "sk-emb-2", upstream.URL, 2)
		handler := newTestMediaHandler(db.NewRepo(database))

		rec := postEmbeddings(handler, nil, true)
		if rec.Code != http.StatusOK || rec.Body.String() != okPayload {
			t.Fatalf("probe response = (%d, %s), want (200, %s)", rec.Code, rec.Body.String(), okPayload)
		}
		if conn1Hits.Load() != 1 || conn2Hits.Load() != 1 {
			t.Fatalf("probe hits = (%d, %d), want (1, 1)", conn1Hits.Load(), conn2Hits.Load())
		}

		// Follow-up non-probe request must still try conn-emb-1 first.
		rec2 := postEmbeddings(handler, nil, false)
		if rec2.Code != http.StatusOK {
			t.Fatalf("follow-up status = %d, want 200", rec2.Code)
		}
		if conn1Hits.Load() != 2 || conn2Hits.Load() != 2 {
			t.Errorf("follow-up hits = (%d, %d), want (2, 2)", conn1Hits.Load(), conn2Hits.Load())
		}
	})
}

// TestHandleEmbeddings_ForwardsEncodingFormatAndDimensions pins the same
// contract on the generic lane: UpdateModelInBody only rewrites "model", so both
// fields reach an OpenAI-compatible upstream unchanged. Asserting the body the
// upstream received is what makes it meaningful; a status-only check would pass
// even if the gateway sent nothing.
func TestHandleEmbeddings_ForwardsEncodingFormatAndDimensions(t *testing.T) {
	var mu sync.Mutex
	var captured map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		_ = json.Unmarshal(body, &captured)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1]}],"model":"text-embedding-3-small","usage":{"prompt_tokens":1,"total_tokens":1}}`))
	}))
	defer upstream.Close()

	database, cleanup := setupEmbeddingsTestDB(t)
	defer cleanup()
	seedJSONMediaConn(t, database, "conn-openai-fmt", "openai", "sk-openai-fmt", upstream.URL, 1)
	handler := newTestMediaHandler(db.NewRepo(database))

	req := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{"model":"openai/text-embedding-3-small","input":"hello","encoding_format":"base64","dimensions":256}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.HandleEmbeddings(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if captured["encoding_format"] != "base64" {
		t.Errorf("encoding_format = %v, want base64", captured["encoding_format"])
	}
	if captured["dimensions"] != float64(256) {
		t.Errorf("dimensions = %v, want 256", captured["dimensions"])
	}
	if captured["outputDimensionality"] != nil {
		t.Errorf("outputDimensionality must not be set for a non-Gemini provider, got %v", captured["outputDimensionality"])
	}
}
