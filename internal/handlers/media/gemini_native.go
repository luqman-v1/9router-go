package media

import (
	"net/http"
	"strings"
)

func geminiNativeBase(baseURL string) string {
	return normalizeGeminiAPIRoot(baseURL)
}

const geminiNativeDefaultBase = "https://generativelanguage.googleapis.com/v1beta"

func geminiNativeBaseFrom(connBaseURL, cfgBaseURL string) string {
	for _, raw := range []string{connBaseURL, cfgBaseURL} {
		if root := geminiNativeBase(raw); root != "" {
			return root
		}
	}
	return geminiNativeDefaultBase
}

func normalizeGeminiAPIRoot(baseURL string) string {
	u := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if u == "" {
		return ""
	}
	scheme, rest, hasScheme := strings.Cut(u, "://")
	if !hasScheme {
		return ""
	}
	host, path, _ := strings.Cut(rest, "/")
	if host == "" {
		return ""
	}
	segments := splitPathSegments(path)
	// Keep everything up to (and including) the version segment: a relay may
	// prefix the API under /proxy/v1beta, and that prefix is part of its root.
	// The version itself is forced to v1beta (see doc): /v1/openai/* and
	// /v1beta/openai/v1/* probed 404 against the production host while the
	// native …/v1beta/models/… routes answered the invalid-key 400.
	prefix := "/v1beta"
	for i, seg := range segments {
		if !isGeminiVersionSegment(seg) {
			continue
		}
		kept := make([]string, i+1)
		copy(kept, segments[:i+1])
		kept[i] = "v1beta"
		prefix = "/" + strings.Join(kept, "/")
		break
	}
	return scheme + "://" + host + prefix
}

func splitPathSegments(path string) []string {
	var out []string
	for _, seg := range strings.Split(path, "/") {
		if seg != "" {
			out = append(out, seg)
		}
	}
	return out
}

func isGeminiVersionSegment(seg string) bool {
	rest, ok := strings.CutPrefix(seg, "v")
	if !ok || rest == "" {
		return false
	}
	digits := rest
	for _, suf := range []string{"beta", "alpha"} {
		digits = strings.TrimSuffix(digits, suf)
	}
	if digits == "" {
		return false
	}
	for _, c := range digits {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func geminiOpenAIEmbeddingsURL(baseURL string) string {
	root := geminiNativeBase(baseURL)
	if root == "" {
		root = geminiNativeDefaultBase
	}
	return root + "/openai/embeddings"
}

func stripGeminiProviderPrefix(model string) string {
	for _, p := range []string{"gemini/", "gm/"} {
		if strings.HasPrefix(model, p) {
			return strings.TrimPrefix(model, p)
		}
	}
	return model
}

func setGeminiNativeAuth(header http.Header, apiKey string) {
	header.Set("x-goog-api-key", apiKey)
}
