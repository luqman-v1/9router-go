package media

import (
	json "encoding/json/v2"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// Brave's search API is a GET that reads its parameters from the query
// string, not from a JSON body: api.search.brave.com/res/v1/web/search
// answers 422 "missing required parameter q" when the gateway forwards the
// body it built for POST-style providers. This mirrors the builder that
// ships in open-sse/handlers/search/callers.js (buildBraveRequest), which
// maps query/max_results/country/language/search_type there.
//
// Provider-specific request shaping lives behind this function and is called
// from the two search forward paths; nothing here alters response handling.

// braveSearchEndpoint swaps the web search path for the news path, matching
// upstream's endpoint switch on search_type=news.
// shortcut: the switch only fires on a path ending in /web/search, so a
// per-connection baseUrl override that points somewhere else keeps its own
// path and always serves web results. Upgrade only if a custom Brave base
// ever needs news.
func braveSearchEndpoint(path, searchType string) string {
	if searchType != "news" {
		return path
	}
	if strings.HasSuffix(path, "/web/search") {
		return strings.TrimSuffix(path, "/web/search") + "/news/search"
	}
	return path
}

// braveSearchParams maps the gateway's /v1/search JSON body onto Brave's GET
// query parameters. count defaults to 5 and is capped at 20 like upstream
// (defaultMaxResults/maxMaxResults of the brave-search registry entry).
func braveSearchParams(targetURL string, body []byte) (string, error) {
	var req struct {
		Query      string `json:"query"`
		Prompt     string `json:"prompt"`
		MaxResults int    `json:"max_results"`
		Country    string `json:"country"`
		Language   string `json:"language"`
		SearchType string `json:"search_type"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return "", fmt.Errorf("invalid search request: %w", err)
	}
	// The sanitizer the other search lanes already use, so a query carrying
	// control characters is refused here with the same 400 instead of being
	// sent upstream (upstream sanitizeQuery rejects it the same way).
	q := sanitizeSearchQuery(req.Query)
	if q == "" {
		q = sanitizeSearchQuery(req.Prompt)
	}
	if q == "" {
		return "", fmt.Errorf("missing query in search request")
	}
	count := req.MaxResults
	if count <= 0 {
		count = 5
	}
	if count > 20 {
		count = 20
	}
	u, err := url.Parse(targetURL)
	if err != nil {
		return "", fmt.Errorf("invalid search URL: %w", err)
	}
	u.Path = braveSearchEndpoint(u.Path, req.SearchType)
	params := u.Query()
	params.Set("q", q)
	params.Set("count", strconv.Itoa(count))
	if req.Country != "" {
		params.Set("country", req.Country)
	}
	if req.Language != "" {
		params.Set("search_lang", req.Language)
	}
	u.RawQuery = params.Encode()
	return u.String(), nil
}
