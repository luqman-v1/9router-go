package chat

import (
	"bytes"

	"encoding/json/jsontext"
	json "encoding/json/v2"
)

// takeProviderPreferences reads the provider object off a request body and
// returns the body with that member removed, in one pass.
//
// An armed require_parameters also resolves the capability set the request
// body carries, here rather than at each lane's own detection call: the
// filter runs inside resolution and inside the combo fallback recursion,
// neither of which holds the body, and the requirement has to reach both
// cache keys as part of the steer. It is the only extra decode the feature
// costs, and it is paid only by a request that asked for the filter — a
// steer-less body still does no work beyond the presence scan it always did.
//
// The scan is token-level rather than a literal-byte precheck: a JSON key
// may be written with escapes ("prov\u0069der") and still be the provider
// member, and a byte precheck silently skips both the steer and the strip
// for those bodies. jsontext name tokens compare unescaped, so the escaped
// spelling is found. A body without the member is returned untouched — the
// scan allocates nothing beyond the tokens it reads.

// providerPreferencesWire is the decode shape for the provider object. It
// embeds providerPreferences so every steer field decodes exactly once,
// but shadows MaxPrice with the raw value: a malformed ceiling has to be
// droppable on its own, without arming a zero cap and without aborting the
// members decoded after it. The outer field wins over the embedded one —
// it sits one level shallower — so the ceiling bytes land here and the
// sibling fields land in the embedded struct, whichever order the client
// wrote them in. jsontext.Value is the repo's raw-value carrier for this
// (internal/db/aliases.go, internal/headroom/mcp.go).
type providerPreferencesWire struct {
	providerPreferences
	// MaxPrice holds the raw max_price value, decoded separately by
	// takeProviderPreferences: only a well-formed, armed ceiling is kept.
	MaxPrice jsontext.Value `json:"max_price"`
}

func takeProviderPreferences(body []byte) (providerPreferences, []byte) {
	raw, err := providerMemberValue(body)
	if err != nil || len(raw) == 0 {
		return providerPreferences{}, body
	}
	// A malformed object decodes to the inert default: routing preferences
	// are a hint, and a typo in one must not take a working request down.
	//
	// max_price is decoded on its own, after the rest: encoding/json
	// allocates a *float64 before failing on a malformed axis (a string,
	// an out-of-range number), which armed a zero ceiling, and the failure
	// aborted the members written after it, so a client's only/order/
	// ignore was silently lost. A ceiling that fails to decode, or that
	// decodes to no cap at all, is dropped — the remaining steer still
	// applies — and only an armed ceiling is kept.
	var wire providerPreferencesWire
	_ = json.Unmarshal(raw, &wire)
	prefs := wire.providerPreferences
	if len(wire.MaxPrice) > 0 {
		var ceiling maxPriceCeiling
		if err := json.Unmarshal(wire.MaxPrice, &ceiling); err == nil && ceiling.armed() {
			prefs.MaxPrice = &ceiling
		}
	}
	// normalizeSort arms only a metric the gateway can measure; anything
	// else is dropped so a misspelled field reads exactly like an absent
	// one, the same fail-open shape the ceiling above uses.
	prefs.Sort = normalizeSort(prefs.Sort)
	if prefs.RequireParameters {
		prefs.Requirements = DetectRequiredCapabilities(body)
	}
	return prefs, spliceWithoutProvider(body)
}

// parseProviderPreferences reads the provider object off a request body.
// Thin wrapper over takeProviderPreferences for callers that only need the
// steer; see there for why the precheck is token-level.
func parseProviderPreferences(body []byte) providerPreferences {
	prefs, _ := takeProviderPreferences(body)
	return prefs
}

// stripProviderPreferencesField removes the client-side provider object
// from a body that carries one, so the field never reaches an upstream
// provider, where a strict OpenAI-compatible endpoint would reject an
// unknown top-level field. Returns the original slice untouched when there
// is nothing to remove.
func stripProviderPreferencesField(body []byte) []byte {
	raw, err := providerMemberValue(body)
	if err != nil || len(raw) == 0 {
		// No top-level provider member: the body is returned untouched, so
		// a steer-less request is byte-identical before and after this call
		// — the exact-prompt cache keys on that identity.
		return body
	}
	return spliceWithoutProvider(body)
}

// spliceWithoutProvider removes the top-level provider member from a body
// already known to carry one. Presence was established by the caller's scan,
// so this is the only pass over the body on a steered request.
func spliceWithoutProvider(body []byte) []byte {
	dec := jsontext.NewDecoder(bytes.NewReader(body))
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != '{' {
		return body
	}
	var out bytes.Buffer
	enc := jsontext.NewEncoder(&out)
	if err := enc.WriteToken(tok); err != nil {
		return body
	}
	for dec.PeekKind() != 0 {
		tok, err := dec.ReadToken()
		if err != nil {
			return body
		}
		if tok.Kind() == '}' {
			if err := enc.WriteToken(tok); err != nil {
				return body
			}
			break
		}
		// The provider member is dropped whole — name and value — and every
		// other member is copied with its value read as one raw value, so
		// nested content is never token-walked.
		name := tok.String()
		if name == providerPreferencesKey {
			if _, err := dec.ReadValue(); err != nil {
				return body
			}
			continue
		}
		if err := enc.WriteToken(tok); err != nil {
			return body
		}
		value, err := dec.ReadValue()
		if err != nil {
			return body
		}
		if err := enc.WriteValue(value); err != nil {
			return body
		}
	}
	// The encoder terminates a top-level value with a newline; the splice
	// must not add one byte the client did not send.
	return bytes.TrimSuffix(out.Bytes(), []byte("\n"))
}

// providerMemberValue reads the client-only provider steer member.
func providerMemberValue(body []byte) (jsontext.Value, error) {
	return topLevelMemberValue(body, providerPreferencesKey)
}

// topLevelMemberValue scans a body's top-level members and returns the raw
// bytes of the named member's value, or nil when the body has no such
// member. The scan writes nothing, so it is the cheap presence gate the
// splice and the parse both run before doing any work. Name tokens compare
// unescaped, which is what lets an escaped key spelling ("prov\u0069der")
// be recognised as the member.
func topLevelMemberValue(body []byte, key string) (jsontext.Value, error) {
	// Fast path: a body with neither the literal key nor an escape sequence
	// cannot name the member. Every escaped spelling of a key contains a \u
	// escape ("prov\u0069der"), so this gate never has a false negative, and
	// a body without the member returns without a token walk.
	if !bytes.Contains(body, []byte(`"`+key+`"`)) && !bytes.Contains(body, []byte(`\u`)) {
		return nil, nil
	}
	dec := jsontext.NewDecoder(bytes.NewReader(body))
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != '{' {
		return nil, nil
	}
	var raw jsontext.Value
	for dec.PeekKind() != 0 {
		tok, err := dec.ReadToken()
		if err != nil {
			return nil, err
		}
		if tok.Kind() == '}' {
			break
		}
		name := tok.String()
		value, err := dec.ReadValue()
		if err != nil {
			return nil, err
		}
		if name == key {
			// The decoder owns ReadValue's buffer and reuses it on the next
			// call, so the captured value must be copied out — an aliased
			// slice decodes as garbage once the loop continues.
			raw = append(jsontext.Value(nil), value...)
		}
	}
	return raw, nil
}
