package chat

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"math"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/errclass"
)

// kiro_retry_after.go reads the wait Kiro states in its own carriers. The Kiro
// IDE reads x-amzn-kiro-ratelimit-retry-after and the body's
// retryAfterMilliseconds; kiro-cli's AWS SDK reads x-amz-retry-after. All are
// milliseconds, unlike RFC 9110's Retry-After (seconds or HTTP-date). None of
// them is a generic upstream carrier, so this file keeps the Kiro-specific
// reading together and the shared retryAfterWait only sees the result.
// Ported from magpie-community/plugins packages/kiro saidWait (community
// reference for Kiro wire behaviour; decolua 9router has no equivalent).

var kiroWaitHeaders = []string{"x-amzn-kiro-ratelimit-retry-after", "x-amz-retry-after"}

// kiroWaitDelay reports the longest wait Kiro named, or false when it named
// none. The 24h cap is shared with other relative hints: a malformed or
// hostile value must not park an account for a week.
func kiroWaitDelay(ue *upstreamError) (time.Duration, bool) {
	if ue == nil {
		return 0, false
	}
	var longest time.Duration
	note := func(d time.Duration, ok bool) {
		if ok && d > longest {
			longest = d
		}
	}
	for _, name := range kiroWaitHeaders {
		note(parseKiroMilliseconds(ue.Header.Get(name)))
	}
	note(kiroBodyWait(ue.Body))
	return longest, longest > 0
}

// parseKiroMilliseconds reads a bare millisecond count. RFC9110's
// parseRetryAfterHeader must not be used here: it would read "12500" as
// 12500 seconds, turning a 12.5s Kiro wait into a 3.5h account park.
func parseKiroMilliseconds(v string) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	ms, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(ms) || math.IsInf(ms, 0) || ms <= 0 {
		return 0, false
	}
	d := time.Duration(ms * float64(time.Millisecond))
	if d <= 0 || d > maxRetryHintDelay {
		return 0, false
	}
	return d, true
}

// kiroBodyWait reads retryAfterMilliseconds at the top level of Kiro's
// refusal and inside its error object. The number grammar comes from the
// shared retryAfterNumber, but the duration is read directly in milliseconds:
// routing it through an RFC3339 instant would truncate a sub-second wait.
func kiroBodyWait(body []byte) (time.Duration, bool) {
	if len(body) == 0 {
		return 0, false
	}
	var parsed struct {
		RetryAfterMilliseconds jsontext.Value `json:"retryAfterMilliseconds"`
		Error                  struct {
			RetryAfterMilliseconds jsontext.Value `json:"retryAfterMilliseconds"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return 0, false
	}
	for _, raw := range []jsontext.Value{
		parsed.RetryAfterMilliseconds, parsed.Error.RetryAfterMilliseconds,
	} {
		if len(raw) == 0 {
			continue
		}
		if raw.Kind() == '"' {
			s, ok := unquoteJSON(raw)
			if !ok {
				continue
			}
			raw = jsontext.Value(strings.TrimSpace(s))
		}
		secs, frac, ok := retryAfterNumber(raw)
		if !ok {
			continue
		}
		d := time.Duration(secs) * time.Millisecond
		if frac != "" {
			if scaled, err := strconv.ParseInt(frac, 10, 64); err == nil {
				d += time.Duration(scaled) * time.Millisecond / time.Duration(pow10Int(len(frac)))
			}
		}
		if d > 0 && d <= maxRetryHintDelay {
			return d, true
		}
	}
	return 0, false
}

// clientRetryAfter is the value published to the caller as Retry-After. The
// upstream's own header keeps precedence; otherwise a Kiro wait is converted
// to whole seconds so a client that only reads the standard header still
// knows when to come back. Other providers keep the old behaviour: an
// unknown wait in a body is not invented into a header.
func clientRetryAfter(ue *upstreamError) string {
	if ue == nil {
		return ""
	}
	if ra := ue.Header.Get("Retry-After"); ra != "" {
		return ra
	}
	if wait, ok := kiroWaitDelay(ue); ok {
		return strconv.Itoa(ceilSeconds(errclass.CapRetryAfter(wait)))
	}
	return ""
}
