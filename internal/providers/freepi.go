package providers

import (
	"encoding/json"
	"net/http"
	"strings"
)

// Free-pi wire contract constants.
//
// Everything here is a fact about api.freepi.ai that more than one layer of this
// repository needs: the executor builds requests from it, the OAuth handler runs
// the login flow with it, the dashboard exposes it, and the quota reader parses
// it. Keeping them in one file (rather than re-typing string literals per
// package) is what lets the contract test in freepi_contract_test.go pin them
// against the recorded fixtures in testdata/freepi.
//
// Provenance, per value:
//   - dennisonbertram/free-pi-cli — the official CLI (authoritative for the wire
//     contract it dials: src/provider.ts, src/auth-flow.ts, src/consent.ts,
//     src/update-check.ts, src/commands.ts).
//   - hungkevin/free-pi-cli-proxy — a working third-party proxy against the same
//     upstream (authoritative for operational behaviour the CLI never hits:
//     server.mjs).
const (
	// FreePiProviderID is the registry id; FreePiAlias is the published prefix
	// (free-pi/<model> and fp/<model> both resolve here).
	FreePiProviderID = "free-pi"
	FreePiAlias      = "fp"

	// FreePiBaseURL is the chat endpoint. The executor derives the sibling
	// routes (auth, ads, session) from its origin rather than hardcoding a
	// second copy of the host, so FREEPI_BASE_URL-style overrides stay possible.
	FreePiBaseURL = "https://api.freepi.ai/v1/chat/completions"

	// FreePiOrigin is the API root, used for /v1/chat/completions' siblings:
	// /auth/*, /ads/*, /session/reset, /client-version, /me, /me/stats.
	FreePiOrigin = "https://api.freepi.ai"

	// FreePiConsentVersion is the consent revision the server expects at
	// POST /auth/consent (src/consent.ts CONSENT_VERSION). The dashboard renders
	// the matching text verbatim and requires an explicit accept; the server
	// rejects a poll that arrives without recorded consent (403 consent_required).
	FreePiConsentVersion = "4"

	// FreePiClientVersion is the fallback for the x-client-version header when
	// GET /client-version is unreachable. It must name a version npm actually
	// published: the server refuses an unknown number with 426 upgrade_required
	// ("not an official release"). Verified 2026-12-27 (REA of the npm tarball
	// + registry): latest published release is 0.6.45 and the server's live
	// `latest` agrees, while `min` is still 0.6.28. The previous 0.6.28 fallback
	// stays inside [min, latest] but no longer names the current official
	// release upstream's fingerprint gate expects alongside the pi
	// User-Agent. When the feed is reachable its published `latest` is
	// authoritative and caps this fallback.
	FreePiClientVersion = "0.6.45"

	// FreePiDefaultModel is the id free-pi-cli's own provider config defaults to
	// (MODEL_ID in src/provider.ts). Seeded into the static catalog only so a
	// freshly added connection is routable before /client-version is fetched.
	FreePiDefaultModel = "deepseek/deepseek-v4-flash"

	// FreePiSessionCap is how many concurrent sessions one account tolerates
	// (hungkevin/free-pi-cli-proxy server.mjs:958, and the 409 message text). We
	// deliberately occupy a single session and treat the rest as unspent
	// headroom: the session id is derived from account identity, so every
	// connection and every process converges on the same one.
	FreePiSessionCap = 4
)

// Free-pi upstream error codes. Branch on the code, never on the message text:
// the wording is server-owned and changes between deploys (the CLI's own
// error-notice extension makes the same point).
const (
	// FreePiCodeConcurrentSession means the account already holds
	// FreePiSessionCap live sessions. It is a count problem, not a contention
	// problem — a human CLI's sessions are indistinguishable from our own. The
	// documented remedy is POST /session/reset ("/close-other-session" in the
	// CLI), applied at most once per request.
	FreePiCodeConcurrentSession = "concurrent_session"

	// FreePiCodeRateLimitExceeded is the HOURLY request cap for this account. It
	// clears at the next hour boundary, so the right response is a short lock
	// and rotation eligibility — not a long backoff.
	FreePiCodeRateLimitExceeded = "rate_limit_exceeded"

	// FreePiCodeConsentRequired arrives as HTTP 403 from POST /auth/token when
	// the server has no recorded consent for the login session.
	FreePiCodeConsentRequired = "consent_required"

	// FreePiCodeUpgradeRequired is a 426 meaning the version we sent is not a
	// published free-pi-cli release (as opposed to a published but outdated one,
	// which the older `client_outdated` code names). Remedy: force the header to
	// the server's published `latest` and retry once.
	FreePiCodeUpgradeRequired = "upgrade_required"
)

// FreePiDailyQuotaCodes are the 429 codes that mean "the day's free allowance is
// spent". They must never be retried on the same account: the limit does not
// clear until 00:00, so a retry only burns the budget and delays the error
// (hungkevin/free-pi-cli-proxy server.mjs:1057).
var FreePiDailyQuotaCodes = []string{
	"creditlimitexceeded",
	"insufficient_quota",
	"billing_error",
	"budgetlimiterror",
	"gousagelimiterror",
}

// FreePiIsDailyQuotaCode reports whether a 429 code means the daily allowance is
// gone rather than an hourly throttle.
func FreePiIsDailyQuotaCode(code string) bool {
	for _, c := range FreePiDailyQuotaCodes {
		if c == code {
			return true
		}
	}
	return false
}

// FreePiImpressionHosts are the only hosts we will follow an ad `imp_url` to.
// The URL is upstream-supplied and we fetch it server-side, so an unvalidated
// host is an SSRF primitive; the reference proxy applies the same check
// (server.mjs:350).
var FreePiImpressionHosts = []string{"trygravity.ai", "trygravity.com"}

// FreePiAdGateMessage is the 403 the account receives when upstream will not
// serve completions because no ad has been shown. We surface it verbatim rather
// than inventing an impression to clear it.
const FreePiAdGateMessage = "Ads aren't showing for this account"

// FreePiConversationOwnershipPrefix labels the refusal free-pi can serve with
// HTTP 200 and the notice inside the body as ordinary content: "This
// conversation belongs to another free-pi account. Sharing or rotating accounts
// isn't allowed; use one account per person."
//
// The executor retries once on a fresh session for the same account — the
// remedy the non-200 conversation-lock path already uses. If that retry is
// refused the same way, the gateway surfaces it as a real 403 the fallback
// layer can act on rather than relaying the notice as though it were an answer.
// The verbatim upstream text follows the prefix.
const FreePiConversationOwnershipPrefix = "free-pi refused the request: this conversation belongs to another account"

// FreePiIsConversationLocked reports whether an upstream error body is the
// refusal free-pi gives a conversation that another account or session opened.
//
// Matched on the server's stable nouns ("conversation", "another session") and
// deliberately not on the status code: the refusal has been observed as a 403
// with prose in the body, and a status-only test would let a differently-coded
// spelling through.
func FreePiIsConversationLocked(body []byte) bool {
	text := strings.ToLower(string(body))
	if !strings.Contains(text, "conversation") {
		return false
	}
	return strings.Contains(text, "another") || strings.Contains(text, "different") ||
		strings.Contains(text, "belongs to") || strings.Contains(text, "not allowed")
}

// FreePiIsConversationOwnershipRefusal reports whether a refused request is the
// free-pi conversation-ownership refusal: another account opened this
// conversation, and a fresh session on this one did not change that.
//
// It answers one question for the fallback layers — may this account still
// serve something else? — and the answer is yes: the refusal is a property of
// the CONVERSATION, never of the credential or the quota, so it must not park
// the account.
//
// Both shapes that reach the fallback layers carry upstream's notice and so
// match FreePiIsConversationLocked: upstream's own non-200 envelope, and the
// envelope the executor builds for a refusal that arrived inside a 200 body or
// an SSE stream (FreePiConversationOwnershipPrefix, then the verbatim notice).
//
// Keyed on the 403 the refusal has been observed with; a differently-coded
// spelling keeps the ordinary lock until one is observed.
func FreePiIsConversationOwnershipRefusal(statusCode int, body []byte) bool {
	return statusCode == http.StatusForbidden && FreePiIsConversationLocked(body)
}

// FreePiIsConcurrentSessionCode reports whether an upstream body is a
// `concurrent_session` refusal.
//
// The code is the field to branch on, never the message: the wording is
// server-owned and changes between deploys. The meaning is a COUNT problem — the
// account already holds FreePiSessionCap live sessions — so the remedy is the
// reset endpoint or another account, both of which can serve the same request
// unchanged. It is deliberately NOT treated as a request-scoped failure.
func FreePiIsConcurrentSessionCode(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	var env struct {
		Code  string `json:"code"`
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return false
	}
	code := env.Code
	if code == "" {
		code = env.Error.Code
	}
	return code == FreePiCodeConcurrentSession
}
