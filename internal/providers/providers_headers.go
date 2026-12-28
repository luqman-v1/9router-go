package providers

import (
	"strings"
)

// AnthropicBetaRedactThinking asks Anthropic to return thinking blocks as a
// signature only. That is right for clients that never render thinking, but it
// blanks the very summaries a client requested with
// `thinking.display: "summarized"`, so it is dropped per request when the body
// asks for them. Upstream: ANTHROPIC_BETA_REDACT_THINKING in
// open-sse/providers/shared.js.
const AnthropicBetaRedactThinking = "redact-thinking-2026-02-12"

// WithoutBetaFlag returns a copy of headers with one Anthropic-Beta flag
// removed. The registry's header map is shared by every request, so a
// request-scoped edit has to copy rather than mutate.
func WithoutBetaFlag(headers map[string]string, flag string) map[string]string {
	current, ok := headers["Anthropic-Beta"]
	if !ok {
		return headers
	}
	kept := make([]string, 0, 8)
	for _, existing := range strings.Split(current, ",") {
		if trimmed := strings.TrimSpace(existing); trimmed != "" && trimmed != flag {
			kept = append(kept, trimmed)
		}
	}
	res := make(map[string]string, len(headers))
	for k, v := range headers {
		res[k] = v
	}
	res["Anthropic-Beta"] = strings.Join(kept, ",")
	return res
}

// MergeAnthropicBeta unions any number of comma-separated beta flag lists into
// one de-duplicated header value, keeping the order they were seen in. The
// caller's own flags are merged in rather than dropped: a client asking for a
// beta the gateway does not list would otherwise be refused without ever being
// told why. Port of mergeAnthropicBeta in open-sse/providers/shared.js.
func MergeAnthropicBeta(values ...string) string {
	seen := make(map[string]bool, 8)
	merged := make([]string, 0, 8)
	for _, value := range values {
		for _, flag := range strings.Split(value, ",") {
			flag = strings.TrimSpace(flag)
			if flag == "" || seen[flag] {
				continue
			}
			seen[flag] = true
			merged = append(merged, flag)
		}
	}
	return strings.Join(merged, ",")
}

// WithHeader returns a copy of headers with one entry set. The registry's
// header map is shared by every request, so a request-scoped change has to
// copy rather than mutate — the same reason WithoutBetaFlag copies.
func WithHeader(headers map[string]string, key, value string) map[string]string {
	res := make(map[string]string, int64(len(headers))+1)
	for k, v := range headers {
		res[k] = v
	}
	res[key] = value
	return res
}

// MergeHeaderOverrides returns a copy of headers with the operator's
// per-provider overrides applied on top. It is the Go shape of upstream's
// `Object.assign(headers, providerOverrides.headers)`
// (decolua/9router v0.5.95, open-sse/executors/base.js:132) — an override
// wins over what the registry set, which is the whole point: the operator is
// correcting a header the gateway sends, not adding a second opinion.
//
// The registry's header map is shared by every request, so this copies rather
// than mutating, for the same reason WithHeader copies.
func MergeHeaderOverrides(headers, overrides map[string]string) map[string]string {
	if len(overrides) == 0 {
		return headers
	}
	res := make(map[string]string, len(headers)+len(overrides))
	for k, v := range headers {
		res[k] = v
	}
	for k, v := range overrides {
		res[k] = v
	}
	return res
}

// ApplyHeaderOverrides returns a copy of headers with the operator's overrides
// applied last, matching an existing name case-insensitively.
//
// MergeHeaderOverrides replaces by exact key, which is enough for the generic
// forward path because both sides spell the header the same way. An executor
// that assembles its own map is the different case: CodeBuddy writes
// `X-IDE-Type` while an operator's entry may be `x-ide-type`, and a
// case-sensitive set would leave both keys in the map, where which one wins
// depends on map iteration order. Matching the key already present keeps
// exactly one entry per name, which is what the operator's correction means.
func ApplyHeaderOverrides(headers, overrides map[string]string) map[string]string {
	if len(overrides) == 0 {
		return headers
	}
	res := make(map[string]string, int64(len(headers))+int64(len(overrides)))
	for k, v := range headers {
		res[k] = v
	}
	for name, value := range overrides {
		applied := false
		for existing := range res {
			if strings.EqualFold(existing, name) {
				res[existing] = value
				applied = true
				break
			}
		}
		if !applied {
			res[name] = value
		}
	}
	return res
}

// WithAnthropicBeta sets the beta header under a single canonical key, dropping
// any case variant already in the map.
//
// Two keys for one header is not a harmless duplicate: the map is copied into
// http.Header by iterating it, so whichever key lands last wins, and an
// "anthropic-beta" left beside "Anthropic-Beta" can silently discard the flags
// merged into the other one — including every flag the client asked for.
func WithAnthropicBeta(headers map[string]string, value string) map[string]string {
	res := make(map[string]string, int64(len(headers))+1)
	for k, v := range headers {
		if strings.EqualFold(k, "Anthropic-Beta") {
			continue
		}
		res[k] = v
	}
	if value != "" {
		res["Anthropic-Beta"] = value
	}
	return res
}
