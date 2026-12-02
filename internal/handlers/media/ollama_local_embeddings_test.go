package media

import (
	"database/sql"
	json "encoding/json/v2"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/providers"
)

// ollama-local serves /v1/embeddings from the local daemon (upstream
// decolua/9router@10cd6c08 parity). The lane URL must resolve the same host
// no matter which spelling the operator's connection stored, and the model
// must reach the daemon as the bare embedding id.
func TestHandleEmbeddings_OllamaLocal(t *testing.T) {
	t.Run("custom base URL lands on /v1/embeddings", func(t *testing.T) {
		var gotPath string
		var gotBody map[string]any
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &gotBody)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"object":"list","data":[{"embedding":[0.1,0.2]}]}`))
		}))
		defer upstream.Close()

		database, cleanup := setupEmbeddingsTestDB(t)
		defer cleanup()
		seedOllamaLocalEmbeddingConn(t, database, `{"apiKey":"none","baseUrl":"`+upstream.URL+`"}`)

		handler := newTestMediaHandler(db.NewRepo(database))
		body := `{"model":"ollama-local/nomic-embed-text","input":"hello","dimensions":512}`
		req := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.HandleEmbeddings(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		if gotPath != "/v1/embeddings" {
			t.Errorf("upstream path = %q, want /v1/embeddings", gotPath)
		}
		if gotBody["model"] != "nomic-embed-text" {
			t.Errorf("upstream model = %v, want nomic-embed-text", gotBody["model"])
		}
		if dims, ok := gotBody["dimensions"].(float64); !ok || dims != 512 {
			t.Errorf("upstream dimensions = %v, want 512", gotBody["dimensions"])
		}
	})

	// The local daemon is unauthenticated by design: a keyless connection
	// must not 401 on the JSON media lane, and no dangling "Bearer " header
	// may be sent (upstream sends Content-Type alone, ollamaLocal.js
	// buildHeaders).
	t.Run("keyless connection answers without Authorization", func(t *testing.T) {
		var gotAuth string
		var hadAuth bool
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAuth, hadAuth = r.Header.Get("Authorization"), r.Header.Get("Authorization") != ""
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"object":"list","data":[{"embedding":[0.1]}]}`))
		}))
		defer upstream.Close()

		database, cleanup := setupEmbeddingsTestDB(t)
		defer cleanup()
		seedOllamaLocalEmbeddingConn(t, database, `{"baseUrl":"`+upstream.URL+`"}`)

		handler := newTestMediaHandler(db.NewRepo(database))
		body := `{"model":"ollama-local/bge-m3","input":"hello"}`
		req := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.HandleEmbeddings(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		if hadAuth {
			t.Errorf("upstream Authorization = %q, want none on the keyless local lane", gotAuth)
		}
	})

	// The registry default is what this subtest pins, exactly as the TTS
	// lane pins its default: the media lane must mark a local-by-design
	// provider's loopback dial safe itself, or the request is refused under
	// ALLOW_PRIVATE_NETWORKING=false.
	t.Run("registry default host", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:11434")
		if err != nil {
			t.Skipf("cannot bind the default Ollama host 127.0.0.1:11434: %v", err)
		}
		upstream := &httptest.Server{
			Listener: ln,
			Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/embeddings" {
					t.Errorf("upstream path = %q, want /v1/embeddings", r.URL.Path)
				}
				raw, _ := io.ReadAll(r.Body)
				var reqBody struct {
					Model string `json:"model"`
				}
				_ = json.Unmarshal(raw, &reqBody)
				if reqBody.Model != "qwen3-embedding" {
					t.Errorf("upstream model = %q, want qwen3-embedding", reqBody.Model)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"object":"list","data":[{"embedding":[0.1]}]}`))
			})},
		}
		upstream.Start()
		defer upstream.Close()

		database, cleanup := setupEmbeddingsTestDB(t)
		defer cleanup()
		seedOllamaLocalEmbeddingConn(t, database, `{"apiKey":"none"}`)

		handler := newTestMediaHandler(db.NewRepo(database))

		t.Setenv("ALLOW_PRIVATE_NETWORKING", "false")
		body := `{"model":"ollama-local/qwen3-embedding","input":"hello"}`
		req := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.HandleEmbeddings(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
	})
}

func TestBuildOllamaEmbeddingsURL(t *testing.T) {
	tests := []struct {
		name    string
		baseURL string
		want    string
	}{
		{
			name:    "registry default chat lane",
			baseURL: "http://localhost:11434/v1/chat/completions",
			want:    "http://localhost:11434/v1/embeddings",
		},
		{
			name:    "bare host",
			baseURL: "http://192.168.1.100:11434",
			want:    "http://192.168.1.100:11434/v1/embeddings",
		},
		{
			name:    "trailing slashes",
			baseURL: "http://192.168.1.100:11434///",
			want:    "http://192.168.1.100:11434/v1/embeddings",
		},
		{
			name:    "host with version prefix",
			baseURL: "http://192.168.1.100:11434/v1",
			want:    "http://192.168.1.100:11434/v1/embeddings",
		},
		{
			name:    "host already on the embeddings lane",
			baseURL: "http://192.168.1.100:11434/v1/embeddings",
			want:    "http://192.168.1.100:11434/v1/embeddings",
		},
		{
			name:    "embeddings lane with trailing slash",
			baseURL: "http://192.168.1.100:11434/v1/embeddings/",
			want:    "http://192.168.1.100:11434/v1/embeddings",
		},
		{
			name:    "reverse-proxied daemon behind a path",
			baseURL: "http://example.com/api/v1/chat/completions",
			want:    "http://example.com/api/v1/embeddings",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := buildOllamaEmbeddingsURL(tt.baseURL); got != tt.want {
				t.Errorf("buildOllamaEmbeddingsURL(%q) = %q, want %q", tt.baseURL, got, tt.want)
			}
		})
	}
}

func TestForwardOllamaEmbeddingDimensions(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "positive forwarded", body: `{"model":"m","input":"x","dimensions":768}`, want: `{"model":"m","input":"x","dimensions":768}`},
		{name: "absent untouched", body: `{"model":"m","input":"x"}`, want: `{"model":"m","input":"x"}`},
		{name: "zero dropped", body: `{"model":"m","dimensions":0}`, want: `{"model":"m"}`},
		{name: "negative dropped", body: `{"model":"m","dimensions":-5}`, want: `{"model":"m"}`},
		{name: "non-numeric dropped", body: `{"model":"m","dimensions":"wide"}`, want: `{"model":"m"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := string(forwardOllamaEmbeddingDimensions([]byte(tt.body)))
			var gotNorm, wantNorm map[string]any
			if err := json.Unmarshal([]byte(got), &gotNorm); err != nil {
				t.Fatalf("result is not valid JSON: %v (%s)", err, got)
			}
			if err := json.Unmarshal([]byte(tt.want), &wantNorm); err != nil {
				t.Fatalf("want is not valid JSON: %v", err)
			}
			if len(gotNorm) != len(wantNorm) {
				t.Fatalf("field count = %d, want %d: %s", len(gotNorm), len(wantNorm), got)
			}
			for k, v := range wantNorm {
				if gotNorm[k] != v {
					t.Errorf("field %q = %v, want %v", k, gotNorm[k], v)
				}
			}
		})
	}
}

// The registry wiring is the other half of the port: without the service
// kind and the per-model kind classification the embedding ids stay out of
// the LLM list and resolve on the embeddings lane.
func TestOllamaLocalEmbeddingCatalogWiring(t *testing.T) {
	cfg, ok := providers.ProviderRegistry["ollama-local"]
	if !ok {
		t.Fatal(`providers.ProviderRegistry["ollama-local"] is missing`)
	}
	hasEmbedding := false
	for _, kind := range cfg.ServiceKinds {
		if kind == "embedding" {
			hasEmbedding = true
		}
	}
	if !hasEmbedding {
		t.Fatalf("ollama-local ServiceKinds = %v, want an \"embedding\" entry", cfg.ServiceKinds)
	}

	embedding := 0
	for _, id := range providers.GetProviderModels("ollama-local") {
		if providers.GetProviderModelKind("ollama-local", id) == "embedding" {
			embedding++
		}
	}
	if embedding < 90 {
		t.Fatalf("ollama-local embedding-classified models = %d, want the 97-tag upstream catalog", embedding)
	}
	if got := providers.GetProviderModelKind("ollama-local", "nomic-embed-text"); got != "embedding" {
		t.Errorf("GetProviderModelKind(nomic-embed-text) = %q, want embedding", got)
	}
	if got := providers.GetProviderModelKind("ollama-local", "phonon"); got != "tts" {
		t.Errorf("GetProviderModelKind(phonon) = %q, want tts (unchanged)", got)
	}
}

func seedOllamaLocalEmbeddingConn(t *testing.T, database *sql.DB, data string) {
	t.Helper()
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-ollama-local-embed', 'ollama-local', 'none', 'Ollama Local Embeddings', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, data); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
}
