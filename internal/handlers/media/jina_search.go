package media

import (
	json "encoding/json/v2"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// Jina's search API (s.jina.ai) is a GET whose required parameter is the
// query itself, URL-escaped into the path: https://s.jina.ai/<query>?num=...
// Forwarding the POST-style JSON body earns nothing upstream. This mirrors
// upstream decolua/9router@132c3b417's buildJinaRequest, which maps
// query/max_results/domain_filter/search_type/country/language onto the path
// and query string; the request also carries X-Respond-With: no-content so
// the reader returns the search payload only (set by the two search forward
// paths next to the URL rewrite).
//
// The response is passed through untouched — results sit under data[] —
// so this file only shapes the request, exactly like brave_search.go and
// the specstream lane.

// jinaSearchParams maps the gateway's /v1/search JSON body onto Jina's GET
// path and query parameters. num defaults to 5 and is capped at 20 like
// upstream (defaultMaxResults/maxMaxResults of the jina search config).
func jinaSearchParams(targetURL string, body []byte) (string, error) {
	var req struct {
		Query        string   `json:"query"`
		Prompt       string   `json:"prompt"`
		MaxResults   int      `json:"max_results"`
		Country      string   `json:"country"`
		Language     string   `json:"language"`
		SearchType   string   `json:"search_type"`
		DomainFilter []string `json:"domain_filter"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return "", fmt.Errorf("invalid search request: %w", err)
	}
	// The sanitizer the other search lanes already use, so a query carrying
	// control characters is refused here with the same 400 instead of being
	// sent upstream.
	q := sanitizeSearchQuery(req.Query)
	if q == "" {
		q = sanitizeSearchQuery(req.Prompt)
	}
	if q == "" {
		return "", fmt.Errorf("missing query in search request")
	}
	num := req.MaxResults
	if num <= 0 {
		num = 5
	}
	if num > 20 {
		num = 20
	}
	u, err := url.Parse(targetURL)
	if err != nil {
		return "", fmt.Errorf("invalid search URL: %w", err)
	}
	// The query rides the path; u.String() escapes it. Keep only the query
	// string parameters jina documents (site repeats per included domain).
	u.Path = "/" + q
	params := u.Query()
	params.Set("num", strconv.Itoa(num))
	for _, d := range req.DomainFilter {
		if d = strings.TrimSpace(d); d != "" {
			params.Add("site", d)
		}
	}
	if req.SearchType == "news" {
		params.Set("type", "news")
	}
	if req.Country != "" {
		params.Set("gl", strings.ToLower(req.Country))
	}
	if req.Language != "" {
		params.Set("hl", req.Language)
	}
	u.RawQuery = params.Encode()
	return u.String(), nil
}
