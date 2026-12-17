package chat

import (
	"context"
	"strings"

	json "encoding/json/v2"

	"9router/proxy/internal/models"
)

// Tag-based connection routing (issue #2677, upstream OmniRoute
// src/domain/tagRouter.ts): a connection declares tags in its
// providerSpecificData, and a request narrows the eligible pool with
// metadata.tags and an any/all match mode. Tags are advisory filtering on
// the eligible pool — the ordering strategies still rank the survivors, and
// an untagged request keeps every connection.

const (
	routingTagMatchAny = "any"
	routingTagMatchAll = "all"
)

// requestRoutingTags is the parsed metadata steer. The zero value is inert:
// every connection stays eligible.
type requestRoutingTags struct {
	tags      []string
	matchMode string
}

func (rt requestRoutingTags) armed() bool { return len(rt.tags) > 0 }

// normalizeRoutingTags mirrors upstream normalizeRoutingTags: a
// comma-separated string or an array of strings, each trimmed, lowercased,
// deduped in first-seen order. Non-string members and empty strings are
// dropped, so a garbage value reads as absent.
func normalizeRoutingTags(value any) []string {
	var raw []any
	switch v := value.(type) {
	case string:
		for _, part := range strings.Split(v, ",") {
			raw = append(raw, part)
		}
	case []any:
		raw = v
	default:
		return nil
	}
	seen := make(map[string]bool, len(raw))
	var out []string
	for _, item := range raw {
		s, ok := item.(string)
		if !ok {
			continue
		}
		normalized := strings.ToLower(strings.TrimSpace(s))
		if normalized == "" || seen[normalized] {
			continue
		}
		seen[normalized] = true
		out = append(out, normalized)
	}
	return out
}

// normalizeRoutingTagMatchMode keeps only "all"; every other spelling —
// including a non-string — degrades to "any", the upstream default.
func normalizeRoutingTagMatchMode(value any) string {
	if s, ok := value.(string); ok && strings.ToLower(strings.TrimSpace(s)) == routingTagMatchAll {
		return routingTagMatchAll
	}
	return routingTagMatchAny
}

// resolveRequestRoutingTags reads the steer off a request body:
// metadata.tags and metadata.tag_match_mode (or tagMatchMode, the camelCase
// spelling upstream also accepts). Only the metadata member is decoded, and
// only when one exists — the rest of the body is never walked. metadata is
// a legitimate upstream field (Claude Code's metadata.user_id), so the body
// is read, never rewritten. A body without tags, or one whose metadata
// fails to decode, is inert.
func resolveRequestRoutingTags(body []byte) requestRoutingTags {
	rt := requestRoutingTags{matchMode: routingTagMatchAny}
	raw, err := topLevelMemberValue(body, "metadata")
	if err != nil || len(raw) == 0 {
		return rt
	}
	var meta struct {
		Tags      any `json:"tags"`
		MatchMode any `json:"tag_match_mode"`
		MatchAlt  any `json:"tagMatchMode"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return rt
	}
	rt.tags = normalizeRoutingTags(meta.Tags)
	// Absent and null both fall back to the camelCase spelling, exactly like
	// upstream's ??; a present non-string does not fall back and degrades
	// to "any".
	if meta.MatchMode != nil {
		rt.matchMode = normalizeRoutingTagMatchMode(meta.MatchMode)
	} else {
		rt.matchMode = normalizeRoutingTagMatchMode(meta.MatchAlt)
	}
	return rt
}

// connectionRoutingTags reads the tags a connection declares in its
// providerSpecificData (upstream getConnectionRoutingTags). A row with no
// tags, or one whose data blob fails to decode, is untagged.
func connectionRoutingTags(conn *models.ProviderConnection) []string {
	if conn == nil || conn.Data == "" {
		return nil
	}
	var data ConnectionData
	if err := json.Unmarshal([]byte(conn.Data), &data); err != nil {
		return nil
	}
	return normalizeRoutingTags(data.ProviderSpecificData["tags"])
}

// matchesRoutingTags mirrors upstream matchesRoutingTags: an untagged
// request matches every connection, a tagged request excludes untagged
// connections, "all" requires every request tag present, "any" at least one.
func matchesRoutingTags(connTags, requestTags []string, matchMode string) bool {
	if len(requestTags) == 0 {
		return true
	}
	if len(connTags) == 0 {
		return false
	}
	set := make(map[string]bool, len(connTags))
	for _, tag := range connTags {
		set[tag] = true
	}
	if matchMode == routingTagMatchAll {
		for _, tag := range requestTags {
			if !set[tag] {
				return false
			}
		}
		return true
	}
	for _, tag := range requestTags {
		if set[tag] {
			return true
		}
	}
	return false
}

// filterConnectionsByRoutingTags drops the connections a tagged request
// excludes. An inert steer returns the slice untouched, so an untagged
// request never pays a data-blob decode.
func filterConnectionsByRoutingTags(conns []*models.ProviderConnection, rt requestRoutingTags) []*models.ProviderConnection {
	if !rt.armed() {
		return conns
	}
	kept := make([]*models.ProviderConnection, 0, len(conns))
	for _, c := range conns {
		if matchesRoutingTags(connectionRoutingTags(c), rt.tags, rt.matchMode) {
			kept = append(kept, c)
		}
	}
	return kept
}

type routingTagsKey struct{}

// withRoutingTags carries the request's parsed metadata steer on ctx, the
// same lane the provider preferences ride: selection also runs inside the
// combo fallback recursion, which holds no body.
func withRoutingTags(ctx context.Context, rt requestRoutingTags) context.Context {
	if !rt.armed() {
		return ctx
	}
	return context.WithValue(ctx, routingTagsKey{}, rt)
}

func routingTagsFromContext(ctx context.Context) requestRoutingTags {
	if rt, ok := ctx.Value(routingTagsKey{}).(requestRoutingTags); ok {
		return rt
	}
	return requestRoutingTags{}
}
