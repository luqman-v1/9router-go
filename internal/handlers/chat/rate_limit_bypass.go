package chat

import (
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/models"
)

// Operator-controlled bypass of the account-scoped rate-limit cooldown.
//
// The dashboard toggle writes data.ignoreRateLimit on a connection row. With
// it on, the selector hands the account out even while rateLimitedUntil is in
// the future, and the failure loops never write that cooldown for it, so a
// custom endpoint stuck behind a long upstream window (an hourly quota, an
// IP-level throttle that clears sooner than announced) keeps serving instead
// of parking for the full announced wait.
//
// The bypass is deliberately narrow. It covers exactly the two behaviours the
// operator wants gone for a custom endpoint: the account-scoped quota cooldown
// the selector reads through accountParkBlocked (rateLimitedUntil, the field
// LockConnectionRateLimit writes), and the park the failure loops write through
// LockConnectionRateLimit. It does NOT touch:
//
//   - per-model locks (modelLock_<model>) — a model that 404s or is declared
//     dead fails on every connection; retrying it can only deepen the failure;
//   - the OAuth reauth park (oauthLockedUntil) — a dead grant answers 401
//     until re-logged, so forcing it wastes the account and a token refresh;
//   - the account-ban lockout (accountLockedUntil) — a banned account answers
//     403, and waiting the ladder out cannot repair it;
//   - provider node limits (RPM/TPM/concurrency) — a contract the operator
//     set themselves on the node editor;
//   - combo Retry-After pass waits — request-scoped pacing, not an account
//     park.
//
// Last write wins everywhere: when every account is cooling and nothing is
// selectable, the connection still answers, and that is the point of the
// toggle.
func ignoresRateLimit(c *models.ProviderConnection) bool {
	return c != nil && db.ConnectionIgnoresRateLimit(c.Data)
}

func ctxConnIgnoresRateLimit(connData *ConnectionData) bool {
	return connData != nil && connData.IgnoreRateLimit
}

func accountParkBlocked(c *models.ProviderConnection, now time.Time) (time.Time, bool) {
	if ignoresRateLimit(c) {
		return time.Time{}, false
	}
	return db.ConnectionAccountCooldownUntil(c.Data)
}

func bindingParkBlocked(c *models.ProviderConnection, now time.Time) (time.Time, bool) {
	earliest, found := time.Time{}, false
	if until, ok := db.ConnectionOAuthLockUntil(c.Data); ok && until.After(now) && (!found || until.Before(earliest)) {
		earliest, found = until, true
	}
	if until, ok := db.ConnectionAccountLockUntil(c.Data); ok && until.After(now) && (!found || until.Before(earliest)) {
		earliest, found = until, true
	}
	return earliest, found
}

func ignoredAccountPark(c *models.ProviderConnection, now time.Time) time.Time {
	if !ignoresRateLimit(c) {
		return time.Time{}
	}
	until, ok := db.ConnectionAccountCooldownUntil(c.Data)
	if !ok || !until.After(now) {
		return time.Time{}
	}
	return until
}

func (h *ChatHandler) connectionIgnoresRateLimitByID(connID string) bool {
	if h == nil || h.Repo == nil || connID == "" || connID == "noauth" {
		return false
	}
	conn, err := h.Repo.GetProviderConnectionByID(connID)
	if err != nil || conn == nil {
		return false
	}
	return ignoresRateLimit(conn)
}
