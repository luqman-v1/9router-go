package executor

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/log"
)

// Stealth mode: the difference between a browser-login provider that survives
// and one whose account gets muted.
//
// chat.deepseek.com is not an API plan. The credential is a consumer account,
// and everything about the request says whether a real browser made it: the
// header set of the current web client, the client-attestation headers the site
// fetches from its own attestation hosts, how many requests a single account
// makes at once, and whether a conversation is replayed as one growing thread
// or re-sent whole on every turn. The last one is what a sibling implementation
// (snake-aabb-wtf/deepseek-web2api-free) names as the main cause of account
// mutes: re-sending the whole transcript each turn makes every message in the
// upstream session embed all previous turns, a quadratic growth no human client
// produces, and DeepSeek answers account-level enforcement for it — a plain
// JSON 200 carrying `{"data":{"biz_code":5,"biz_msg":"user is muted"}}`.
//
// So stealth mode is six things, all of them observable browser behaviour
// rather than a heuristic:
//
//  1. The fingerprint the current web build sends, including the
//     client-attestation headers (`x-hif-leim` / `x-hif-dliq`) that the real
//     client fetches from `hif-leim.deepseek.com` / `hif-dliq.deepseek.com`.
//  2. One upstream session per client conversation, with only the new tail of
//     the conversation sent on each turn.
//  3. A cap on how many requests one account makes at once, because an agent
//     client dispatches parallel sub-agents and a burst is what turns a busy
//     account into a limited one.
//  4. Recognition of the enforcement bodies (mute, rate-limit hint) so the
//     router cools the account down instead of retrying it.
//  5. A randomized quiet gap between one generation and the next on the same
//     account, because the measured trigger of the account-level restriction
//     is two generations overlapping there — a person types, reads, then
//     types again, and never with a variance of zero.
//  6. Batched, delayed retirement of the sessions that will not be continued,
//     because an instant create-then-delete is a cadence no human client
//     produces. See deepseek_web_delete_queue.go.
//
// It is on by default because a browser-login provider has no other honest
// behaviour, and off per connection (`providerSpecificData.stealth = false`)
// for a diagnosed comparison against the plain path.

const (
	// deepSeekStealthDefaultConcurrency is one generation at a time per
	// account.
	//
	// The measured fact behind the 1: an account with two generations in
	// flight at once — two browser windows, or a window and a gateway —
	// picked up an account-level restriction in under six minutes, while the
	// same account serialized stayed clean. The sibling client that measured
	// it serializes every call for exactly this reason
	// (dsh-deepseek-web-login's allowConcurrent: false). The previous default
	// of 2 allowed exactly the overlap the enforcement reads.
	deepSeekStealthDefaultConcurrency = 1

	// deepSeekStealthDefaultJitterMs mirrors DEEPSEEK_JITTER_SECS (0.4s): a
	// random pause before the first upstream call of a turn. A burst of turns
	// that arrives in lockstep does not look like a person typing.
	deepSeekStealthDefaultJitterMs = 400

	// deepSeekStealthDefaultCallGapMs is the upper bound of the randomized
	// quiet window held after a turn, before the account's slot is freed.
	//
	// A person reads the answer before asking the next question, and the
	// sibling client that measures enforcement serializes its calls behind a
	// randomized 2000-4000ms window. The gap is drawn from the upper half of
	// this bound ([gap/2, gap]) so the default reads as 2-4s.
	deepSeekStealthDefaultCallGapMs = 4000

	// deepSeekStealthQueueWait bounds how long a turn waits for a slot before
	// giving up. Long enough to absorb a fan-out, short enough that a caller
	// waiting behind a stuck turn eventually gets an answer it can act on.
	deepSeekStealthQueueWait = 30 * time.Second
)

type deepSeekStealth struct {
	// enabled turns the whole mode off. Off restores the plain path: the
	// minimal header set this provider shipped with, a fresh session per
	// request, and no attestation fetch.
	enabled bool

	// persistSession keeps one upstream chat session per client conversation
	// and sends only the new tail of each turn.
	persistSession bool

	// maxConcurrency caps in-flight requests per account. 0 disables the cap.
	maxConcurrency int

	// jitter is the upper bound of the random pause before the first upstream
	// call. 0 disables it.
	jitter time.Duration

	// callGap is the upper bound of the randomized quiet window held after a
	// turn before the account's slot is freed. 0 releases immediately.
	callGap time.Duration

	// cookie is the site's own session cookie, as the operator's browser
	// received it. The WAF reads it, and a cookie the site never issued is a
	// request the site does not recognise.
	cookie string

	// deviceID is the id the site knows this client by. The site generates it
	// per browser and keeps it, and the settings calls carry it.
	deviceID string
}

// deepSeekStealthFor reads the per-connection stealth options.
//
// Every knob defaults to the browser-parity value, so a connection that
// configures nothing gets the stealth path. Only an explicit `stealth: false`
// opts out.
func deepSeekStealthFor(connData map[string]any) deepSeekStealth {
	stealth := deepSeekStealth{
		enabled:        deepSeekConnBool(connData, "stealth", true),
		persistSession: deepSeekConnBool(connData, "persistSession", true),
		maxConcurrency: deepSeekConnInt(connData, "maxConcurrency", deepSeekStealthDefaultConcurrency),
		jitter:         time.Duration(deepSeekConnInt(connData, "jitterMs", deepSeekStealthDefaultJitterMs)) * time.Millisecond,
		callGap:        time.Duration(deepSeekConnInt(connData, "callGapMs", deepSeekStealthDefaultCallGapMs)) * time.Millisecond,
		cookie:         deepSeekConnString(connData, "deepSeekCookie"),
		deviceID:       deepSeekConnString(connData, "deepSeekDeviceId"),
	}
	if !stealth.enabled {
		return deepSeekStealth{}
	}
	if stealth.maxConcurrency < 0 {
		stealth.maxConcurrency = 0
	}
	if stealth.jitter < 0 {
		stealth.jitter = 0
	}
	if stealth.callGap < 0 {
		stealth.callGap = 0
	}
	return stealth
}

func deepSeekConnBool(connData map[string]any, key string, fallback bool) bool {
	if connData == nil {
		return fallback
	}
	switch value := connData[key].(type) {
	case bool:
		return value
	case float64:
		return value != 0
	case int:
		return value != 0
	case string:
		parsed, err := strconv.ParseBool(strings.TrimSpace(value))
		if err == nil {
			return parsed
		}
	}
	return fallback
}

func deepSeekConnInt(connData map[string]any, key string, fallback int) int {
	if connData == nil {
		return fallback
	}
	switch value := connData[key].(type) {
	case int:
		return value
	case float64:
		return int(value)
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(value)); err == nil {
			return parsed
		}
	}
	return fallback
}

func deepSeekConnString(connData map[string]any, key string) string {
	if connData == nil {
		return ""
	}
	value, _ := connData[key].(string)
	return strings.TrimSpace(value)
}

const deepSeekWebUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/152.0.0.0 Safari/537.36"

// DeepSeekWebUserAgent is the exported user agent, for the dashboard probe.
//
// The probe and the executor have to present the same build: a credential
// judged against one browser and then used from another is a credential whose
// verdict does not hold.
func DeepSeekWebUserAgent() string { return deepSeekWebUserAgent }

const deepSeekWebClientVersion = "2.10.0"

func deepSeekBrowserHeaders(origin string, extra map[string]string) map[string]string {
	headers := deepSeekAPIBaseHeaders(origin)
	for k, v := range extra {
		headers[k] = v
	}
	return headers
}

func deepSeekPlainHeaders(origin string, extra map[string]string) map[string]string {
	headers := map[string]string{
		"accept":             "*/*",
		"accept-language":    "en-US,en;q=0.9",
		"origin":             origin,
		"referer":            origin + "/",
		"user-agent":         deepSeekWebUserAgent,
		"x-client-bundle-id": "com.deepseek.chat",
		"x-client-locale":    "en_US",
		"x-client-platform":  "web",
		"x-client-version":   deepSeekWebClientVersion,
	}
	for k, v := range extra {
		headers[k] = v
	}
	return headers
}

// DeepSeekBrowserHeaders is the exported fingerprint, for the dashboard probe.
//
// The probe and the executor must judge a credential against the same headers,
// or a probe that passes says nothing about whether the turn will: a header set
// maintained in two places drifts, and the drift shows up as a credential the
// dashboard calls valid and the executor is then refused for.
func DeepSeekBrowserHeaders() map[string]string {
	return deepSeekBrowserHeaders(deepSeekWebBase, nil)
}

func deepSeekPause(ctx context.Context, window time.Duration) {
	if window <= 0 {
		return
	}
	delay := time.Duration(rand.Int64N(int64(window)))
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
}

var deepSeekTurnGapFn = func(upper time.Duration) time.Duration {
	if upper <= 0 {
		return 0
	}
	half := upper / 2
	return half + time.Duration(rand.Int64N(int64(half)+1))
}

func deepSeekReleaseAfterTurn(release func(), gap time.Duration) {
	delay := deepSeekTurnGapFn(gap)
	if delay <= 0 {
		release()
		return
	}
	time.AfterFunc(delay, release)
}

type deepSeekGate struct {
	mu    sync.Mutex
	slots map[string]chan struct{}
}

var deepSeekGates = &deepSeekGate{slots: make(map[string]chan struct{})}

func (g *deepSeekGate) acquire(ctx context.Context, key string, capacity int, wait time.Duration) (func(), error) {
	if capacity <= 0 || key == "" {
		return func() {}, nil
	}

	slots := g.slotsFor(key, capacity)

	// A free slot is taken before any timer is armed. With the wait and the
	// slot both ready, select picks at random, so a zero or short wait would
	// otherwise reject a request the account could serve right now.
	select {
	case slots <- struct{}{}:
		return deepSeekGateRelease(slots), nil
	default:
	}

	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, fmt.Errorf("deepseek-web: %d requests already in flight for this account; waited %s", capacity, wait)
	}

	return deepSeekGateRelease(slots), nil
}

func deepSeekGateRelease(slots chan struct{}) func() {
	var once sync.Once
	return func() {
		once.Do(func() { <-slots })
	}
}

func (g *deepSeekGate) slotsFor(key string, capacity int) chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	slots, ok := g.slots[key]
	if !ok {
		slots = make(chan struct{}, capacity)
		g.slots[key] = slots
	}
	return slots
}

func deepSeekStealthLog(stealth deepSeekStealth, reused bool) {
	if !stealth.enabled {
		log.Debug("deepseek-web", "stealth disabled for this connection")
		return
	}
	log.Debug("deepseek-web", "stealth turn",
		"session_reused", reused,
		"persist_session", stealth.persistSession,
		"max_concurrency", stealth.maxConcurrency,
		"jitter_ms", stealth.jitter.Milliseconds(),
		"call_gap_ms", stealth.callGap.Milliseconds(),
	)
}
