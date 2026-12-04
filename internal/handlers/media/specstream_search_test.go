package media

import (
	"database/sql"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/providers"
)

// seedSpecStreamConn seeds a specstream connection; the registry entry sends
// the key as Authorization: Bearer.
func seedSpecStreamConn(t *testing.T, database *sql.DB, apiKey string) {
	t.Helper()
	data, _ := json.Marshal(map[string]any{"apiKey": apiKey})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-specstream', 'specstream', 'apikey', 'SpecStream Test', 1, 1, ?, '2026-12-04T00:00:00Z', '2026-12-04T00:00:00Z')`, string(data)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
}

// pointSpecStreamAtTestServer aims the specstream registry entry at url and
// restores it when the test ends.
func pointSpecStreamAtTestServer(t *testing.T, url string) {
	t.Helper()
	specstream := providers.KnownProviders["specstream"]
	origSearchURL, origBaseURL := specstream.SearchURL, specstream.BaseURL
	specstream.SearchURL = url + "/v1/web-search"
	specstream.BaseURL = url + "/v1/web-search"
	providers.KnownProviders["specstream"] = specstream
	t.Cleanup(func() {
		specstream.SearchURL, specstream.BaseURL = origSearchURL, origBaseURL
		providers.KnownProviders["specstream"] = specstream
	})
}

func TestSpecStreamSearchParams_MapsQueryParams(t *testing.T) {
	cases := []struct {
		name string
		body string
		// wantPathQuery is the path+query the mapped URL must end with.
		wantPathQuery string
	}{
		{
			name:          "query and max_results",
			body:          `{"model":"specstream/search","query":"golang proxy","max_results":5}`,
			wantPathQuery: "/v1/web-search?num=5&q=golang+proxy&speed=fast",
		},
		{
			name:          "prompt used when query absent",
			body:          `{"query":"","prompt":"golang proxy"}`,
			wantPathQuery: "/v1/web-search?num=10&q=golang+proxy&speed=fast",
		},
		{
			name:          "num defaults to 10 when absent",
			body:          `{"query":"x"}`,
			wantPathQuery: "/v1/web-search?num=10&q=x&speed=fast",
		},
		{
			name:          "num capped at 20",
			body:          `{"query":"x","max_results":100}`,
			wantPathQuery: "/v1/web-search?num=20&q=x&speed=fast",
		},
		{
			name:          "country and language keep SpecStream's names",
			body:          `{"query":"x","country":"DE","language":"de"}`,
			wantPathQuery: "/v1/web-search?country=DE&language=de&num=10&q=x&speed=fast",
		},
		{
			name:          "fields outside the mapping are not forwarded",
			body:          `{"query":"x","search_type":"news","time_range":"week","domain_filter":["example.com"]}`,
			wantPathQuery: "/v1/web-search?num=10&q=x&speed=fast",
		},
		{
			name:          "whitespace collapsed",
			body:          "{\"query\":\"  a\\tb\\n \"}",
			wantPathQuery: "/v1/web-search?num=10&q=a+b&speed=fast",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := specstreamSearchParams("https://api.specstream.ai/v1/web-search", []byte(tc.body))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !strings.HasSuffix(got, tc.wantPathQuery) {
				t.Errorf("expected %q, got %q", tc.wantPathQuery, got)
			}
		})
	}
}

func TestSpecStreamSearchParams_RejectsUnusableQuery(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"missing query and prompt", `{"model":"specstream/search"}`},
		{"blank query with no prompt", `{"query":"   "}`},
		{"control characters only", "{\"query\":\"\\u0001\\u0002\"}"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := specstreamSearchParams("https://api.specstream.ai/v1/web-search", []byte(tc.body)); err == nil {
				t.Error("expected an error for an unusable query, got nil")
			}
		})
	}
}

func TestHandleSearch_SpecStreamSendsQueryParamsNoBody(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("expected GET, got %s", r.Method)
		}
		if r.URL.Path != "/v1/web-search" {
			t.Errorf("expected /v1/web-search, got %s", r.URL.Path)
		}
		q := r.URL.Query()
		if q.Get("q") != "golang proxy" || q.Get("num") != "5" || q.Get("speed") != "fast" {
			t.Errorf("expected q=golang proxy, num=5 and speed=fast, got %s", r.URL.RawQuery)
		}
		if len(q) != 3 {
			t.Errorf("expected exactly q, num and speed, got %s", r.URL.RawQuery)
		}
		if auth := r.Header.Get("Authorization"); auth != "Bearer specstream-test-key" {
			t.Errorf("expected Authorization Bearer specstream-test-key, got %q", auth)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		if len(body) != 0 {
			t.Errorf("expected empty body on GET, got %q", string(body))
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"data":{"sources":[{"title":"SpecStream","url":"https://example.com/specstream","snippet":"hit"}]}}`))
	}))
	defer upstream.Close()
	pointSpecStreamAtTestServer(t, upstream.URL)

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	seedSpecStreamConn(t, database, "specstream-test-key")

	handler := newTestMediaHandler(db.NewRepo(database))

	req := httptest.NewRequest("POST", "/v1/search", strings.NewReader(`{"model":"specstream/search","query":"golang proxy","max_results":5}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.HandleSearch(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "SpecStream") {
		t.Errorf("expected upstream payload passthrough, got %s", rec.Body.String())
	}
}

func TestHandleSearch_SpecStreamDirectErrorKeepsStatusAndBody(t *testing.T) {
	const payload = `{"error":{"code":"invalid_token","message":"bad key"}}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(payload))
	}))
	defer upstream.Close()
	pointSpecStreamAtTestServer(t, upstream.URL)

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	seedSpecStreamConn(t, database, "specstream-test-key")

	handler := newTestMediaHandler(db.NewRepo(database))

	req := httptest.NewRequest("POST", "/v1/search", strings.NewReader(`{"model":"specstream/search","query":"golang proxy"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.HandleSearch(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "bad key") {
		t.Errorf("expected the upstream error message, got %s", rec.Body.String())
	}
}

func TestHandleSearch_SpecStreamMissingQueryIsBadRequest(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("upstream must not be dialled when the query is unusable")
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	pointSpecStreamAtTestServer(t, upstream.URL)

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	seedSpecStreamConn(t, database, "specstream-test-key")

	handler := newTestMediaHandler(db.NewRepo(database))

	req := httptest.NewRequest("POST", "/v1/search", strings.NewReader(`{"model":"specstream/search"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.HandleSearch(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleSearch_SpecStreamInComboSendsQueryParams(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("expected GET, got %s", r.Method)
		}
		q := r.URL.Query()
		if q.Get("q") != "golang proxy" || q.Get("num") != "10" || q.Get("speed") != "fast" {
			t.Errorf("expected q=golang proxy, num=10 and speed=fast, got %s", r.URL.RawQuery)
		}
		if auth := r.Header.Get("Authorization"); auth != "Bearer specstream-test-key" {
			t.Errorf("expected Authorization Bearer specstream-test-key, got %q", auth)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		if len(body) != 0 {
			t.Errorf("expected empty body on GET, got %q", string(body))
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"data":{"sources":[]}}`))
	}))
	defer upstream.Close()
	pointSpecStreamAtTestServer(t, upstream.URL)

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	seedSpecStreamConn(t, database, "specstream-test-key")
	if _, err := database.Exec(`CREATE TABLE IF NOT EXISTS combos (
		id TEXT PRIMARY KEY,
		name TEXT UNIQUE NOT NULL,
		kind TEXT,
		models TEXT NOT NULL,
		strategy TEXT DEFAULT 'fallback',
		createdAt TEXT NOT NULL,
		updatedAt TEXT NOT NULL,
		matchRules TEXT DEFAULT '',
		customPrompt TEXT DEFAULT ''
	)`); err != nil {
		t.Fatalf("create combos table: %v", err)
	}
	repo := db.NewRepo(database)
	if err := repo.CreateCombo("search-combo", "search-combo", "webSearch", `["specstream/search"]`, "fallback", ""); err != nil {
		t.Fatalf("seed combo: %v", err)
	}

	handler := newTestMediaHandler(repo)

	req := httptest.NewRequest("POST", "/v1/search", strings.NewReader(`{"model":"search-combo","query":"golang proxy"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.HandleSearch(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}
