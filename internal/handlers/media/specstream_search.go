package media

import (
	json "encoding/json/v2"
	"fmt"
	"net/url"
	"strconv"
)

// SpecStream's web search is a GET that reads its parameters from the query
// string, not from a JSON body: api.specstream.ai/v1/web-search?q=...&num=...
// &speed=fast. Forwarding the JSON body the gateway builds for POST-style
// providers leaves the request unreadable upstream, so this maps the body onto
// the query string the way the Brave lane does and sends no body.
//
// The response is passed through untouched — results sit under data.sources —
// so this file only shapes the request, exactly like brave_search.go.

// specstreamSearchParams maps the gateway's /v1/search JSON body onto
// SpecStream's GET query parameters.
//
// Two differences from the Brave lane, both from SpecStream's own contract:
//   - the result count is `num`, not `count`, and is capped at 20 like the
//     other search providers;
//   - `speed` is SpecStream's own knob, forwarded when the body carries one.
//
// country and language are NOT forwarded: SpecStream's API does not accept
// them, and an unknown parameter is refused upstream rather than ignored.
func specstreamSearchParams(targetURL string, body []byte) (string, error) {
	var req struct {
		Query      string `json:"query"`
		Prompt     string `json:"prompt"`
		MaxResults int    `json:"max_results"`
		Speed      string `json:"speed"`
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
	params := u.Query()
	params.Set("q", q)
	params.Set("num", strconv.Itoa(num))
	if speed := sanitizeSearchQuery(req.Speed); speed != "" {
		params.Set("speed", speed)
	}
	u.RawQuery = params.Encode()
	return u.String(), nil
}
