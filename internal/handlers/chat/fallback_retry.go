package chat

import (
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/translator"
)

func resolveProtocol(endpoint string) string {
	if endpoint == "/v1/messages" {
		return "Claude-Messages"
	}
	if strings.Contains(endpoint, "gemini") {
		return "Gemini"
	}
	return "OpenAI-Chat"
}

func resolveCacheSource(u *translator.OpenAIUsage) string {
	if u != nil && (u.CachedTokens > 0 || (u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens > 0)) {
		return "Upstream (Provider)"
	}
	return "None"
}

// extractErrorText attempts to extract a human-readable error message from an upstream error JSON body.
// Returns "" when the body isn't parseable or has no message field.
func extractErrorText(body []byte) string {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
			Code    any    `json:"code"`
			Status  string `json:"status"`
			Details []struct {
				Reason string `json:"reason"`
			} `json:"details"`
		} `json:"error"`
		Message string `json:"message"`
		Code    any    `json:"code"`
	}
	if err := json.Unmarshal(body, &parsed); err == nil {
		var parts []string
		if parsed.Error.Message != "" {
			parts = append(parts, parsed.Error.Message)
		} else if parsed.Message != "" {
			parts = append(parts, parsed.Message)
		}
		if parsed.Error.Status != "" {
			parts = append(parts, parsed.Error.Status)
		}
		for _, d := range parsed.Error.Details {
			if d.Reason != "" {
				parts = append(parts, d.Reason)
			}
		}
		// The structured code is part of what the classifier reads: a 400 is
		// only a spent balance when the upstream's own code says so, and that
		// code rides in error.code, not in the prose (providers.ClassifyError).
		if code := creditErrorCodeString(parsed.Error.Code, parsed.Code); code != "" {
			parts = append(parts, code)
		}
		if len(parts) > 0 {
			return strings.Join(parts, " ")
		}
	}
	trimmed := bytes.TrimSpace(body)
	if bytes.HasPrefix(trimmed, []byte("<!DOCTYPE html")) || bytes.HasPrefix(trimmed, []byte("<html")) {
		lower := strings.ToLower(string(trimmed))
		if strings.Contains(lower, "cloudflare") || strings.Contains(lower, "attention required") {
			return "Cloudflare WAF challenge (Attention Required!): check User-Agent or network proxy"
		}
		if titleStart := strings.Index(lower, "<title>"); titleStart != -1 {
			titleEnd := strings.Index(lower[titleStart:], "</title>")
			if titleEnd != -1 {
				return "upstream returned HTML: " + strings.TrimSpace(string(trimmed[titleStart+7:titleStart+titleEnd]))
			}
		}
		return "upstream returned HTML error page"
	}
	return ""
}

// creditErrorCodeString renders a structured error code for the classifier. A
// numeric code says nothing about billing and a non-string is not a code, so
// both yield "". error.code wins over the top-level code, the same precedence
// providers.BodyErrorCode uses.
func creditErrorCodeString(codes ...any) string {
	for _, v := range codes {
		if s, ok := v.(string); ok {
			if s = strings.TrimSpace(s); s != "" {
				return s
			}
		}
	}
	return ""
}

var (
	resetsInRegex           = regexp.MustCompile(`(?i)resets?\s+in\s+([0-9hms\.]+)`)
	codebuddyResetDateRegex = regexp.MustCompile(`(?i)(\d{4}-\d{2}-\d{2})\s+(\d{2}:\d{2}:\d{2})(?:\s*UTC\+?([0-9:]+))?`)
)

const (
	minResetCooldown = 5 * time.Second
	maxResetCooldown = 2 * time.Hour
)

// extractResetDuration attempts to extract a structured reset duration from an error payload.
// It parses:
// 1. Google RPC ErrorInfo metadata: quotaResetDelay / quota_reset_delay ("1h12m28.109534319s")
// 2. Text message patterns: "Resets in 1h12m28s."
// 3. Clamps duration between 5 seconds and 2 hours to prevent deadlock / indefinite lockout.
func extractResetDuration(body []byte) (time.Duration, bool) {
	if len(body) == 0 {
		return 0, false
	}

	// 1. Google RPC error details
	var rpcErr struct {
		Error struct {
			Message string `json:"message"`
			Details []struct {
				Metadata map[string]string `json:"metadata"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &rpcErr); err == nil {
		for _, d := range rpcErr.Error.Details {
			delayStr := d.Metadata["quotaResetDelay"]
			if delayStr == "" {
				delayStr = d.Metadata["quota_reset_delay"]
			}
			if delayStr != "" {
				delayStr = strings.TrimRight(delayStr, ".")
				if dur, err := time.ParseDuration(delayStr); err == nil && dur > 0 {
					return clampResetDuration(dur), true
				}
			}
		}
		if rpcErr.Error.Message != "" {
			if matches := resetsInRegex.FindStringSubmatch(rpcErr.Error.Message); len(matches) > 1 {
				raw := strings.TrimRight(matches[1], ".")
				if dur, err := time.ParseDuration(raw); err == nil && dur > 0 {
					return clampResetDuration(dur), true
				}
			}
		}
	}

	// 2. Fallback regex on raw body string
	if matches := resetsInRegex.FindSubmatch(body); len(matches) > 1 {
		raw := strings.TrimRight(string(matches[1]), ".")
		if dur, err := time.ParseDuration(raw); err == nil && dur > 0 {
			return clampResetDuration(dur), true
		}
	}

	// 3. CodeBuddy date-time pattern (e.g. 2026-09-28 14:30:00 or with UTC offset)
	if matches := codebuddyResetDateRegex.FindSubmatch(body); len(matches) > 2 {
		dateStr := string(matches[1])
		timeStr := string(matches[2])
		tzOffset := "+08:00"
		if len(matches) > 3 && len(matches[3]) > 0 {
			tz := string(matches[3])
			if !strings.Contains(tz, ":") {
				if num, err := strconv.Atoi(tz); err == nil {
					tzOffset = fmt.Sprintf("+%02d:00", num)
				}
			} else if !strings.HasPrefix(tz, "+") && !strings.HasPrefix(tz, "-") {
				tzOffset = "+" + tz
			} else {
				tzOffset = tz
			}
		}
		if tm, err := time.Parse(time.RFC3339, fmt.Sprintf("%sT%s%s", dateStr, timeStr, tzOffset)); err == nil {
			dur := time.Until(tm)
			if dur > 0 {
				return clampResetDuration(dur), true
			}
		}
	}

	return 0, false
}

func clampResetDuration(dur time.Duration) time.Duration {
	if dur < minResetCooldown {
		return minResetCooldown
	}
	if dur > maxResetCooldown {
		return maxResetCooldown
	}
	return dur
}

// maxRetryHintDelay bounds a relative retry hint. A per-request throttle is
// seconds, and a quota window that names a length rather than an instant is not
// something a client can schedule against past a day — an adversarial or
// malformed upstream must not be able to park an account for a week (OmniRoute
// MAX_SHORT_RETRY_HINT_MS).
const maxRetryHintDelay = 24 * time.Hour

// maxRetryAfterInstant is how far ahead an absolute reset instant may sit.
// A quota window is hours at most; an instant years out is a malformed or
// hostile value, and reading one produced a header and a body naming two
// different dates (the wait overflowed int64 on its way to the header).
const maxRetryAfterInstant = 365 * 24 * time.Hour

// extractRetryAfter extracts a retryAfter ISO timestamp from an upstream error JSON body.
// The quota-reset forms (quotaResetDelay, "Resets in X", the CodeBuddy date) win, as
// they always have. Failing those, the common field names are read in whatever shape
// the upstream sent them: an RFC3339 string, a Unix epoch in seconds or milliseconds,
// a numeric string, or a relative delay in seconds or milliseconds. The field names
// and their precedence follow OmniRoute main 332e93b95
// `open-sse/services/retryAfterJson.ts` (secondary reference, not decolua parity).
//
// Returns "" when nothing usable is found: a timestamp already in the past, a
// non-finite number, or a relative delay past maxRetryHintDelay.
func extractRetryAfter(body []byte) string {
	if dur, ok := extractResetDuration(body); ok {
		return time.Now().UTC().Add(dur).Format(time.RFC3339)
	}
	var parsed struct {
		ResetsAt     jsontext.Value `json:"resetsAt"`
		ResetsAlt    jsontext.Value `json:"resets_at"`
		RetryAfter   jsontext.Value `json:"retryAfter"`
		RetryAlt     jsontext.Value `json:"retry_after"`
		RetryAfterMs jsontext.Value `json:"retryAfterMs"`
		RetryAltMs   jsontext.Value `json:"retry_after_ms"`
		Error        struct {
			ResetsAt     jsontext.Value `json:"resetsAt"`
			ResetsAlt    jsontext.Value `json:"resets_at"`
			RetryAfter   jsontext.Value `json:"retryAfter"`
			RetryAlt     jsontext.Value `json:"retry_after"`
			RetryAfterMs jsontext.Value `json:"retryAfterMs"`
			RetryAltMs   jsontext.Value `json:"retry_after_ms"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return ""
	}
	// An absolute instant beats a relative delay: it names the moment the window
	// ends, while a delay is only a length measured from a clock the upstream does
	// not share.
	for _, raw := range []jsontext.Value{
		parsed.ResetsAt, parsed.ResetsAlt, parsed.Error.ResetsAt, parsed.Error.ResetsAlt,
	} {
		if ts, ok := retryAfterResetInstant(raw); ok {
			return ts
		}
	}
	// The string carriers are returned exactly as the upstream wrote them: the
	// grammar behind them (RFC3339, a Go duration, bare seconds) belongs to
	// retryAfterWait's parseRetryAfterValue, and re-encoding a duration as an
	// instant here is what truncated a sub-second wait away (#491).
	for _, raw := range []jsontext.Value{
		parsed.RetryAfter, parsed.RetryAlt, parsed.Error.RetryAfter, parsed.Error.RetryAlt,
	} {
		if s, ok := unquoteJSON(raw); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	for _, raw := range []jsontext.Value{
		parsed.RetryAfterMs, parsed.RetryAltMs, parsed.Error.RetryAfterMs, parsed.Error.RetryAltMs,
	} {
		if ts, ok := retryAfterDelayInstant(raw, time.Millisecond); ok {
			return ts
		}
	}
	// `retry_after` / `retryAfter` in whole seconds is a distinct carrier from
	// `retry_after_ms` / `retryAfterMs` (routerai and similar gateways); the
	// string form was already read above as an instant.
	for _, raw := range []jsontext.Value{
		parsed.RetryAlt, parsed.Error.RetryAlt, parsed.RetryAfter, parsed.Error.RetryAfter,
	} {
		if ts, ok := retryAfterDelayInstant(raw, time.Second); ok {
			return ts
		}
	}
	return ""
}

// retryAfterResetInstant reads an absolute reset instant: an RFC3339 string, a
// Unix epoch in seconds or milliseconds, or a numeric string of either.
func retryAfterResetInstant(raw jsontext.Value) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	if raw.Kind() == '"' {
		s, ok := unquoteJSON(raw)
		if !ok {
			return "", false
		}
		s = strings.TrimSpace(s)
		if ts, err := time.Parse(time.RFC3339, s); err == nil {
			return retryAfterInstantString(ts)
		}
		raw = jsontext.Value(strconv.Quote(s))
	}
	return retryAfterEpochInstant(raw)
}

// retryAfterEpochInstant reads a Unix epoch in seconds or milliseconds, written
// as a number or as an all-digit string. A value at or before now carries no wait,
// and neither does a number too large to be a date.
func retryAfterEpochInstant(raw jsontext.Value) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	if raw.Kind() == '"' {
		s, ok := unquoteJSON(raw)
		if !ok {
			return "", false
		}
		s = strings.TrimSpace(s)
		if s == "" || strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
			return "", false
		}
		raw = jsontext.Value(s)
	}
	secs, frac, ok := retryAfterNumber(raw)
	if !ok {
		return "", false
	}
	// Past the second scale the value is milliseconds. Anything larger is
	// refused by the horizon in retryAfterInstantString, which is what keeps a
	// far-future date from overflowing the wait.
	if secs >= 1e12 {
		secs /= 1000
	}
	instant := time.Unix(secs, 0).UTC()
	if frac != "" {
		if ns, err := strconv.ParseInt(frac, 10, 64); err == nil {
			instant = instant.Add(time.Duration(ns))
		}
	}
	return retryAfterInstantString(instant)
}

// unquoteJSON reads a JSON string value.
func unquoteJSON(raw jsontext.Value) (string, bool) {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

// retryAfterDelayInstant reads a relative hint — a number, or a numeric string,
// in milliseconds or seconds — and returns the instant it ends at, capped at
// maxRetryHintDelay.
func retryAfterDelayInstant(raw jsontext.Value, unit time.Duration) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	if raw.Kind() == '"' {
		s, ok := unquoteJSON(raw)
		if !ok {
			return "", false
		}
		raw = jsontext.Value(strings.TrimSpace(s))
	}
	secs, frac, ok := retryAfterNumber(raw)
	if !ok {
		return "", false
	}
	d := time.Duration(secs) * unit
	if frac != "" {
		if scaled, err := strconv.ParseInt(frac, 10, 64); err == nil {
			// The fractional digits are a fraction of the unit, so they scale by
			// the unit's own precision, not by nanoseconds.
			d += time.Duration(scaled) * unit / time.Duration(pow10Int(len(frac)))
		}
	}
	if d <= 0 || d > maxRetryHintDelay {
		return "", false
	}
	return time.Now().UTC().Add(d).Format(time.RFC3339), true
}

// retryAfterNumber reads a JSON number as whole units plus its fractional digits.
// It rejects what is not a finite positive number, so 1e999, -1 and a bare word
// all read as "no hint".
func retryAfterNumber(raw jsontext.Value) (int64, string, bool) {
	if len(raw) == 0 || raw.Kind() == '"' {
		return 0, "", false
	}
	f, err := strconv.ParseFloat(string(raw), 64)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) || f <= 0 {
		return 0, "", false
	}
	whole, frac, _ := strings.Cut(string(raw), ".")
	secs, err := strconv.ParseInt(whole, 10, 64)
	if err != nil || secs <= 0 {
		return 0, "", false
	}
	return secs, frac, true
}

func pow10Int(n int) int64 {
	p := int64(1)
	for range n {
		p *= 10
	}
	return p
}

// retryAfterInstantString accepts an instant only while it is still ahead and
// inside maxRetryAfterInstant, and reports it in UTC. The horizon is what keeps
// the header, the body's reset_at and the upstream's own instant in agreement:
// an unbounded wait overflowed ceilSeconds, so the client read "retry in 1
// second" beside a reset dated centuries out.
func retryAfterInstantString(ts time.Time) (string, bool) {
	now := time.Now()
	if !ts.After(now) || ts.Sub(now) > maxRetryAfterInstant {
		return "", false
	}
	return ts.UTC().Format(time.RFC3339), true
}

// formatRetryAfter formats an ISO timestamp into a human-readable "reset after Xm Ys" string.
// Returns "" when the timestamp is empty, unparseable, or in the past.
func formatRetryAfter(isoTimestamp string) string {
	if isoTimestamp == "" {
		return ""
	}
	parsed, err := time.Parse(time.RFC3339, isoTimestamp)
	if err != nil {
		return ""
	}
	// time.Until is a Duration in nanoseconds. Dividing by 1000 yielded
	// milliseconds, so a 150s cooldown read as "reset after 41399h" and
	// contradicted the Retry-After header sent alongside it.
	remaining := time.Until(parsed)
	if remaining <= 0 {
		return "reset after 0s"
	}
	totalSec := int((remaining + time.Second - 1) / time.Second) // ceil
	h := totalSec / 3600
	m := (totalSec % 3600) / 60
	s := totalSec % 60
	var parts []string
	if h > 0 {
		parts = append(parts, fmt.Sprintf("%dh", h))
	}
	if m > 0 {
		parts = append(parts, fmt.Sprintf("%dm", m))
	}
	if s > 0 || len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("%ds", s))
	}
	return "reset after " + strings.Join(parts, " ")
}
