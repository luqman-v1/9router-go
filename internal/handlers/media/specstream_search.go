package media

import (
	json "encoding/json/v2"
	"fmt"
	"net/url"
	"strconv"
)

// SpecStream's search API is a GET that reads its parameters from the query
// string (api.specstream.ai/v1/web-search), so the gateway's /v1/search JSON
// body is rebuilt into query parameters here, the same way braveSearchParams
// does for Brave, and no body is sent. The mapped parameters are q, num,
// country (ISO 3166-1 alpha-2), language (ISO 639-1) and speed, each under
// the name SpecStream's API defines. Other /v1/search fields (search_type,
// time_range, domain_filter) are not mapped and are not forwarded.
//
// Provider-specific request shaping lives behind this function and is called
// from the two search forward paths; nothing here alters response handling.
// The response is passed through as is: results sit under data.sources.

// specstreamSearchParams maps the gateway's /v1/search JSON body onto
// SpecStream's GET query parameters. num defaults to 10 (the page SpecStream
// prices as one call) and is capped at 20, the same cap the Brave lane keeps.
// speed=fast is always sent: the search results tier, about a second per call.
func specstreamSearchParams(targetURL string, body []byte) (string, error) {
	var req struct {
		Query      string `json:"query"`
		Prompt     string `json:"prompt"`
		MaxResults int    `json:"max_results"`
		Country    string `json:"country"`
		Language   string `json:"language"`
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
	num := req.MaxResults
	if num <= 0 {
		num = 10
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
	params.Set("speed", "fast")
	if req.Country != "" {
		params.Set("country", req.Country)
	}
	if req.Language != "" {
		params.Set("language", req.Language)
	}
	u.RawQuery = params.Encode()
	return u.String(), nil
}
