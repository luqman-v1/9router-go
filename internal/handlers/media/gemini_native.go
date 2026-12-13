package media

import (
	"net/http"
	"strings"
)

// Gemini's native REST surface (generateContent, embedContent) lives under
// /v1beta on generativelanguage.googleapis.com and authenticates with the
// x-goog-api-key header. The provider's chat BaseURL is the OpenAI-compatible
// spelling of the same host (…/v1beta/openai/chat/completions), and a
// connection's stored baseUrl can carry any of its spellings: a bare host, /v1,
// /v1beta, /v1beta/openai, either lane suffix, or the URL the chat lane
// completed for it (/v1/chat/completions, /v1beta/chat/completions). Suffix
// trimming alone left the native lane dialling paths Google never served
// (/models/…, /v1/models/…, …/embeddings/models/…, …/openai/v1/…), which
// answer 404 — a route that does not exist — while the same key on the
// correctly spelled native route answers 400 API_KEY_INVALID with the
// x-goog-api-key header and 401 with a Bearer token the native surface does
// not accept as an API key. Verified live against the production host with a
// deliberately invalid key: route existence is readable from that split.
//
// geminiNativeBase normalises every stored spelling to the native root
// …/v1beta. An empty result means "no usable base" and the caller falls back
// to geminiNativeDefaultBase.
func geminiNativeBase(baseURL string) string {
	return normalizeGeminiAPIRoot(baseURL)
}

// geminiNativeDefaultBase is the production native root (the same root
// geminiLiveRESTBase derives its …/models from).
const geminiNativeDefaultBase = "https://generativelanguage.googleapis.com/v1beta"

// geminiNativeBaseFrom resolves a connection's effective native root from its
// stored baseUrl, falling back to the registry chat base and then the
// production default. connBaseURL is the raw stored override (may be empty);
// cfgBaseURL is the registry OpenAI-compatible chat base.
func geminiNativeBaseFrom(connBaseURL, cfgBaseURL string) string {
	for _, raw := range []string{connBaseURL, cfgBaseURL} {
		if root := geminiNativeBase(raw); root != "" {
			return root
		}
	}
	return geminiNativeDefaultBase
}

// normalizeGeminiAPIRoot reduces any Gemini spelling to its …/v1beta root.
// The caller is always the Gemini lane, so the version segment is forced to
// v1beta regardless of host — a relay fronting Gemini mirrors the native
// shape under v1beta, and a stored spelling on /v1 (the chat lane's host-only
// completion to /v1/chat/completions) names a version neither Google nor a
// Gemini-mirroring relay serves natively. A path prefix before the version
// segment (a relay under /proxy) is kept. A URL whose path names no version
// segment at all keeps just scheme+authority and gains /v1beta, the same
// completion the chat lane applies to a bare host.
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

// isGeminiVersionSegment reports whether a path segment is only an API
// version (v1, v1beta, v2beta1, …), mirroring the chat lane's isVersionPrefix
// rule so both lanes agree on what a version segment is.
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

// geminiOpenAIEmbeddingsURL resolves the OpenAI-compatible embeddings lane
// (…/v1beta/openai/embeddings) from any stored Gemini spelling. The native
// embedContent route is a different body shape, so embeddings stay on the
// OpenAI-compatible surface the existing dimensions mapping was written for.
func geminiOpenAIEmbeddingsURL(baseURL string) string {
	root := geminiNativeBase(baseURL)
	if root == "" {
		root = geminiNativeDefaultBase
	}
	return root + "/openai/embeddings"
}

// stripGeminiProviderPrefix removes a leading "gemini/" (or the "gm" alias)
// from a client-spelled model id, leaving the bare id the native route
// addresses. Unlike geminiTTSModelID (model/voice), it never cuts a model id
// that itself contains no separator beyond the provider prefix.
func stripGeminiProviderPrefix(model string) string {
	for _, p := range []string{"gemini/", "gm/"} {
		if strings.HasPrefix(model, p) {
			return strings.TrimPrefix(model, p)
		}
	}
	return model
}

// setGeminiNativeAuth stamps the header the native Gemini REST surface
// accepts an API key on. A Bearer token there is read as an OAuth credential
// and refused (401 UNAUTHENTICATED) where the same key on x-goog-api-key is
// verified (400 API_KEY_INVALID for a bad key, success for a good one).
func setGeminiNativeAuth(header http.Header, apiKey string) {
	header.Set("x-goog-api-key", apiKey)
}
