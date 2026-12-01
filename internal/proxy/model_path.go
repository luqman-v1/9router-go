package proxy

import (
	"errors"
	"net/url"
)

// ErrBadModelPath reports a model or deployment id that cannot be a single
// upstream path segment. Callers map it onto a request-scoped 422.
var ErrBadModelPath = errors.New("model must not be empty, '.' or '..'")

// ModelURLSegment escapes a model or deployment id for one upstream path
// segment (Gemini native, Vertex AI, Azure OpenAI deployments). A model id is
// request data: "/" would add a segment, "?" would start a query and "#"
// would drop everything after it, so the id the upstream sees must be exactly
// the id the gateway resolved.
//
// Empty, "." and ".." are refused instead of escaped: they survive escaping
// and path normalization moves them, so the upstream would address a
// different resource than the one that was routed.
//
// ":" is left as it is: url.PathEscape keeps it (RFC 3986 pchar), and the
// Gemini/Vertex action colon is appended by the caller after this segment, so
// an id such as "anthropic.claude-v2:0" still reaches the upstream whole.
// agent-router b5063c45 (internal/translator/model_path.go) is the prior art,
// not decolua parity.
func ModelURLSegment(id string) (string, error) {
	switch id {
	case "", ".", "..":
		return "", ErrBadModelPath
	}
	return url.PathEscape(id), nil
}
