package dashboard

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	json "encoding/json/v2"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
)

// readLimited reads at most n bytes of a response body. GitHub's search
// response is small, but the read is bounded anyway so a hostile or broken
// endpoint cannot stream into the gateway's memory.
func readLimited(r io.Reader, n int64) []byte {
	body, _ := io.ReadAll(io.LimitReader(r, n))
	return body
}

// Live agent-skills search.
//
// GET /api/skills/search?q=<query> queries GitHub's repository search restricted
// to the topic:agent-skills ecosystem — the same "live GitHub skills search over
// 37,000+ skills" surface 9router-rust markets in its skills tab. The gateway
// already ships a static catalog of its own skills (web/src/components/
// SkillsView.svelte); this endpoint is the discovery half, and a static
// featured list covers the cold-start case where an operator has no query yet.
//
// GitHub's anonymous search quota is ten requests a minute, which a dashboard
// can burn through by accident, so results are cached per query for a minute and
// a configured token (GITHUB_TOKEN, the same setting the jailbreak importer
// reads) lifts the quota to 5,000 an hour.

// skillsSearchTimeout bounds one GitHub round trip. A search that outlives the
// operator's patience is a failure, not a slow success.
const skillsSearchTimeout = 5 * time.Second

// skillsSearchCacheTTL keeps a query's results warm for a minute.
const skillsSearchCacheTTL = time.Minute

// skillsSearchCacheMax bounds the cache; queries are operator-driven but the
// map is keyed by arbitrary input, so it cannot grow forever (AGENTS.md §4.G).
const skillsSearchCacheMax = 128

// skillsQueryMaxLen caps the query: the search box is a discovery aid, and an
// unbounded string is a smuggling vector for garbage into a third-party API.
const skillsQueryMaxLen = 64

// skillsPerPage is how many results one search returns.
const skillsPerPage = 20

// skillsTopic is the GitHub topic the agent-skills ecosystem indexes under.
const skillsTopic = "topic:agent-skills"

// SkillSearchResult is one normalized search hit. Only these fields are passed
// through from GitHub's response — the raw item carries far more, and none of
// it is the dashboard's business.
type SkillSearchResult struct {
	Name        string `json:"name"`
	FullName    string `json:"fullName"`
	Description string `json:"description"`
	URL         string `json:"url"`
	Stars       int    `json:"stars"`
	Owner       string `json:"owner"`
	Avatar      string `json:"avatar"`
}

// FeaturedSkill is one entry of the curated cold-start list, with the install
// command its README documents.
type FeaturedSkill struct {
	Name    string `json:"name"`
	Repo    string `json:"repo"`
	Why     string `json:"why"`
	Install string `json:"install"`
}

type skillsSearcher struct {
	apiBase string
	token   string
	client  *http.Client

	mu    sync.Mutex
	cache map[string]skillsCacheEntry
}

type skillsCacheEntry struct {
	results []SkillSearchResult
	fetched time.Time
}

// featuredSkills is the curated list, sourced from 9router-rust's agent-skills
// catalog table. Star counts are deliberately absent: they were a scraped,
// unverifiable figure in that README, and a number this gateway cannot check is
// worse than no number.
var featuredSkills = []FeaturedSkill{
	{Name: "Anthropic Official Skills", Repo: "anthropics/skills", Why: "Core & tool use", Install: "claude skill add anthropics/skills"},
	{Name: "REA (Reverse Engineer Anything)", Repo: "morluto/rea", Why: "Reverse engineering", Install: "npx skills add morluto/rea"},
	{Name: "Ponytail (Lazy Senior Dev)", Repo: "DietrichGebert/ponytail", Why: "Engineering & minimalism", Install: "npx skills add DietrichGebert/ponytail"},
	{Name: "Production Engineering Skills", Repo: "addyosmani/agent-skills", Why: "Architecture & testing", Install: "npx skills add addyosmani/agent-skills"},
	{Name: "Open Design Workspace", Repo: "nexu-io/open-design", Why: "Design & UI/UX", Install: "npx skills add nexu-io/open-design"},
	{Name: "Taste & Art Direction", Repo: "Leonxlnx/taste-skill", Why: "Design & taste", Install: "npx skills add Leonxlnx/taste-skill"},
	{Name: "Archify Diagrams", Repo: "tt-a1i/archify", Why: "Diagram & architecture", Install: "npx skills add tt-a1i/archify"},
	{Name: "Awesome Claude Skills", Repo: "ComposioHQ/awesome-claude-skills", Why: "Claude & tooling", Install: "npx skills add ComposioHQ/awesome-claude-skills"},
}

var defaultSkillsSearcher = newSkillsSearcher()

// newSkillsSearcher builds the production searcher. The API base and token
// follow the jailbreak importer's convention: GITHUB_API_MIRROR for networks
// that cannot reach api.github.com, GITHUB_TOKEN for the anonymous quota.
func newSkillsSearcher() *skillsSearcher {
	base := "https://api.github.com"
	if mirror := strings.TrimSpace(os.Getenv("GITHUB_API_MIRROR")); mirror != "" {
		base = strings.TrimSuffix(mirror, "/")
	}
	return &skillsSearcher{
		apiBase: base,
		token:   strings.TrimSpace(os.Getenv("GITHUB_TOKEN")),
		client:  &http.Client{Timeout: skillsSearchTimeout},
		cache:   make(map[string]skillsCacheEntry),
	}
}

// HandleSkillsSearch serves GET /api/skills/search?q=<query>.
//
// GET /api/skills/search?q=
//
// A missing or oversized query is a 400 rather than a forwarded empty search;
// GitHub answering such a query with its default listing would look like
// "no results for skills" to the operator.
func (h *DashboardHandler) HandleSkillsSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		handlerutil.WriteJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "q is required")
		return
	}
	if len(q) > skillsQueryMaxLen {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, fmt.Sprintf("q must be at most %d characters", skillsQueryMaxLen))
		return
	}
	results, err := defaultSkillsSearcher.search(r.Context(), q)
	if err != nil {
		log.Warn("skills", "search failed", "q", q, "error", err)
		handlerutil.WriteJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"query": q, "results": results})
}

// HandleSkillsFeatured serves GET /api/skills/featured — the curated list.
func (h *DashboardHandler) HandleSkillsFeatured(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		handlerutil.WriteJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"skills": featuredSkills})
}

// search queries GitHub for the agent-skills topic, serving a warm cache entry
// when one is fresh.
func (s *skillsSearcher) search(ctx context.Context, q string) ([]SkillSearchResult, error) {
	key := strings.ToLower(q)
	if results, ok := s.cached(key); ok {
		return results, nil
	}

	params := url.Values{}
	params.Set("q", skillsTopic+" "+q)
	params.Set("sort", "stars")
	params.Set("order", "desc")
	params.Set("per_page", fmt.Sprint(skillsPerPage))
	endpoint := s.apiBase + "/search/repositories?" + params.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("skills search: build request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if s.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.token)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("skills search: github unreachable: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusForbidden {
		// The anonymous search quota is ten a minute; say so instead of
		// reporting an empty catalog the operator cannot distinguish from
		// "nothing exists".
		return nil, fmt.Errorf("github search rate limit reached — set GITHUB_TOKEN to raise it")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("github search answered %d", resp.StatusCode)
	}

	var payload struct {
		Items []struct {
			Name        string `json:"name"`
			FullName    string `json:"full_name"`
			Description string `json:"description"`
			HTMLURL     string `json:"html_url"`
			Stargazers  int    `json:"stargazers_count"`
			Owner       struct {
				Login  string `json:"login"`
				Avatar string `json:"avatar_url"`
			} `json:"owner"`
		} `json:"items"`
	}
	if err := json.Unmarshal(readLimited(resp.Body, 1<<20), &payload); err != nil {
		return nil, fmt.Errorf("skills search: bad github payload: %w", err)
	}

	results := make([]SkillSearchResult, 0, len(payload.Items))
	for _, item := range payload.Items {
		results = append(results, SkillSearchResult{
			Name:        item.Name,
			FullName:    item.FullName,
			Description: item.Description,
			URL:         item.HTMLURL,
			Stars:       item.Stargazers,
			Owner:       item.Owner.Login,
			Avatar:      item.Owner.Avatar,
		})
	}
	s.store(key, results)
	return results, nil
}

func (s *skillsSearcher) cached(key string) ([]SkillSearchResult, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.cache[key]
	if !ok || time.Since(entry.fetched) > skillsSearchCacheTTL {
		return nil, false
	}
	return entry.results, true
}

func (s *skillsSearcher) store(key string, results []SkillSearchResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.cache) >= skillsSearchCacheMax {
		// Drop the whole cache rather than tracking LRU order: a full sweep is
		// 128 entries at worst and the next search repopulates what it needs.
		s.cache = make(map[string]skillsCacheEntry, skillsSearchCacheMax)
	}
	s.cache[key] = skillsCacheEntry{results: results, fetched: time.Now()}
}
