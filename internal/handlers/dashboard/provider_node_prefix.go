package dashboard

import (
	"crypto/rand"
	"encoding/base32"
	"strings"
)

const maxDerivedPrefixLength = 24

const prefixTokenAttempts = 5

func randomPrefixToken() string {
	var buf [5]byte
	if _, err := rand.Read(buf[:]); err != nil {
		// crypto/rand has no practical failure mode on the platforms this
		// ships to. Returning "" hands the decision back to the caller, which
		// falls through to the node-id namespace — the behaviour before this
		// fill existed, never a weaker token.
		return ""
	}
	// Lowercase base32: the same alphabet the dashboard's other generated
	// values read as, and safe inside a "<prefix>/<model>" id.
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(buf[:]))
}

func (h *DashboardHandler) fillBlankPrefix(prefix, suffix, excludeID string) string {
	if prefix != "" {
		return prefix
	}
	if suffix != "" && len(suffix) <= maxDerivedPrefixLength &&
		h.providerNodePrefixConflict(suffix, excludeID) == "" {
		return suffix
	}
	for range prefixTokenAttempts {
		token := randomPrefixToken()
		if token != "" && h.providerNodePrefixConflict(token, excludeID) == "" {
			return token
		}
	}
	return ""
}
