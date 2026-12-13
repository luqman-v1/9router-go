package media

import (
	json "encoding/json/v2"
	"fmt"
	"net/url"
	"strconv"
)

// Desearch's web search is a GET that reads its parameters from the query
// string, not from a JSON body: api.desearch.ai/web?query=...&start=...
// Forwarding the JSON body the gateway builds for POST-style providers leaves
// the request unreadable upstream, so this maps the body onto the query string
// the way the Brave and SpecStream lanes do and sends no body. The response is
// passed through untouched (results sit under data[]) — this file only shapes
// the request.
//
// Upstream contract (decolua/9router 99cbcc8a, buildDesearchRequest): the
// result offset is `start`, an integer between 0 and 100, and nothing else is
// forwarded — no max_results knob exists on this provider.

func desearchSearchParams(targetURL string, body []byte) (string, error) {
	var req struct {
		Query  string `json:"query"`
		Prompt string `json:"prompt"`
		Offset *int   `json:"offset"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return "", fmt.Errorf("invalid search request: %w", err)
	}
	q := sanitizeSearchQuery(req.Query)
	if q == "" {
		q = sanitizeSearchQuery(req.Prompt)
	}
	if q == "" {
		return "", fmt.Errorf("missing query in search request")
	}
	u, err := url.Parse(targetURL)
	if err != nil {
		return "", fmt.Errorf("invalid search URL: %w", err)
	}
	params := u.Query()
	params.Set("query", q)
	if req.Offset != nil {
		if *req.Offset < 0 || *req.Offset > 100 {
			return "", fmt.Errorf("Desearch search offset must be an integer between 0 and 100")
		}
		params.Set("start", strconv.Itoa(*req.Offset))
	}
	u.RawQuery = params.Encode()
	return u.String(), nil
}
