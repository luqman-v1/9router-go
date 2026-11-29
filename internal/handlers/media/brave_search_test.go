package media

import (
	"database/sql"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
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

func TestBraveSearchParams_MapsQueryParams(t *testing.T) {
	cases := []struct {
		name   string
		body   string
		want   map[string]string
		reject string
	}{
		{
			name: "query and max_results",
			body: `{"model":"brave/search","query":"golang proxy","max_results":5}`,
			want: map[string]string{"q": "golang proxy", "count": "5"},
		},
		{
			name: "prompt used when query absent",
			body: `{"query":"","prompt":"golang proxy"}`,
			want: map[string]string{"q": "golang proxy"},
		},
		{
			name: "count defaults to 5 and caps at 20",
			body: `{"query":"x"}`,
			want: map[string]string{"q": "x", "count": "5"},
		},
		{
			name:   "count capped above 20",
			body:   `{"query":"x","max_results":100}`,
			want:   map[string]string{"count": "20"},
			reject: "count=100",
		},
		{
			name: "country and language map to Brave names",
			body: `{"query":"x","country":"US","language":"en"}`,
			want: map[string]string{"country": "US", "search_lang": "en"},
		},
		{
			name: "search_type news switches endpoint",
			body: `{"query":"x","search_type":"news"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target := "https://api.search.brave.com/res/v1/web/search"
			got, err := braveSearchParams(target, []byte(tc.body))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			u, err := url.Parse(got)
			if err != nil {
				t.Fatalf("parse result: %v", err)
			}
			q := u.Query()
			for k, v := range tc.want {
				if q.Get(k) != v {
					t.Errorf("expected %s=%s, got %s", k, v, q.Get(k))
				}
			}
			if tc.reject != "" && q.Encode() == tc.reject {
				t.Errorf("unexpected raw query %s", tc.reject)
			}
			if strings.Contains(tc.name, "news") && !strings.HasSuffix(u.Path, "/news/search") {
				t.Errorf("expected /news/search path, got %s", u.Path)
			}
		})
	}
}

func TestBraveSearchParams_RejectsMissingQuery(t *testing.T) {
	if _, err := braveSearchParams("https://api.search.brave.com/res/v1/web/search", []byte(`{"model":"brave/search"}`)); err == nil {
		t.Error("expected error for missing query, got nil")
	}
}

func TestHandleSearch_BraveSendsQueryParamsNoBody(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("expected GET, got %s", r.Method)
		}
		q := r.URL.Query()
		if q.Get("q") != "golang proxy" {
			t.Errorf("expected q=golang proxy, got %q (raw %s)", q.Get("q"), r.URL.RawQuery)
		}
		if q.Get("count") != "5" {
			t.Errorf("expected count=5, got %q", q.Get("count"))
		}
		if len(q) != 2 {
			t.Errorf("expected exactly q and count, got %s", r.URL.RawQuery)
		}
		if auth := r.Header.Get("X-Subscription-Token"); auth != "brave-test-key" {
			t.Errorf("expected X-Subscription-Token brave-test-key, got %q", auth)
		}
		body, _ := readAll(r)
		if len(body) != 0 {
			t.Errorf("expected empty body on GET, got %q", string(body))
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"web":{"results":[{"title":"Brave","url":"https://example.com/brave","description":"hit","page_age":"2026-11-29"}]}}`))
	}))
	defer upstream.Close()

	brave := providers.KnownProviders["brave-search"]
	origSearchURL := brave.SearchURL
	origBaseURL := brave.BaseURL
	brave.SearchURL = upstream.URL + "/res/v1/web/search"
	brave.BaseURL = upstream.URL
	providers.KnownProviders["brave-search"] = brave
	defer func() {
		brave.SearchURL = origSearchURL
		brave.BaseURL = origBaseURL
		providers.KnownProviders["brave-search"] = brave
	}()

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	seedBraveConn(t, database, "brave-test-key")

	repo := db.NewRepo(database)
	handler := newTestMediaHandler(repo)

	body := `{"model":"brave-search/search","query":"golang proxy","max_results":5}`
	req := httptest.NewRequest("POST", "/v1/search", strings.NewReader(body))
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

func TestHandleSearch_BraveOverrideInComboSendsQueryParams(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("expected GET, got %s", r.Method)
		}
		if r.URL.Query().Get("q") != "golang proxy" {
			t.Errorf("expected q=golang proxy, got %q", r.URL.Query().Get("q"))
		}
		body, _ := readAll(r)
		if len(body) != 0 {
			t.Errorf("expected empty body on GET, got %q", string(body))
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"web":{"results":[]}}`))
	}))
	defer upstream.Close()

	brave := providers.KnownProviders["brave-search"]
	origSearchURL := brave.SearchURL
	origBaseURL := brave.BaseURL
	brave.SearchURL = upstream.URL + "/res/v1/web/search"
	brave.BaseURL = upstream.URL
	providers.KnownProviders["brave-search"] = brave
	defer func() {
		brave.SearchURL = origSearchURL
		brave.BaseURL = origBaseURL
		providers.KnownProviders["brave-search"] = brave
	}()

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

	body := `{"model":"search-combo","query":"golang proxy"}`
	req := httptest.NewRequest("POST", "/v1/search", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.HandleSearch(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func readAll(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	buf := make([]byte, 0, 64)
	tmp := make([]byte, 32)
	for {
		n, err := r.Body.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			if err.Error() == "EOF" {
				return buf, nil
			}
			return buf, nil
		}
	}
}
