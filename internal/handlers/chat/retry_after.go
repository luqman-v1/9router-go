package chat

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/translator"
)

const (
	minRetryJitterMs = 100
	maxRetryJitterMs = 400
)

// retryAfterEligibleStatuses are the rate-limit-class statuses a synthesized
// retry-after may decorate. A config-class terminal (422, 400, 401, 403, 404,
// ...) must never receive a reset window that came from a different member's
// response body.
var retryAfterEligibleStatuses = map[int]bool{
	http.StatusTooManyRequests:    true, // 429
	http.StatusServiceUnavailable: true, // 503
}

// isRetryAfterEligibleStatus reports whether a final combo status is
// rate-limit-class and may carry the pass-wide reset window. Ported from
// OmniRoute open-sse/services/combo/unavailableRetryGate.ts (#8486 Part B).
func isRetryAfterEligibleStatus(status int) bool {
	return retryAfterEligibleStatuses[status]
}

// addRetryJitter adds a random jitter between minRetryJitterMs and maxRetryJitterMs
// to a positive duration to prevent thundering-herd collisions on retry.
func addRetryJitter(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	delta := maxRetryJitterMs - minRetryJitterMs
	var jitter int64
	if delta > 0 {
		jitter = minRetryJitterMs + rand.Int64N(int64(delta))
	} else {
		jitter = minRetryJitterMs
	}
	return d + time.Duration(jitter)*time.Millisecond
}

// brief429RetryTolerance is the longest wait a rate-limited upstream may ask
// for and still be worth repeating on the same client turn. It is the router's
// own base backoff (providers.BackoffConfig.BaseMs): at or under it the account
// is very likely free again by the time the next attempt runs, so an ordinary
// burst is absorbed instead of surfacing a 429. Above it the quota window is
// spent, and re-sending to the same account only deepens Google's backoff
// instead of letting the next account serve the turn.
const brief429RetryTolerance = 2 * time.Second

// comboRetryWaitCap bounds how long a fully-failed combo pass will hold the
// request before retrying. Longer upstream Retry-After values are surfaced via
// the Retry-After header instead so the client decides. A 429 is held to the
// stricter brief429RetryTolerance: unlike a transient 5xx, a long Retry-After
// on a 429 names a quota window that waiting out here cannot shorten.
const comboRetryWaitCap = 8 * time.Second

// deepSeekWebMaxMuteCooldown is the ceiling for a DeepSeek web mute the site
// announced. Its mute envelope names a real release time, and the generic 2h
// cap would re-pick the muted account long before the mute ends — which is how
// a brief mute becomes a longer one.
const deepSeekWebMaxMuteCooldown = 7 * 24 * time.Hour

// maxCooldownFor returns the ceiling for an announced wait on one provider.
// Every provider shares maxResetCooldown; deepseek-web is the exception because
// its enforcement payload carries the actual release time and clamping it
// defeats the purpose of reporting it.
func maxCooldownFor(provider string) time.Duration {
	if provider == "deepseek-web" {
		return deepSeekWebMaxMuteCooldown
	}
	return maxResetCooldown
}

// comboPassRetryWait returns how long to hold a fully-failed combo pass before
// repeating it, or 0 when the pass must not be repeated.
//
// earliest is the smallest Retry-After any candidate asked for; rateLimited
// reports whether a 429 was among the failures. When it was, only a wait
// inside brief429RetryTolerance earns another pass — a longer one means every
// candidate in the pool is out of quota, and retrying is what kept the same
// limited accounts absorbing the client's retries.
func comboPassRetryWait(earliest time.Duration, rateLimited bool) time.Duration {
	limit := comboRetryWaitCap
	if rateLimited {
		limit = brief429RetryTolerance
	}
	if earliest <= 0 || earliest > limit {
		return 0
	}
	return earliest
}

// billingHoldoutCooldown is the account hold-out for a billing-exhausted
// (HTTP 402) upstream: a topped-out balance resets on a billing cycle, not a
// rate-limit window, so the account waits out a day instead of re-entering
// rotation to burn guaranteed 402s (issue #2330). The window is measured from
// the response's reset hint when the response carries one; this constant is
// the fallback. Operator-behaviour reference: 9router-pro v0.5.109-pro.33
// ("Billing-exhausted 402 hold-out (XRouter #57)") — 24h, released early by a
// healthy usage read.
const billingHoldoutCooldown = 24 * time.Hour

// billingHoldoutMaxCooldown caps a 402 reset hint. A billing cycle is monthly
// at most (pro.33's longest named 402 lock is "until the next UTC month"), so
// a hint past 31 days is malformed rather than a window to honour.
const billingHoldoutMaxCooldown = 31 * 24 * time.Hour

// balanceDeadPhrases is the unambiguous balance language that holds an
// account out on the billing window even when the status carries no 402 of
// its own: a provider may answer a spent balance with 403 or with a 429, and
// waiting does not restore either. "quota exceeded" is deliberately absent: it
// also names a rate window, and a window that clears must not hold the key
// out for a day (9router-pro v0.5.109-pro.19, opt80 — DEAD_KEY_COOLDOWN_MS,
// the same distinction the Pro rule table draws).
var balanceDeadPhrases = []string{
	"insufficient credit",
	"insufficient balance",
	"credit balance is too low",
	"out of credit",
}

// isBalanceDeadMessage reports whether the upstream's message says the key
// itself is spent, as opposed to a window that will clear on its own.
func isBalanceDeadMessage(body []byte) bool {
	message := strings.ToLower(extractErrorText(body))
	for _, phrase := range balanceDeadPhrases {
		if strings.Contains(message, phrase) {
			return true
		}
	}
	return false
}

// retryableCooldownSec returns how long a failed account must stay out of
// rotation, in seconds, given the classifier's own backoff as the baseline.
//
// A balance-dead key is held out on the billing window first: the response's
// reset hint when it carries one, else the long hold-out — never the generic
// quota cooldown the classifier answers with, and not the 2h maxCooldownFor
// cap, which is a rate-limit ceiling. The status 402 carries its own hint
// reading (a billing cycle); a balance phrase on another status reads no hint,
// because the Retry-After that travels with it is a throttle window that
// would release a dead key in seconds.
//
// A 429 names the window the account is out for, in either direction: honour
// a long one and the next request no longer re-picks an exhausted account (the
// old code locked it for the classifier's 2s base, so the same limited account
// came back two seconds later and absorbed another failing request), and
// honour a short one and the bounded second pass below actually finds the
// account again instead of waiting out a lock it set itself. Every other
// status keeps the quota-reset reading it has always had. maxResetCooldown
// stops a hostile or nonsensical duration from parking an account forever.
func retryableCooldownSec(statusCode int, base time.Duration, ue *upstreamError, provider string) int {
	if statusCode == http.StatusPaymentRequired {
		if wait, ok := retryAfterWait(ue); ok {
			return ceilSeconds(min(wait, billingHoldoutMaxCooldown))
		}
		return ceilSeconds(billingHoldoutCooldown)
	}
	var body []byte
	if ue != nil {
		body = ue.Body
	}
	if isBalanceDeadMessage(body) {
		return ceilSeconds(billingHoldoutCooldown)
	}
	cooldown := base
	if statusCode == http.StatusTooManyRequests {
		if wait, ok := retryAfterWait(ue); ok {
			cooldown = wait
		}
	} else if dur, ok := extractResetDuration(ue.Body); ok {
		cooldown = dur
	}
	return ceilSeconds(min(cooldown, maxCooldownFor(provider)))
}

// passRetry is the rate-limit bookkeeping for one combo pass. The OpenAI and
// Claude combo loops need the same three answers — how long to hold before
// repeating the pass, what to tell the client, and whether a 429 was among the
// failures — and keeping them together stops the two endpoints from drifting
// apart on a contract only one of them would enforce.
type passRetry struct {
	earliest    time.Duration
	rateLimited bool
}

// note folds an upstream failure into the pass-wide wait.
func (p *passRetry) note(ue *upstreamError) {
	if ue.StatusCode == http.StatusTooManyRequests {
		p.rateLimited = true
	}
	if wait, ok := retryAfterWait(ue); ok && (p.earliest == 0 || wait < p.earliest) {
		p.earliest = wait
	}
}

// reset starts a fresh pass: the previous one's exclusions and waits do not
// carry over.
func (p *passRetry) reset() { *p = passRetry{} }

// wait returns how long to hold before repeating the pass (with bounded random jitter),
// or 0 when the pass must not be repeated.
func (p *passRetry) wait() time.Duration {
	w := comboPassRetryWait(p.earliest, p.rateLimited)
	if w <= 0 {
		return 0
	}
	return addRetryJitter(w)
}

// writeSSEError frames a terminal upstream error as an SSE event for a client
// that asked for a stream. The body is the same JSON either way; what changes
// is the envelope. Writing the bare document under a text/event-stream
// Content-Type leaves the client with no frame separator it can split on, and
// a strict SSE reader reports the first backslash it meets as `Unrecognized
// token '\\'` — the status, type and code never reach it.
func writeSSEError(cw *committedResponseWriter, statusCode int, body []byte) {
	cw.Header().Set(constants.HeaderContentType, constants.ContentTypeEventStream)
	if cw.responsesClient {
		var errBody struct {
			Error map[string]any `json:"error"`
		}
		if err := json.Unmarshal(body, &errBody); err == nil && errBody.Error != nil {
			if code, _ := errBody.Error["code"].(string); code == "context_length_exceeded" {
				cw.WriteHeader(http.StatusOK)
				_, _ = cw.Write([]byte(translator.FormatResponsesFailedSSE(errBody.Error)))
				if f, ok := cw.ResponseWriter.(http.Flusher); ok {
					f.Flush()
				}
				return
			}
		}
	}
	cw.WriteHeader(statusCode)
	frame := append([]byte("data: "), body...)
	frame = append(frame, '\n', '\n')
	_, _ = cw.Write(frame)
	_, _ = cw.Write([]byte("data: [DONE]\n\n"))
	if f, ok := cw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// writeError answers the client with lastErr, publishing the earliest
// Retry-After the pass collected three ways: the Retry-After header, the
// human-readable suffix on the error message, and the reset_at / retry_after
// pair in the JSON error object. The body fields exist because a client that
// never surfaces headers — a browser SDK, a log-only integration — has no
// other way to learn when the combo becomes usable again.
//
// Without a usable reset the upstream body is forwarded untouched: an invented
// reset instant would send clients into a retry loop against a quota with no
// known end.
func (p *passRetry) writeError(cw *committedResponseWriter, lastErr *upstreamError) {
	if cw.stream {
		writeSSEError(cw, lastErr.StatusCode, lastErr.Body)
		return
	}
	// Set before any branch so the pass-through path below is a JSON body
	// too. The upstream content type is not trusted here: a 429 served as
	// text/html is what makes an SDK report a parse crash instead of a quota.
	cw.Header().Set(constants.HeaderContentType, constants.ContentTypeJSON)
	// earliest is the minimum across every member of the pass, so it only
	// describes lastErr when lastErr is itself rate-limit-class. A config-class
	// terminal must not inherit another member's window.
	if p.earliest > 0 && isRetryAfterEligibleStatus(lastErr.StatusCode) {
		sec := max(ceilSeconds(p.earliest), 1)
		cw.Header().Set("Retry-After", strconv.Itoa(sec))
		retryAt := time.Now().UTC().Add(p.earliest)
		retryHuman := formatRetryAfter(retryAt.Format(time.RFC3339))
		var errBody map[string]any
		if err := json.Unmarshal(lastErr.Body, &errBody); err == nil {
			if errObj, ok := errBody["error"].(map[string]any); ok {
				if msg, _ := errObj["message"].(string); msg != "" {
					errObj["message"] = msg + " (" + retryHuman + ")"
					// The instant has to travel as data, not only as prose:
					// only a human reads "reset after 2m 30s", and a client
					// that never surfaces the header has nothing else left.
					errObj["reset_at"] = retryAt.Format(time.RFC3339)
					errObj["retry_after"] = sec
					updated, _ := json.Marshal(errBody)
					cw.WriteHeader(lastErr.StatusCode)
					cw.Write(updated)
					return
				}
			}
		}
	}
	cw.WriteHeader(lastErr.StatusCode)
	cw.Write(lastErr.Body)
}

// retryAfterWait reports how long the upstream asked the client to wait before
// re-sending. It reads both carriers a rate limit uses — the Retry-After
// response header and the google.rpc.RetryInfo payload in the JSON body — plus
// the quota-reset forms extractRetryAfter already knows. The longest value wins,
// because a wait is only over when every source's window has passed.
func retryAfterWait(ue *upstreamError) (time.Duration, bool) {
	if ue == nil {
		return 0, false
	}
	var longest time.Duration
	found := false
	note := func(d time.Duration, ok bool) {
		if ok && d > longest {
			longest, found = d, true
		}
	}
	note(parseRetryAfterHeader(ue.Header.Get("Retry-After")))
	note(retryInfoDelay(ue.Body))
	// Kiro states its window in AWS-style millisecond carriers rather than
	// Retry-After. Read them here too, so the account cooldown reserved for a
	// Kiro 429 matches the window Kiro's own clients honour.
	note(kiroWaitDelay(ue))
	// extractRetryAfter already resolves quotaResetDelay, "Resets in X" and the
	// retryAfter/retry_after/resetsAt/resets_at fields; re-reading its string
	// keeps one owner of the field names.
	note(parseRetryAfterValue(extractRetryAfter(ue.Body)))
	return longest, found
}

// retryInfoDetail is one google.rpc error detail carrying a retry wait in either
// the camelCase or the ProtoJSON snake_case spelling, on the detail itself or in
// its metadata map.
type retryInfoDetail struct {
	Type            string `json:"@type"`
	RetryDelay      string `json:"retryDelay"`
	RetryDelaySnake string `json:"retry_delay"`
	MetadataMap     struct {
		RetryDelay      string `json:"retryDelay"`
		RetryDelaySnake string `json:"retry_delay"`
	} `json:"metadata"`
}

// retryDelayTier is the spelling precedence a wait is read in: the existing
// camelCase carrier first, the ProtoJSON snake_case carrier as fallback.
type retryDelayTier int

const (
	camelTier retryDelayTier = iota
	snakeTier
)

// fields returns the candidate wait strings for one spelling tier, detail first
// then metadata.
func (d retryInfoDetail) fields(t retryDelayTier) []string {
	if t == camelTier {
		return []string{d.RetryDelay, d.MetadataMap.RetryDelay}
	}
	return []string{d.RetryDelaySnake, d.MetadataMap.RetryDelaySnake}
}

// retryInfoDelay reads the google.rpc.RetryInfo detail a rate-limited Gemini
// request carries. Both the camelCase (retryDelay) and the ProtoJSON snake_case
// (retry_delay) spellings are honored on the detail and in its metadata, with
// the existing valid camelCase value selected before any snake_case fallback —
// the precedence parseStructuredRetryDelayField(detail, allowZero, "retryDelay",
// "retry_delay") pins in upstream router-for-me/CLIProxyAPI@251c401d.
func retryInfoDelay(body []byte) (time.Duration, bool) {
	if len(body) == 0 {
		return 0, false
	}
	var rpcErr struct {
		Error struct {
			Details []retryInfoDetail `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &rpcErr); err != nil {
		return 0, false
	}
	for _, tier := range []retryDelayTier{camelTier, snakeTier} {
		for _, d := range rpcErr.Error.Details {
			for _, raw := range d.fields(tier) {
				if dur, ok := parseDurationString(raw); ok {
					return dur, true
				}
			}
		}
	}
	return 0, false
}

// parseRetryAfterHeader reads an RFC 9110 Retry-After value: delta-seconds or
// an HTTP-date. Anything else — an empty header, a bare word, a date already in
// the past — carries no usable wait.
func parseRetryAfterHeader(v string) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	if secs, err := strconv.Atoi(v); err == nil {
		if secs <= 0 {
			return 0, false
		}
		return time.Duration(secs) * time.Second, true
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d, true
		}
	}
	return 0, false
}

// parseRetryAfterValue reads a Retry-After carried in a JSON body, which
// upstreams spell as an RFC3339 timestamp, a Unix epoch in seconds or
// milliseconds, a Go duration ("120s") or bare seconds ("120").
func parseRetryAfterValue(v string) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		if d := time.Until(t); d > 0 {
			return d, true
		}
		return 0, false
	}
	// A long all-digit value is an epoch, not a delay: 1796000000 seconds is a
	// date, and read as a duration it would be a 57-year wait. A short one
	// ("120") stays the bare-seconds form parseDurationString already reads.
	if len(v) >= 10 && strings.IndexFunc(v, func(r rune) bool { return r < '0' || r > '9' }) < 0 {
		if ts, ok := retryAfterEpochInstant(jsontext.Value(v)); ok {
			if t, err := time.Parse(time.RFC3339, ts); err == nil {
				if d := time.Until(t); d > 0 {
					return d, true
				}
			}
		}
		return 0, false
	}
	return parseDurationString(v)
}

func parseDurationString(v string) (time.Duration, bool) {
	v = strings.TrimRight(strings.TrimSpace(v), ".")
	if v == "" {
		return 0, false
	}
	if d, err := time.ParseDuration(v); err == nil {
		return d, d > 0
	}
	if secs, err := strconv.Atoi(v); err == nil {
		return time.Duration(secs) * time.Second, secs > 0
	}
	return 0, false
}

func ceilSeconds(d time.Duration) int {
	if d <= 0 {
		return 0
	}
	return int((d + time.Second - 1) / time.Second)
}
