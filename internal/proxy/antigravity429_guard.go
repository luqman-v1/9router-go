package proxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/headerquota"
	"9router/proxy/internal/log"
)

// Bounds how many times one client request may hit Antigravity's 429 wall,
// and answers an identical re-send of a refused request locally. Ported from
// upstream decolua/9router 2ed59a16 (open-sse/services/antigravity429Guard.js
// plus the executor's beforeUpstreamFetch / beforeUpstreamRetry hooks).
//
// Cloud Code answers some requests with a bare 429 RESOURCE_EXHAUSTED — no
// retry hint, no quota detail — whatever the account's quota: the refusal
// follows the request content. Without a bound, the in-lane re-send, the
// combo rotation and the client's own retry multiply that single refusal
// into dozens of upstream calls, which is the pattern that gets an account
// flagged.
//
// Two guards live here:
//   - a per-request budget of upstream 429s (default 2: the call plus one
//     re-send), after which the 429 goes back to the caller as-is;
//   - a short-lived, in-memory record of request bodies that spent that
//     budget: an identical re-send is answered locally (zero upstream calls)
//     until the block expires. The block follows the upstream Retry-After
//     hint when there is one; without a hint it starts at 2 min and doubles
//     on each repeat, up to 30 min.

const (
	// antigravity429AttemptsDefault is the per-request budget of upstream
	// 429s: the call plus one re-send.
	antigravity429AttemptsDefault = 2
	antigravity429AttemptsMax     = 12

	antigravityRefusalBlockBase    = 2 * time.Minute
	antigravityRefusalBlockMax     = 30 * time.Minute
	antigravityRefusalStrikeWindow = time.Hour
	antigravityRefusalMaxEntries   = 500
	antigravityRefusalReplayMarker = "9router is not resending it to Antigravity"
)

// antigravity429Budget counts the upstream 429s one client request may spend
// on the Antigravity lane. Upstream keys the counter to the request body and
// threads it through every host attempt of one execute(); in this fork the
// only in-lane re-send is ForwardGemini's moved-systemInstruction retry, so
// the counter rides the single ForwardGemini call.
type antigravity429Budget struct {
	max   int
	count int
}

// spend records one upstream 429 and reports whether another in-lane re-send
// is still inside the budget.
func (b *antigravity429Budget) spend() bool {
	b.count++
	return b.count < b.max
}

// antigravity429AttemptBudget reads ANTIGRAVITY_MAX_429_ATTEMPTS: upstream
// 429s tolerated per request (1..12, default 2).
func antigravity429AttemptBudget() int {
	raw, err := strconv.Atoi(strings.TrimSpace(os.Getenv("ANTIGRAVITY_MAX_429_ATTEMPTS")))
	if err != nil || raw < 1 {
		return antigravity429AttemptsDefault
	}
	return min(raw, antigravity429AttemptsMax)
}

// antigravityRefusalEntry is one remembered refusal: the request content is
// blocked for this account until blockedUntil, with strikes counting repeats
// inside the strike window.
type antigravityRefusalEntry struct {
	blockedUntil time.Time
	strikes      int
}

// antigravityRefusalView is the active-block snapshot a re-send is answered
// with.
type antigravityRefusalView struct {
	RemainingMS int64
	Strikes     int
}

type antigravity429Guard struct {
	mu       sync.Mutex
	refusals map[string]antigravityRefusalEntry
}

// antigravity429GuardState is process-wide, like the upstream module-level
// Map: a block must outlive the request that earned it.
var antigravity429GuardState = &antigravity429Guard{refusals: make(map[string]antigravityRefusalEntry)}

// antigravityFingerprintRequest builds the stable key for "the same request
// to the same account": connection + target model + request content. Per-call
// ids (requestId, sessionId, project) are left out so a client retry of the
// same body maps to the same key. An unparseable envelope returns "".
func antigravityFingerprintRequest(accountID string, envelope []byte) string {
	var outer struct {
		Model   string `json:"model"`
		Request struct {
			SystemInstruction jsontext.Value `json:"systemInstruction"`
			Contents          jsontext.Value `json:"contents"`
			Tools             jsontext.Value `json:"tools"`
			ToolConfig        jsontext.Value `json:"toolConfig"`
			GenerationConfig  jsontext.Value `json:"generationConfig"`
		} `json:"request"`
	}
	if err := json.Unmarshal(envelope, &outer); err != nil {
		return ""
	}
	material := []jsontext.Value{
		jsontext.Value(strconv.Quote(accountID)),
		jsontext.Value(strconv.Quote(outer.Model)),
		antigravityJSONOrNull(outer.Request.SystemInstruction),
		antigravityJSONOrNull(outer.Request.Contents),
		antigravityJSONOrNull(outer.Request.Tools),
		antigravityJSONOrNull(outer.Request.ToolConfig),
		antigravityJSONOrNull(outer.Request.GenerationConfig),
	}
	encoded, err := json.Marshal(material)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// antigravityJSONOrNull renders an absent member as null, matching upstream's
// `?? null` so a missing tools member and an explicit null hash the same.
func antigravityJSONOrNull(v jsontext.Value) jsontext.Value {
	if len(v) == 0 {
		return jsontext.Value("null")
	}
	return v
}

// antigravityRemember429Refusal records that key spent its 429 budget.
// hintMs is the delay Google stated (Retry-After), when it stated one; it is
// honoured (capped at 30 min) instead of the escalating default.
func antigravityRemember429Refusal(key string, hintMs int64) {
	if key == "" {
		return
	}
	now := time.Now()
	antigravity429GuardState.mu.Lock()
	defer antigravity429GuardState.mu.Unlock()

	previous := antigravity429GuardState.refusals[key]
	strikes := 1
	if !previous.blockedUntil.IsZero() && !previous.blockedUntil.Add(antigravityRefusalStrikeWindow).Before(now) {
		strikes = previous.strikes + 1
	}
	block := antigravityRefusalBlockBase
	if hintMs > 0 {
		block = time.Duration(hintMs) * time.Millisecond
	} else {
		for i := 1; i < strikes && block < antigravityRefusalBlockMax; i++ {
			block *= 2
		}
	}
	if block > antigravityRefusalBlockMax {
		block = antigravityRefusalBlockMax
	}
	// Re-insert so Map order tracks recency for the size cap.
	delete(antigravity429GuardState.refusals, key)
	antigravity429GuardState.refusals[key] = antigravityRefusalEntry{blockedUntil: now.Add(block), strikes: strikes}
	antigravityPruneRefusalsLocked(now)
}

// antigravityActive429Refusal reports the active block for key, or ok=false
// when the request may go upstream.
func antigravityActive429Refusal(key string) (antigravityRefusalView, bool) {
	if key == "" {
		return antigravityRefusalView{}, false
	}
	antigravity429GuardState.mu.Lock()
	defer antigravity429GuardState.mu.Unlock()
	entry, ok := antigravity429GuardState.refusals[key]
	if !ok || !entry.blockedUntil.After(time.Now()) {
		return antigravityRefusalView{}, false
	}
	return antigravityRefusalView{
		RemainingMS: time.Until(entry.blockedUntil).Milliseconds(),
		Strikes:     entry.strikes,
	}, true
}

// antigravityPruneRefusalsLocked drops entries whose strike window closed and
// caps the map. Caller holds the mutex.
func antigravityPruneRefusalsLocked(now time.Time) {
	for key, entry := range antigravity429GuardState.refusals {
		if entry.blockedUntil.Add(antigravityRefusalStrikeWindow).Before(now) {
			delete(antigravity429GuardState.refusals, key)
		}
	}
	for len(antigravity429GuardState.refusals) > antigravityRefusalMaxEntries {
		// shortcut: Go map iteration is unordered, so this evicts an arbitrary
		// entry rather than the oldest; expired entries are pruned above, so
		// the cap only bites under a sustained flood. Upgrade to an
		// insertion-ordered index if exact recency eviction ever matters.
		anyKey := ""
		for key := range antigravity429GuardState.refusals {
			anyKey = key
			break
		}
		if anyKey == "" {
			break
		}
		delete(antigravity429GuardState.refusals, anyKey)
	}
}

// antigravityRefusalReplayBody renders the local 429 for a blocked re-send,
// in the Google error shape the pipeline already parses.
func antigravityRefusalReplayBody(refusal antigravityRefusalView) []byte {
	seconds := max((refusal.RemainingMS+999)/1000, 1)
	message := fmt.Sprintf(
		"Antigravity refused this exact request with 429 RESOURCE_EXHAUSTED and %s for another %ds (repeat %d), "+
			"to avoid hammering the upstream. If the account still has quota, the upstream is refusing the request "+
			"content itself (for example a third-party agent identity in the system prompt); change the request "+
			"or use another provider.",
		antigravityRefusalReplayMarker, seconds, refusal.Strikes)
	body, err := json.Marshal(map[string]any{
		"error": map[string]any{
			"code":    http.StatusTooManyRequests,
			"message": message,
			"status":  "RESOURCE_EXHAUSTED",
		},
	})
	if err != nil {
		// Deterministic fallback for a message the encoder refuses.
		return []byte(`{"error":{"code":429,"message":"` + antigravityRefusalReplayMarker +
			`","status":"RESOURCE_EXHAUSTED"}}`)
	}
	return body
}

// antigravityRetryAfterHintMS reads the Retry-After header in its seconds
// form (upstream parseRetryHeaders). Anything else — an HTTP date, prose —
// is no hint.
func antigravityRetryAfterHintMS(h http.Header) int64 {
	raw := strings.TrimSpace(h.Get("Retry-After"))
	if raw == "" {
		return 0
	}
	seconds, err := strconv.Atoi(raw)
	if err != nil || seconds <= 0 {
		return 0
	}
	return int64(seconds) * 1000
}

// antigravityRefusalReplay answers an identical re-send of a request the
// upstream already refused. The refusal is a verdict on this request, not on
// the account (upstream parseError maps the replay to 400): it is a Local
// UpstreamError, so no connection is cooled and no quota refresh is spent
// over it.
func antigravityRefusalReplay(ctx context.Context, sendBody []byte) *UpstreamError {
	key := antigravityFingerprintRequest(headerquota.ConnectionIDFromContext(ctx), sendBody)
	refusal, active := antigravityActive429Refusal(key)
	if !active {
		return nil
	}
	log.Warn("gemini", "antigravity refused this exact request again; answering locally instead of re-sending it upstream",
		"strikes", refusal.Strikes, "remaining_ms", refusal.RemainingMS)
	return &UpstreamError{
		StatusCode: http.StatusBadRequest,
		Body:       antigravityRefusalReplayBody(refusal),
		Local:      true,
	}
}

// antigravityRememberBare429Refusal records a bare-429 refusal for the exact
// envelope that was sent.
func antigravityRememberBare429Refusal(ctx context.Context, sendBody []byte, resp *http.Response) {
	if resp == nil {
		return
	}
	key := antigravityFingerprintRequest(headerquota.ConnectionIDFromContext(ctx), sendBody)
	antigravityRemember429Refusal(key, antigravityRetryAfterHintMS(resp.Header))
}
