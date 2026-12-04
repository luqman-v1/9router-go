package chat

import (
	"strconv"
	"testing"
	"time"
)

// retryAfterBody encodes an absolute retry instant in the shape an upstream
// sends it, and is the single place the chat tests build that body.
//
// The instant is written with sub-second precision on purpose. RFC3339 has
// second precision, so formatting an instant to it truncates: an upstream
// asking for a wait of one second can have that wait cut down to nothing
// when the request lands late in a second, and the router then reads the
// instant as already elapsed and concludes the upstream asked for no wait at
// all. The wait a test asks for has to be the wait the router reads back,
// otherwise the test measures the clock rather than the behaviour.
func retryAfterBody(base time.Time, wait time.Duration) string {
	return `{"error":{"message":"rate limited","retryAfter":"` +
		base.Add(wait).UTC().Format(time.RFC3339Nano) + `"}}`
}

// TestRetryAfterBodyKeepsTheWaitItAsksFor pins the property every test that
// hands the router a retry instant depends on: the wait it encodes is the
// wait the router reads back.
//
// The base is pinned late in a second on purpose. That is where a
// second-precision encoding loses the most — almost the whole requested wait
// — so the assertion fails there and nowhere else, instead of depending on
// where in a second the test happens to start.
func TestRetryAfterBodyKeepsTheWaitItAsksFor(t *testing.T) {
	const want = time.Second
	base := time.Now().Truncate(time.Second).Add(999 * time.Millisecond)

	encoded := retryAfterBody(base, want)
	instant, err := time.Parse(time.RFC3339, extractRetryAfter([]byte(encoded)))
	if err != nil {
		t.Fatalf("the router cannot read the instant %q: %v", encoded, err)
	}
	if got := instant.Sub(base); got < want-time.Second/20 {
		t.Errorf("the encoded wait lost its sub-second part: got %v, want %v", got, want)
	}

	// And the router's own reader finds a usable wait in it.
	ue := &upstreamError{StatusCode: 429, Body: []byte(encoded)}
	got, ok := retryAfterWait(ue)
	if !ok {
		t.Fatalf("the router found no usable wait in %q", encoded)
	}
	if got <= 0 {
		t.Errorf("the router read the wait as already elapsed: %v", got)
	}
}

// TestExtractRetryAfterNumericCarriers pins the shapes an upstream writes a
// retry instruction in beyond the RFC3339 string this router always read. The
// field names, their precedence and the 24h cap on a relative hint follow
// OmniRoute main 332e93b95 `open-sse/services/retryAfterJson.ts` (secondary
// reference, not decolua parity): Meta Muse / CLIProxyAPI quota bodies carry
// `error.resets_at` as an epoch, and OpenAI-compatible gateways carry
// `retry_after_ms` or a numeric `retry_after`.
func TestExtractRetryAfterNumericCarriers(t *testing.T) {
	future := time.Now().UTC().Add(90 * time.Second).Truncate(time.Second)
	iso := future.Format(time.RFC3339)
	epochSec := strconv.FormatInt(future.Unix(), 10)
	epochMs := strconv.FormatInt(future.UnixMilli(), 10)

	tests := []struct {
		name string
		body string
		// want is the instant the router must report, when wantEmpty is false.
		want      time.Time
		wantEmpty bool
		// wantVerbatim is the string the router must return unchanged, for the
		// carriers whose grammar parseRetryAfterValue owns.
		wantVerbatim string
	}{
		{name: "resets_at epoch seconds", body: `{"error":{"resets_at":` + epochSec + `}}`, want: future},
		{name: "resets_at epoch milliseconds", body: `{"resets_at":` + epochMs + `}`, want: future},
		{name: "resets_at numeric string seconds", body: `{"error":{"resets_at":"` + epochSec + `"}}`, want: future},
		{name: "resets_at numeric string milliseconds", body: `{"resetsAt":"` + epochMs + `"}`, want: future},
		{name: "resets_at ISO string", body: `{"error":{"resets_at":"` + iso + `"}}`, want: future},
		{name: "resetsAt ISO string top level", body: `{"resetsAt":"` + iso + `"}`, want: future},
		{name: "top level resets_at wins over a nested one", body: `{"resets_at":` + epochSec + `,"error":{"resets_at":` + strconv.FormatInt(future.Add(time.Hour).Unix(), 10) + `}}`, want: future},

		{name: "retry_after_ms number", body: `{"retry_after_ms":90000}`, want: time.Now().UTC().Add(90 * time.Second)},
		{name: "retryAfterMs numeric string", body: `{"error":{"retryAfterMs":"90000"}}`, want: time.Now().UTC().Add(90 * time.Second)},
		{name: "retry_after numeric seconds", body: `{"retry_after":90}`, want: time.Now().UTC().Add(90 * time.Second)},
		{name: "retryAfter numeric seconds", body: `{"retryAfter":90}`, want: time.Now().UTC().Add(90 * time.Second)},
		{name: "nested retryAfter numeric seconds", body: `{"error":{"retryAfter":90}}`, want: time.Now().UTC().Add(90 * time.Second)},
		// A numeric string `retryAfter` is a delay in seconds, and
		// parseRetryAfterValue reads bare digits as seconds too.
		{name: "retryAfter numeric string seconds", body: `{"error":{"retryAfter":"90"}}`, wantVerbatim: "90"},

		// An RFC3339 `retryAfter` is still the instant it names.
		{name: "retryAfter ISO string is preserved", body: `{"error":{"message":"rate limited","retryAfter":"` + iso + `"}}`, wantVerbatim: iso},
		// A duration `retryAfter` is preserved verbatim for parseRetryAfterValue:
		// re-encoding it here is what cut a sub-second wait to nothing (#491).
		{name: "retryAfter duration string is preserved", body: `{"error":{"retryAfter":"1500ms"}}`, wantVerbatim: "1500ms"},
		{name: "retry_after duration string is preserved", body: `{"retry_after":"90s"}`, wantVerbatim: "90s"},
		// The quota-reset forms keep their priority over every field above.
		{name: "quotaResetDelay still wins", body: `{"error":{"message":"Resets in 2m.","details":[{"metadata":{"quotaResetDelay":"2m0s"}}]},"resets_at":` + epochSec + `}`, want: time.Now().UTC().Add(2 * time.Minute)},
		{name: "resets in prose still wins", body: `{"error":{"message":"Quota exceeded. Resets in 2m."},"retry_after":90}`, want: time.Now().UTC().Add(2 * time.Minute)},

		{name: "past epoch seconds", body: `{"resets_at":1000000000}`, wantEmpty: true},
		{name: "zero epoch", body: `{"resets_at":0}`, wantEmpty: true},
		{name: "negative epoch", body: `{"resets_at":-1000}`, wantEmpty: true},
		{name: "oversized epoch", body: `{"resets_at":99999999999999999999}`, wantEmpty: true},
		{name: "non finite epoch", body: `{"resets_at":1e999}`, wantEmpty: true},
		// A legal RFC3339 date far past any quota window is not a hint: reading
		// it overflowed the wait, so the header said 1 second beside a reset
		// dated centuries out.
		{name: "epoch at the far edge of the RFC3339 range", body: `{"resets_at":253402300799}`, wantEmpty: true},
		{name: "epoch a year and a day out", body: `{"resets_at":` + strconv.FormatInt(time.Now().UTC().Add(maxRetryAfterInstant+24*time.Hour).Unix(), 10) + `}`, wantEmpty: true},
		{name: "ISO string far in the future", body: `{"resets_at":"9999-12-31T23:59:59Z"}`, wantEmpty: true},
		{name: "retry_after far past the horizon", body: `{"retry_after":31536001}`, wantEmpty: true},
		{name: "retry_after_ms past the cap", body: `{"retry_after_ms":172800001}`, wantEmpty: true},
		{name: "retry_after seconds past the cap", body: `{"retry_after":172800}`, wantEmpty: true},
		{name: "retry_after_ms zero", body: `{"retry_after_ms":0}`, wantEmpty: true},
		{name: "retry_after_ms negative", body: `{"retry_after_ms":-500}`, wantEmpty: true},
		{name: "retry_after_ms not a number", body: `{"retry_after_ms":"soon"}`, wantEmpty: true},
		{name: "empty body", body: ``, wantEmpty: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractRetryAfter([]byte(tt.body))
			switch {
			case tt.wantVerbatim != "":
				if got != tt.wantVerbatim {
					t.Errorf("extractRetryAfter() = %q, want %q unchanged", got, tt.wantVerbatim)
				}
			case tt.wantEmpty:
				if got != "" {
					t.Errorf("extractRetryAfter() = %q, want no hint", got)
				}
			default:
				instant, err := time.Parse(time.RFC3339, got)
				if err != nil {
					t.Fatalf("extractRetryAfter() = %q, want an RFC3339 instant: %v", got, err)
				}
				// A relative hint is read against the clock, so allow the second
				// the formatting truncates plus the run's own latency.
				if diff := instant.Sub(tt.want); diff < -2*time.Second || diff > 2*time.Second {
					t.Errorf("extractRetryAfter() = %q, want an instant around %v", got, tt.want)
				}
			}
		})
	}
}

// TestRetryAfterWaitReadsNumericCarriers pins the same shapes through the path
// the cooldown and failover logic actually calls: a numeric hint is only useful
// if retryAfterWait turns it into a wait.
func TestRetryAfterWaitReadsNumericCarriers(t *testing.T) {
	tests := []struct {
		name string
		body string
		want time.Duration
	}{
		{"resets_at epoch seconds", `{"error":{"resets_at":` + strconv.FormatInt(time.Now().UTC().Add(30*time.Second).Unix(), 10) + `}}`, 30 * time.Second},
		{"retry_after_ms", `{"retry_after_ms":45000}`, 45 * time.Second},
		{"retry_after numeric seconds", `{"retry_after":20}`, 20 * time.Second},
		{"retryAfter numeric seconds", `{"retryAfter":20}`, 20 * time.Second},
		{"nested retryAfter numeric seconds", `{"error":{"retryAfter":20}}`, 20 * time.Second},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ue := &upstreamError{StatusCode: 429, Body: []byte(tt.body)}
			got, ok := retryAfterWait(ue)
			if !ok {
				t.Fatalf("retryAfterWait found no wait in %q", tt.body)
			}
			if diff := got - tt.want; diff < -2*time.Second || diff > 2*time.Second {
				t.Errorf("retryAfterWait = %v, want %v (+/-2s)", got, tt.want)
			}
		})
	}
}

// TestRetryAfterWaitFarFutureIsNoWait pins the horizon on the path the client
// sees: an instant past it is no hint at all, so no header and no reset_at can
// disagree about when to retry.
func TestRetryAfterWaitFarFutureIsNoWait(t *testing.T) {
	for _, body := range []string{
		`{"resets_at":253402300799}`,
		`{"resets_at":"9999-12-31T23:59:59Z"}`,
		`{"error":{"resets_at":253402300799}}`,
	} {
		ue := &upstreamError{StatusCode: 429, Body: []byte(body)}
		if got, ok := retryAfterWait(ue); ok {
			t.Errorf("retryAfterWait(%s) = %v, want no wait past the horizon", body, got)
		}
	}
}
