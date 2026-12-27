package executor

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"encoding/json/jsontext"
	json "encoding/json/v2"
)

// kadoSafetyIdentifier derives the stable, non-PII safety_identifier Kado
// requires on every commercial-key request (kado.so docs: a stable per-user
// string, <=128 chars, never rotated per session — typically a SHA-256 of the
// end-user id). The gateway presents one pseudo-anonymous identity per
// downstream API key (or, failing that, per connection), hashed so the raw
// key id never leaves the box. The same downstream key therefore keeps the
// same identifier across turns, which is what Kado's per-user rate limits
// (60 RPM burst, 1000 req/day) are accounted against.
func kadoSafetyIdentifier(clientID, connectionID string) string {
	seed := strings.TrimSpace(clientID)
	if seed == "" {
		seed = strings.TrimSpace(connectionID)
	}
	if seed == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("kado:" + seed))
	return hex.EncodeToString(sum[:])[:64]
}

// EnsureKadoSafetyIdentifier stamps safety_identifier onto a Kado-bound body
// when the client did not send one. A client-supplied value always wins: a
// caller that already speaks Kado's contract keeps its own identity, and the
// gateway never overwrites it. Malformed bodies pass through untouched — the
// upstream's own 400 is the correct answer for those, not a gateway error.
func EnsureKadoSafetyIdentifier(body []byte, clientID, connectionID string) []byte {
	id := kadoSafetyIdentifier(clientID, connectionID)
	if id == "" {
		return body
	}
	var m map[string]jsontext.Value
	if err := json.Unmarshal(body, &m); err != nil {
		return body
	}
	if _, ok := m["safety_identifier"]; ok {
		return body
	}
	raw, err := json.Marshal(id)
	if err != nil {
		return body
	}
	m["safety_identifier"] = jsontext.Value(raw)
	out, err := marshalStable(m)
	if err != nil {
		return body
	}
	return out
}
