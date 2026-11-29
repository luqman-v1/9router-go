package dashboard

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// withSkillsSearcher points the package-level searcher at a fake GitHub and
// restores the production one afterwards.
func withSkillsSearcher(t *testing.T, apiBase string, hits *int) {
	t.Helper()
	prev := defaultSkillsSearcher
	defaultSkillsSearcher = &skillsSearcher{
		apiBase: apiBase,
		client:  &http.Client{},
		cache:   make(map[string]skillsCacheEntry),
	}
	if hits != nil {
		// Wrap the transport so the fake can count upstream hits without the
		// cache making the count lie.
		defaultSkillsSearcher.client = &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				*hits++
				return http.DefaultTransport.RoundTrip(req)
			}),
		}
	}
	t.Cleanup(func() { defaultSkillsSearcher = prev })
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func fakeSkillsGitHub(t *testing.T, status int, body string, hits *int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits != nil {
			*hits++
		}
		// The searcher must restrict the query to the agent-skills topic, or
		// the dashboard searches the whole of GitHub.
		if q := r.URL.Query().Get("q"); !strings.Contains(q, skillsTopic) {
			t.Errorf("search query %q lacks the %s topic filter", q, skillsTopic)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestHandleSkillsSearchNormalizesHits(t *testing.T) {
	body := `{"total_count":1,"items":[{"name":"rea","full_name":"morluto/rea","description":"Reverse engineer anything","html_url":"https://github.com/morluto/rea","stargazers_count":42,"owner":{"login":"morluto","avatar_url":"https://avatirs/x"}}]}`
	srv := fakeSkillsGitHub(t, http.StatusOK, body, nil)
	withSkillsSearcher(t, srv.URL, nil)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/skills/search?q=reverse", nil)
	(&DashboardHandler{}).HandleSkillsSearch(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status: got %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Query   string              `json:"query"`
		Results []SkillSearchResult `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if payload.Query != "reverse" || len(payload.Results) != 1 {
		t.Fatalf("payload: got %+v", payload)
	}
	got := payload.Results[0]
	if got.FullName != "morluto/rea" || got.Stars != 42 || got.Owner != "morluto" ||
		got.URL != "https://github.com/morluto/rea" || got.Avatar != "https://avatirs/x" {
		t.Fatalf("normalized hit: got %+v", got)
	}
}

func TestHandleSkillsSearchRejectsBadQueries(t *testing.T) {
	withSkillsSearcher(t, "http://127.0.0.1:1", nil)
	h := &DashboardHandler{}
	for _, tc := range []struct {
		name, url, want string
	}{
		{"missing q", "/api/skills/search", "q is required"},
		{"empty q", "/api/skills/search?q=%20%20", "q is required"},
		{"oversized q", "/api/skills/search?q=" + strings.Repeat("a", skillsQueryMaxLen+1), "at most"},
	} {
		rec := httptest.NewRecorder()
		h.HandleSkillsSearch(rec, httptest.NewRequest(http.MethodGet, tc.url, nil))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.want) {
			t.Fatalf("%s: got %d %s, want 400 containing %q", tc.name, rec.Code, rec.Body.String(), tc.want)
		}
	}

	rec := httptest.NewRecorder()
	h.HandleSkillsSearch(rec, httptest.NewRequest(http.MethodPost, "/api/skills/search", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: got %d, want 405", rec.Code)
	}
}

func TestHandleSkillsSearchSurfacesGitHubFailures(t *testing.T) {
	limited := fakeSkillsGitHub(t, http.StatusForbidden, `{"message":"rate limited"}`, nil)
	withSkillsSearcher(t, limited.URL, nil)
	rec := httptest.NewRecorder()
	(&DashboardHandler{}).HandleSkillsSearch(rec, httptest.NewRequest(http.MethodGet, "/api/skills/search?q=skills", nil))
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "rate limit") {
		t.Fatalf("403: got %d %s, want 502 naming the rate limit", rec.Code, rec.Body.String())
	}

	broken := fakeSkillsGitHub(t, http.StatusInternalServerError, `oops`, nil)
	withSkillsSearcher(t, broken.URL, nil)
	rec = httptest.NewRecorder()
	(&DashboardHandler{}).HandleSkillsSearch(rec, httptest.NewRequest(http.MethodGet, "/api/skills/search?q=skills", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("500: got %d, want 502", rec.Code)
	}
}

func TestSkillsSearchCachesPerQuery(t *testing.T) {
	hits := 0
	srv := fakeSkillsGitHub(t, http.StatusOK, `{"items":[]}`, nil)
	withSkillsSearcher(t, srv.URL, &hits)
	h := &DashboardHandler{}

	for i := 0; i < 3; i++ {
		rec := httptest.NewRecorder()
		h.HandleSkillsSearch(rec, httptest.NewRequest(http.MethodGet, "/api/skills/search?q=cache", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("search %d: got %d", i, rec.Code)
		}
	}
	if hits != 1 {
		t.Fatalf("upstream hits: got %d, want 1 (repeat queries must hit the cache)", hits)
	}

	// A different query is a different cache key.
	rec := httptest.NewRecorder()
	h.HandleSkillsSearch(rec, httptest.NewRequest(http.MethodGet, "/api/skills/search?q=other", nil))
	if hits != 2 {
		t.Fatalf("distinct query: got %d upstream hits, want 2", hits)
	}
}

func TestHandleSkillsFeaturedReturnsCuratedList(t *testing.T) {
	rec := httptest.NewRecorder()
	(&DashboardHandler{}).HandleSkillsFeatured(rec, httptest.NewRequest(http.MethodGet, "/api/skills/featured", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status: got %d", rec.Code)
	}
	var payload struct {
		Skills []FeaturedSkill `json:"skills"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(payload.Skills) < 5 {
		t.Fatalf("featured list too short: %d entries", len(payload.Skills))
	}
	for _, s := range payload.Skills {
		if s.Repo == "" || s.Install == "" || !strings.Contains(s.Repo, "/") {
			t.Fatalf("featured entry incomplete: %+v", s)
		}
	}
}

func TestSkillsSearchBuildsEncodedQuery(t *testing.T) {
	// A query with characters that are illegal raw in a URL must survive
	// encoding rather than truncating the request line.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("q"); !strings.Contains(got, "agent skills&more") {
			t.Errorf("decoded q = %q, want it to carry the full query", got)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{"items":[]}`)
	}))
	defer srv.Close()
	withSkillsSearcher(t, srv.URL, nil)

	rec := httptest.NewRecorder()
	(&DashboardHandler{}).HandleSkillsSearch(rec, httptest.NewRequest(http.MethodGet, "/api/skills/search?q=agent+skills%26more", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status: got %d, want 200: %s", rec.Code, rec.Body.String())
	}
}
