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

func readLimited(r io.Reader, n int64) []byte {
	body, _ := io.ReadAll(io.LimitReader(r, n))
	return body
}

const skillsSearchTimeout = 5 * time.Second

const skillsSearchCacheTTL = time.Minute

const skillsSearchCacheMax = 128

const skillsQueryMaxLen = 64

const skillsPerPage = 20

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

func (h *DashboardHandler) HandleSkillsFeatured(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		handlerutil.WriteJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"skills": featuredSkills})
}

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
