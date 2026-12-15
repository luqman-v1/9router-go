package chat

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"

	json "encoding/json/v2"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/guardrails"
)

// storedSecretEngine masks credential-shaped strings in a request-detail
// payload before the payload reaches the database.
//
// The Recent Requests tab stores the whole conversation verbatim, so a
// credential a client pasted — a provider key in a prompt, a forwarded
// Authorization header, a client_secret in a config snippet — is written to
// disk and outlives every retention window. The debt register's DATA-01 names
// this: retention bounds how long a secret lives, not whether it is written at
// all. The engine is stateless, so one instance is shared.
//
// It is deliberately not the operator's outbound guardrail policy. That policy
// decides what may leave the gateway; this one decides what the gateway keeps
// about itself, so it is always on and not configurable.
var storedSecretEngine = guardrails.NewEngine([]string{"secrets"}, guardrails.ActionMask)

// redactStoredSecrets masks credential-shaped strings and compacts oversized
// inline images in a request-detail payload before it reaches the database.
//
// Compaction runs after the mask so a credential is still masked before its
// bytes are dropped. It runs unconditionally: a payload with no secret shape
// can still hold an oversized image, and the reference must replace it inside
// the shared message budget — otherwise the per-message truncation cuts it to
// a corrupt fragment before redaction ever sees it.
func redactStoredSecrets(payload map[string]any) map[string]any {
	if len(payload) == 0 {
		return payload
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return payload
	}
	// Compaction runs first: a payload with no secret-detector literal can
	// still hold an oversized inline image, and the reference has to replace it
	// before the per-message truncation cuts it to a corrupt fragment. It is
	// cheap — length first, anchored match only for strings already over the
	// limit — and the fast path below then applies to the compacted payload.
	compacted := redactStoredPIIFields(compactOversizedImages(payload))
	if !guardrails.HasSecretShape(marshalForSecretGate(payload)) {
		if m, ok := compacted.(map[string]any); ok {
			return m
		}
		return payload
	}
	var generic map[string]any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return payload
	}
	mutated, _ := storedSecretEngine.ScanJSON(generic)
	compacted = redactStoredPIIFields(compactOversizedImages(mutated))
	masked, ok := compacted.(map[string]any)
	if !ok {
		return payload
	}
	return masked
}

// marshalForSecretGate renders the payload for the secret-shape gate with its
// already-masked apiKey field removed. MaskAPIKey keeps a stored key's first 8
// runes, so the row's own `sk-…` masked key carries a gate literal and fires
// the gate on every logged request that has any connection key — the walk then
// runs over a payload that holds no credential to find nothing. The masked key
// cannot hold an unmasked secret, so the gate runs without it; the walk below
// still receives the full payload bytes and still masks a real pasted key.
func marshalForSecretGate(payload map[string]any) []byte {
	key, ok := payload["apiKey"].(string)
	if !ok || key == "" {
		out, err := json.Marshal(payload)
		if err != nil {
			return nil
		}
		return out
	}
	clone := make(map[string]any, len(payload))
	for k, v := range payload {
		clone[k] = v
	}
	delete(clone, "apiKey")
	out, err := json.Marshal(clone)
	if err != nil {
		return nil
	}
	return out
}

// dataImageURL matches an inline "data:image/<mime>;base64,<payload>" URL.
// The mime is restricted to the token characters a real image subtype uses, so
// a non-image data URL never matches and keeps its ordinary truncation.
var dataImageURL = regexp.MustCompile(`^data:(image/[-\w.+/]+);base64,([\s\S]*)$`)

// compactOversizedImages replaces oversized inline image data URLs with a
// compact reference, leaving every other value untouched.
//
// An image data URL larger than the text limit would otherwise be head/tail
// truncated into a corrupt half-image no viewer or decoder can read — dead
// weight in the persisted row. The reference carries the mime, the base64
// length, a 16-hex sha256 fingerprint (stable identity for correlation across
// rows) and a short head, and never the raw bytes. Ported from OmniRoute main
// 332e93b95 (open-sse/handlers/chatCore/logTruncation.ts
// collapseOversizedDataUrlForLog); strings under the limit and non-image
// oversize strings keep their existing behavior.
//
// The stored-detail path compacts twice on purpose: once inside extractContent,
// ahead of the per-message truncation that would otherwise cut an image into an
// undecodable fragment, and again here over the whole payload, which also
// covers values outside the messages (a response body echoing a data URL). The
// second pass finds nothing on the message path and stays cheap: length first,
// and the anchored match only for strings already over the limit. Compaction
// runs after the mask, so a credential is still masked before anything is
// dropped.
func compactOversizedImages(v any) any {
	switch t := v.(type) {
	case string:
		return collapseOversizedDataURLForLog(t)
	case map[string]any:
		for k, val := range t {
			t[k] = compactOversizedImages(val)
		}
		return t
	case []any:
		for i, val := range t {
			t[i] = compactOversizedImages(val)
		}
		return t
	default:
		return v
	}
}

func collapseOversizedDataURLForLog(s string) any {
	if len(s) <= constants.MaxMessageContentLen {
		return s
	}
	m := dataImageURL.FindStringSubmatch(s)
	if m == nil {
		return s
	}
	sum := sha256.Sum256([]byte(m[2]))
	return map[string]any{
		"_omniroute_image_ref": true,
		"mime":                 m[1],
		"base64Bytes":          len(m[2]),
		"sha256":               hex.EncodeToString(sum[:])[:16],
		"head":                 s[:64],
	}
}
