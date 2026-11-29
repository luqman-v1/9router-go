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

// seedBraveConn seeds a brave-search connection with a raw auth header,
// matching the registry entry (X-Subscription-Token, raw).
func seedBraveConn(t *testing.T, database *sql.DB, apiKey string) {
	t.Helper()
	data, _ := json.Marshal(map[string]any{"apiKey": apiKey})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-brave', 'brave-search', 'apikey', 'Brave Test', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, string(data)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
}

// pointBraveAtTestServer aims the brave-search registry entry at url and
// restores it when the test ends.
func pointBraveAtTestServer(t *testing.T, url string) {
	t.Helper()
	brave := providers.KnownProviders["brave-search"]
	origSearchURL, origBaseURL := brave.SearchURL, brave.BaseURL
	brave.SearchURL = url + "/res/v1/web/search"
	brave.BaseURL = url
	providers.KnownProviders["brave-search"] = brave
	t.Cleanup(func() {
		brave.SearchURL, brave.BaseURL = origSearchURL, origBaseURL
		providers.KnownProviders["brave-search"] = brave
	})
}

func TestBraveSearchParams_MapsQueryParams(t *testing.T) {
	cases := []struct {
		name string
		body string
		// wantPathQuery is the path+query the mapped URL must end with.
		wantPathQuery string
	}{
		{
			name:          "query and max_results",
			body:          `{"model":"brave/search","query":"golang proxy","max_results":5}`,
			wantPathQuery: "/web/search?count=5&q=golang+proxy",
		},
		{
			name:          "prompt used when query absent",
			body:          `{"query":"","prompt":"golang proxy"}`,
			wantPathQuery: "/web/search?count=5&q=golang+proxy",
		},
		{
			name:          "count defaults to 5 when absent",
			body:          `{"query":"x"}`,
			wantPathQuery: "/web/search?count=5&q=x",
		},
		{
			name:          "count capped at 20",
			body:          `{"query":"x","max_results":100}`,
			wantPathQuery: "/web/search?count=20&q=x",
		},
		{
			name:          "country and language map to Brave names",
			body:          `{"query":"x","country":"US","language":"en"}`,
			wantPathQuery: "/web/search?count=5&country=US&q=x&search_lang=en",
		},
		{
			name:          "search_type news switches endpoint",
			body:          `{"query":"x","search_type":"news"}`,
			wantPathQuery: "/news/search?count=5&q=x",
		},
		{
			name:          "whitespace collapsed",
			body:          "{\"query\":\"  a\\tb\\n \"}",
			wantPathQuery: "/web/search?count=5&q=a+b",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := braveSearchParams("https://api.search.brave.com/res/v1/web/search", []byte(tc.body))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !strings.HasSuffix(got, tc.wantPathQuery) {
				t.Errorf("expected %q, got %q", tc.wantPathQuery, got)
			}
		})
	}
}

func TestBraveSearchParams_RejectsUnusableQuery(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"missing query and prompt", `{"model":"brave/search"}`},
		{"blank query with no prompt", `{"query":"   "}`},
		{"control characters only", "{\"query\":\"\\u0001\\u0002\"}"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := braveSearchParams("https://api.search.brave.com/res/v1/web/search", []byte(tc.body)); err == nil {
				t.Error("expected an error for an unusable query, got nil")
			}
		})
	}
}

func TestHandleSearch_BraveSendsQueryParamsNoBody(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("expected GET, got %s", r.Method)
		}
		q := r.URL.Query()
		if q.Get("q") != "golang proxy" || q.Get("count") != "5" {
			t.Errorf("expected q=golang proxy and count=5, got %s", r.URL.RawQuery)
		}
		if len(q) != 2 {
			t.Errorf("expected exactly q and count, got %s", r.URL.RawQuery)
		}
		if auth := r.Header.Get("X-Subscription-Token"); auth != "brave-test-key" {
			t.Errorf("expected X-Subscription-Token brave-test-key, got %q", auth)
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
		w.Write([]byte(`{"web":{"results":[{"title":"Brave","url":"https://example.com/brave","description":"hit","page_age":"2026-11-29"}]}}`))
	}))
	defer upstream.Close()
	pointBraveAtTestServer(t, upstream.URL)

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	seedBraveConn(t, database, "brave-test-key")

	handler := newTestMediaHandler(db.NewRepo(database))

	req := httptest.NewRequest("POST", "/v1/search", strings.NewReader(`{"model":"brave-search/search","query":"golang proxy","max_results":5}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.HandleSearch(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Brave") {
		t.Errorf("expected upstream payload passthrough, got %s", rec.Body.String())
	}
}

func TestHandleSearch_BraveMissingQueryIsBadRequest(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("upstream must not be dialled when the query is unusable")
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	pointBraveAtTestServer(t, upstream.URL)

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	seedBraveConn(t, database, "brave-test-key")

	handler := newTestMediaHandler(db.NewRepo(database))

	req := httptest.NewRequest("POST", "/v1/search", strings.NewReader(`{"model":"brave-search/search"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.HandleSearch(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleSearch_BraveInComboSendsQueryParams(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("expected GET, got %s", r.Method)
		}
		if r.URL.Query().Get("q") != "golang proxy" {
			t.Errorf("expected q=golang proxy, got %q", r.URL.Query().Get("q"))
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
		w.Write([]byte(`{"web":{"results":[]}}`))
	}))
	defer upstream.Close()
	pointBraveAtTestServer(t, upstream.URL)

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	seedBraveConn(t, database, "brave-test-key")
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
	if err := repo.CreateCombo("search-combo", "search-combo", "webSearch", `["brave-search/search"]`, "fallback", ""); err != nil {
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
