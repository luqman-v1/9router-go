package executor

import (
	"sort"
	"strings"

	fhttp "github.com/bogdanfinn/fhttp"
)

const (
	// geminiWebSecCHUA is the Chrome client hint the UA string names. The two
	// have to agree: a UA claiming Chrome 150 next to a hint naming Chrome 131
	// is a stronger signal than either alone.
	geminiWebSecCHUA = `"Not;A=Brand";v="8", "Chromium";v="150", "Google Chrome";v="150"`
	// geminiWebSecCHUAPlatform tracks the UA's own platform token. It is a
	// constant rather than runtime OS detection because the UA above is.
	geminiWebSecCHUAPlatform = `"Linux"`
)

var geminiWebNavigationOrder = []string{
	"sec-ch-ua",
	"sec-ch-ua-mobile",
	"sec-ch-ua-platform",
	"upgrade-insecure-requests",
	"user-agent",
	"accept",
	"sec-fetch-site",
	"sec-fetch-mode",
	"sec-fetch-user",
	"sec-fetch-dest",
	"referer",
	"accept-encoding",
	"accept-language",
	"cookie",
	"priority",
}

var geminiWebCORSOrder = []string{
	"sec-ch-ua",
	"x-same-domain",
	"sec-ch-ua-mobile",
	"user-agent",
	"content-type",
	"x-goog-authuser",
	"x-goog-ext-525001261-jspb",
	"x-goog-ext-525005358-jspb",
	"x-goog-ext-73010989-jspb",
	"x-goog-ext-73010990-jspb",
	"x-tenant-id",
	"push-id",
	"x-client-pctx",
	"x-goog-upload-command",
	"x-goog-upload-protocol",
	"x-goog-upload-header-content-length",
	"x-goog-upload-offset",
	"authorization",
	"sec-ch-ua-platform",
	"accept",
	"origin",
	"sec-fetch-site",
	"sec-fetch-mode",
	"sec-fetch-dest",
	"referer",
	"accept-encoding",
	"accept-language",
	"cookie",
	"priority",
}

func geminiWebNavigationValues(origin, cookie string) map[string]string {
	values := map[string]string{
		"user-agent":                geminiWebUserAgent,
		"accept":                    "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8",
		"accept-language":           "en-US,en;q=0.9",
		"sec-ch-ua":                 geminiWebSecCHUA,
		"sec-ch-ua-mobile":          "?0",
		"sec-ch-ua-platform":        geminiWebSecCHUAPlatform,
		"upgrade-insecure-requests": "1",
		"sec-fetch-site":            "none",
		"sec-fetch-mode":            "navigate",
		"sec-fetch-user":            "?1",
		"sec-fetch-dest":            "document",
		"priority":                  "u=0, i",
		"referer":                   origin + "/",
		"cookie":                    cookie,
	}
	return values
}

func geminiWebCORSValues(origin, referer string) map[string]string {
	return map[string]string{
		"user-agent":         geminiWebUserAgent,
		"sec-ch-ua":          geminiWebSecCHUA,
		"sec-ch-ua-mobile":   "?0",
		"sec-ch-ua-platform": geminiWebSecCHUAPlatform,
		"x-same-domain":      "1",
		"accept":             "*/*",
		"origin":             origin,
		"sec-fetch-site":     "same-origin",
		"sec-fetch-mode":     "cors",
		"sec-fetch-dest":     "empty",
		"referer":            referer,
		"accept-language":    "en-US,en;q=0.9",
		"priority":           "u=1, i",
	}
}

func geminiWebSetOrdered(header fhttp.Header, order []string, values map[string]string) {
	for _, name := range order {
		value, ok := values[name]
		if !ok || strings.TrimSpace(value) == "" {
			continue
		}
		header.Append(name, value)
	}
	// Anything the caller supplied that the known order does not name still has
	// to be sent, appended after the ordered set: dropping a header because it is
	// unfamiliar would silently discard request-specific fields.
	named := make(map[string]bool, len(order))
	for _, name := range order {
		named[name] = true
	}
	extra := make([]string, 0, len(values))
	for name := range values {
		if !named[name] {
			extra = append(extra, name)
		}
	}
	sort.Strings(extra)
	for _, name := range extra {
		if strings.TrimSpace(values[name]) == "" {
			continue
		}
		header.Append(name, values[name])
	}
}

var geminiWebPseudoHeaderOrder = []string{":method", ":authority", ":scheme", ":path"}
