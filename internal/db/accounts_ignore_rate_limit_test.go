package db

import (
	"testing"
	"time"
)

// The toggle must round-trip through the same blob the cooldown readers use,
// and the bypass must live in the caller, not in the data-layer park reader.
func TestConnectionIgnoresRateLimit_RoundTrip(t *testing.T) {
	until := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	flagged := `{"apiKey":"sk-x","rateLimitedUntil":"` + until + `","ignoreRateLimit":true}`
	plain := `{"apiKey":"sk-x","rateLimitedUntil":"` + until + `"}`

	if !ConnectionIgnoresRateLimit(flagged) {
		t.Error("ConnectionIgnoresRateLimit = false, want true for the flagged blob")
	}
	if ConnectionIgnoresRateLimit(plain) {
		t.Error("ConnectionIgnoresRateLimit = true, want false for an unflagged blob")
	}
	if ConnectionIgnoresRateLimit("") || ConnectionIgnoresRateLimit(`{`) {
		t.Error("ConnectionIgnoresRateLimit must fail closed on an unreadable blob")
	}

	// The quota cooldown the flag lifts stays readable underneath it, so the
	// selector can log the window it rode out and the flag can be removed
	// again without losing the park.
	if _, ok := ConnectionAccountCooldownUntil(flagged); !ok {
		t.Error("ConnectionAccountCooldownUntil missing, want the parked window for the flagged blob")
	}
	if _, ok := ConnectionAccountCooldownUntil(plain); !ok {
		t.Error("ConnectionAccountCooldownUntil missing, want the parked window for the unflagged blob")
	}

	// ConnectionBlockedUntil carries no bypass: it is the whole-park question
	// every caller inherits, so folding the operator's flag into it would leak
	// the bypass into readers nobody wrote it for. The bypass is applied by the
	// chat selector's accountParkBlocked, which reads the quota half only.
	if _, blocked := ConnectionBlockedUntil(flagged); !blocked {
		t.Error("ConnectionBlockedUntil = not blocked, want the parked window for the flagged blob")
	}
	if _, blocked := ConnectionBlockedUntil(plain); !blocked {
		t.Error("ConnectionBlockedUntil = not blocked, want blocked for the unflagged blob")
	}
}

// A flagged connection still reports its OAuth reauth park and its account-ban
// lockout: neither is repaired by waiting it out, so the toggle must not reach
// them through the whole-park reader.
func TestConnectionBlockedUntil_KeepsReauthAndBanParksForAFlaggedBlob(t *testing.T) {
	quota := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	reauth := time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339)
	flagged := `{"apiKey":"sk-x","rateLimitedUntil":"` + quota +
		`","oauthLockedUntil":"` + reauth + `","ignoreRateLimit":true}`

	if until, ok := ConnectionOAuthLockUntil(flagged); !ok || !until.After(time.Now()) {
		t.Error("ConnectionOAuthLockUntil lost the reauth park on a flagged blob, want it still readable")
	}
	if until, ok := ConnectionBlockedUntil(flagged); !ok || !until.After(time.Now()) {
		t.Error("ConnectionBlockedUntil = not blocked, want the earliest park (the reauth window) for the flagged blob")
	}
}
