package media

import (
	"context"

	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/chat"
)

func TestHandleComboTestModels(t *testing.T) {
	// Setup test mock server that answers 200 for good-model and 500 for bad-model
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "bad-model") {
			w.WriteHeader(http.StatusInternalServerError)
			w.Write([]byte(`{"error":{"message":"Model failed"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"choices":[{"message":{"content":"pong"}}]}`))
	}))
	defer srv.Close()

	database, cleanup := setupMediaTestDB(t)
	defer cleanup()

	p1 := 1
	if err := database.CreateProviderConnectionFull(context.Background(), "conn-1", "testprov", "apikey", "testconn", &p1, `{"apiKey":"sk-1","baseUrl":"`+srv.URL+`"}`); err != nil {
		t.Fatal(err)
	}

	if err := database.CreateCombo("test-combo", "test-combo", "llm", `["testprov/good-model", "testprov/bad-model"]`, "fallback", ""); err != nil {
		t.Fatal(err)
	}

	chatH := chat.NewChatHandler(database)
	handler := NewMediaHandler(database, nil, chatH)
	r := chi.NewRouter()
	r.Post("/api/combos/{id}/test-models", handler.HandleComboTestModels)

	t.Run("tests models for an existing combo and computes dead/alive summary", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/combos/test-combo/test-models", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp comboTestModelsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal failed: %v", err)
		}

		if resp.Summary.Total != 2 {
			t.Errorf("expected 2 total models, got %d", resp.Summary.Total)
		}
		if resp.Summary.Alive != 1 {
			t.Errorf("expected 1 alive model, got %d", resp.Summary.Alive)
		}
		if resp.Summary.Dead != 1 {
			t.Errorf("expected 1 dead model, got %d", resp.Summary.Dead)
		}
		if len(resp.Results) != 2 {
			t.Fatalf("expected 2 results, got %d", len(resp.Results))
		}
		if !resp.Results[0].OK {
			t.Errorf("expected first model OK, got error: %s", resp.Results[0].Error)
		}
		if resp.Results[1].OK {
			t.Errorf("expected second model to fail")
		}
	})

	t.Run("supports draft testing by providing models in the body directly", func(t *testing.T) {
		reqBody := `{"models":["testprov/good-model"],"kind":"llm"}`
		req := httptest.NewRequest(http.MethodPost, "/api/combos/draft/test-models", strings.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp comboTestModelsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal failed: %v", err)
		}

		if resp.Summary.Alive != 1 || resp.Summary.Dead != 0 {
			t.Errorf("expected 1 alive and 0 dead, got %+v", resp.Summary)
		}
	})

	t.Run("returns 404 when combo not found and no draft models", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/combos/non-existent/test-models", strings.NewReader(`{}`))
		rec := httptest.NewRecorder()

		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Errorf("expected 404, got %d", rec.Code)
		}
	})

	t.Run("returns 400 when no models in request or combo", func(t *testing.T) {
		_ = database.CreateCombo("empty-combo", "empty-combo", "llm", `[]`, "fallback", "")
		req := httptest.NewRequest(http.MethodPost, "/api/combos/empty-combo/test-models", strings.NewReader(`{}`))
		rec := httptest.NewRecorder()

		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("expected 400, got %d", rec.Code)
		}
	})
}

// An explicit request kind names the lane to probe. The dashboard's embedding
// pages pass kind=embedding against combos stored as "llm" (a combo's kind is
// also what makes it show up under Combo & Routing), and letting the stored
// kind win probed chat against an embedding model — 400s that render as
// "0/N Alive" for a healthy combo.
func TestHandleComboTestModels_RequestKindWinsOverComboKind(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"object":"list","data":[{"embedding":[0.1,0.2,0.3]}],"choices":[{"message":{"content":"pong"}}]}`))
	}))
	defer srv.Close()

	database, cleanup := setupMediaTestDB(t)
	defer cleanup()

	priority := 1
	if err := database.CreateProviderConnectionFull(context.Background(), "conn-emb", "embprov", "apikey", "embconn", &priority,
		`{"apiKey":"sk-1","baseUrl":"`+srv.URL+`"}`); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateCombo("emb-combo", "emb-combo", "llm", `["embprov/text-embedding-3-large"]`, "fallback", ""); err != nil {
		t.Fatal(err)
	}

	chatH := chat.NewChatHandler(database)
	handler := NewMediaHandler(database, nil, chatH)
	r := chi.NewRouter()
	r.Post("/api/combos/{id}/test-models", handler.HandleComboTestModels)

	req := httptest.NewRequest(http.MethodPost, "/api/combos/emb-combo/test-models", strings.NewReader(`{"kind":"embedding"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	for _, path := range paths {
		if path == "/chat/completions" {
			t.Fatalf("probed the chat lane despite kind=embedding: %v", paths)
		}
	}
	var resp comboTestModelsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if resp.Summary.Alive != 1 || resp.Summary.Dead != 0 {
		t.Errorf("expected 1 alive and 0 dead, got %+v", resp.Summary)
	}
}

// An embedding combo saved as "llm" (the kind that keeps its card visible under
// Combo and Routing) must still report alive: when the chat probe is refused
// because the model serves embeddings only, the probe is retried on the
// embedding lane instead of being reported dead.
func TestHandleComboTestModels_EmbeddingSeatInLLMComboProbesEmbeddingLane(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"embprov/text-embedding-3-large is an embedding model and cannot be used with the chat/completions endpoint. Use the /embeddings endpoint instead."}}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"object":"list","data":[{"embedding":[0.1,0.2,0.3]}]}`))
	}))
	defer srv.Close()

	database, cleanup := setupMediaTestDB(t)
	defer cleanup()

	priority := 1
	if err := database.CreateProviderConnectionFull(context.Background(), "conn-emb-only", "embprov", "apikey", "embconn", &priority,
		`{"apiKey":"sk-1","baseUrl":"`+srv.URL+`"}`); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateCombo("llm-emb-combo", "llm-emb-combo", "llm", `["embprov/text-embedding-3-large"]`, "fallback", ""); err != nil {
		t.Fatal(err)
	}

	chatH := chat.NewChatHandler(database)
	handler := NewMediaHandler(database, nil, chatH)
	r := chi.NewRouter()
	r.Post("/api/combos/{id}/test-models", handler.HandleComboTestModels)

	req := httptest.NewRequest(http.MethodPost, "/api/combos/llm-emb-combo/test-models", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp comboTestModelsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if resp.Summary.Alive != 1 || resp.Summary.Dead != 0 {
		t.Errorf("expected the embedding seat to report alive, got %+v", resp.Summary)
	}
	sawEmbeddings := false
	for _, path := range paths {
		if strings.HasSuffix(path, "/embeddings") {
			sawEmbeddings = true
		}
	}
	if !sawEmbeddings {
		t.Errorf("expected a retry on the embeddings lane, dialled: %v", paths)
	}
}

func TestHandleComboTestModels_LaneRetryIgnoresRefusalWording(t *testing.T) {
	// Voyage and Workers AI reject a chat probe without ever saying the word
	// "embedding", so the retry must not depend on the refusal text.
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"The request body is not valid JSON, or some arguments were not specified."}}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"object":"list","data":[{"embedding":[0.1,0.2,0.3]}]}`))
	}))
	defer srv.Close()

	database, cleanup := setupMediaTestDB(t)
	defer cleanup()

	priority := 1
	if err := database.CreateProviderConnectionFull(context.Background(), "conn-quiet-emb", "quietprov", "apikey", "quietconn", &priority,
		`{"apiKey":"sk-1","baseUrl":"`+srv.URL+`"}`); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateCombo("llm-quiet-combo", "llm-quiet-combo", "llm", `["quietprov/text-embedding-3-large"]`, "fallback", ""); err != nil {
		t.Fatal(err)
	}

	chatH := chat.NewChatHandler(database)
	handler := NewMediaHandler(database, nil, chatH)
	r := chi.NewRouter()
	r.Post("/api/combos/{id}/test-models", handler.HandleComboTestModels)

	req := httptest.NewRequest(http.MethodPost, "/api/combos/llm-quiet-combo/test-models", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp comboTestModelsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if resp.Summary.Alive != 1 || resp.Summary.Dead != 0 {
		t.Errorf("expected the embedding seat to report alive, got %+v", resp.Summary)
	}
	sawEmbeddings := false
	for _, path := range paths {
		if strings.HasSuffix(path, "/embeddings") {
			sawEmbeddings = true
		}
	}
	if !sawEmbeddings {
		t.Errorf("expected a retry on the embeddings lane, dialled: %v", paths)
	}
}

func setupMediaTestDB(t testing.TB) (*db.Repo, func()) {
	database, cleanup := setupEmbeddingsTestDB(t.(*testing.T))
	_, err := database.Exec(`CREATE TABLE IF NOT EXISTS combos (
		id TEXT PRIMARY KEY,
		name TEXT UNIQUE NOT NULL,
		kind TEXT,
		models TEXT NOT NULL,
		strategy TEXT DEFAULT 'fallback',
		createdAt TEXT NOT NULL,
		updatedAt TEXT NOT NULL,
		matchRules TEXT DEFAULT '',
		customPrompt TEXT DEFAULT ''
	)`)
	if err != nil {
		t.Fatalf("failed to create combos table: %v", err)
	}
	return db.NewRepo(database), cleanup
}
