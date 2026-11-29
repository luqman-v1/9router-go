package dashboard

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	json "encoding/json/v2"

	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/schedule"
)

var (
	errReactiveAuthExpired = errors.New("reactive usage authentication expired")
)

// reactiveRateLimited marks a 429 from the usage endpoint. retryAfter is the
// provider's requested delay; the cooldown applied is max(retryAfter, house
// floor) so a 429 can never shorten the failure cooldown.
type reactiveRateLimited struct{ retryAfter time.Duration }

func (e *reactiveRateLimited) Error() string { return "reactive usage rate limited" }

// parseRetryAfter reads a Retry-After header (delta-seconds or HTTP-date). A
// missing, negative or unparseable value yields 0, so the house cooldown still
// applies; an overflowing delta is capped at maxRetryAfter.
const maxRetryAfter = 24 * time.Hour

func parseRetryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.ParseInt(v, 10, 64); err == nil {
		if secs < 0 {
			return 0
		}
		if secs > int64(maxRetryAfter/time.Second) {
			return maxRetryAfter
		}
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := t.Sub(now); d > maxRetryAfter {
			return maxRetryAfter
		} else if d > 0 {
			return d
		}
	}
	return 0
}

// reactiveObservation is one quota reading: the session window's remaining
// fraction and reset deadline, plus whether any blocking (non-session) window
// is spent. Cached per connection so a tick that cannot reach the provider
// still decides from the last known window instead of dropping the cycle.
type reactiveObservation struct {
	remaining    float64
	resetAt      string
	blockingDead bool
}

// DashboardReactiveDeps is the production ReactiveDeps: it reads the stored
// connection, refreshes its OAuth token through the chat handler (the same
// single-flight path real traffic uses), observes the quota window over the
// connection's own scoped client, and only then asks the scheduler's decision
// function whether a ping is due.
type DashboardReactiveDeps struct {
	chatH *chat.ChatHandler
}

// NewDashboardReactiveDeps builds the adapter. chatH is the same instance the
// routes serve; a nil handler makes every tick a no-op rather than a panic.
func NewDashboardReactiveDeps(chatH *chat.ChatHandler) *DashboardReactiveDeps {
	return &DashboardReactiveDeps{chatH: chatH}
}

// reactiveObsCache is the last reading per provider:connection. Bounded by the
// number of configured connections and overwritten every tick.
var (
	reactiveObsMu sync.RWMutex
	reactiveObs   = map[string]reactiveObservation{}
)

// pruneReactiveObs drops cache entries for connections that are no longer
// enabled, so a removed or opted-out connection cannot leave state behind. It
// takes the full keep set (every enabled provider:connection this pass) — a
// per-connection keep set would delete the peer baselines the other
// connections need for Codex drift and Claude catch-up.
func pruneReactiveObs(keep map[string]struct{}) {
	reactiveObsMu.Lock()
	defer reactiveObsMu.Unlock()
	for k := range reactiveObs {
		if _, ok := keep[k]; !ok {
			delete(reactiveObs, k)
		}
	}
}

// PruneReactiveObservations drops cached observations for connections that are
// no longer enabled. The scheduler calls it once per pass with the full enabled
// set; keep is keyed by "provider:connID".
func PruneReactiveObservations(keep map[string]struct{}) { pruneReactiveObs(keep) }

// ReactiveTick implements schedule.ReactiveDeps.
func (d *DashboardReactiveDeps) ReactiveTick(ctx context.Context, provider, connID string, cfg schedule.Config, last schedule.ReactiveState, ping schedule.PingFunc) (schedule.ReactiveState, bool, error) {
	if d == nil || d.chatH == nil || ping == nil || !cfg.Connections[connID] {
		return last, false, nil
	}
	now := time.Now().UTC()
	// Pruning is the scheduler's job, once per pass, against the full enabled
	// set (see PruneReactiveObservations). A per-connection prune here would
	// delete the peer baselines the other connections need.
	if last.FailedAt != "" && now.Before(parseReactiveTime(last.FailedAt)) {
		return last, false, nil
	}
	token, client, err := d.reactiveCredentials(ctx, provider, connID)
	if err != nil {
		// An OAuth refresh failure is a connection failure: cool down, do not
		// retry the refresh every tick.
		return failedReactiveState(last, now, err), false, err
	}
	if token == "" || client == nil {
		return last, false, nil
	}
	key := provider + ":" + connID
	reactiveObsMu.RLock()
	cached := reactiveObs[key]
	reactiveObsMu.RUnlock()
	obs, err := d.observe(ctx, provider, connID, token, client, cached, last, now)
	if err != nil {
		// A usage read failure (unreachable provider, 5xx) is a connection
		// failure too: cool down rather than hammering the endpoint. A 429
		// extends the cooldown to the provider's Retry-After when it is longer.
		return failedReactiveState(last, now, err), false, err
	}
	if schedule.ReactiveExhausted(obs.remaining) || obs.blockingDead {
		d.storeObservation(key, obs)
		return last, false, nil
	}
	shouldPing, resetAt := schedule.ShouldReactivePing(provider, last, cached.resetAt, obs.resetAt, now)
	if !shouldPing {
		d.storeObservation(key, obs)
		return last, false, nil
	}
	state := last
	if err := ping(ctx, provider, connID); err != nil {
		// The ping failed, so nothing was consumed: the deadline that was due
		// stays unmarked and cached, so the catch-up fires again after the
		// cooldown. The fresh reading is dropped for now.
		return failedReactiveState(last, now, err), false, err
	}
	// The ping succeeded: the fresh reading becomes both the cache baseline and
	// the marked window.
	d.storeObservation(key, obs)
	state.LastPingAt = now.UTC().Format(time.RFC3339Nano)
	state.LastResetAt = resetAt
	state.FailedAt = ""
	return state, true, nil
}

// storeObservation records one reading as the connection's cache baseline.
func (d *DashboardReactiveDeps) storeObservation(key string, obs reactiveObservation) {
	reactiveObsMu.Lock()
	reactiveObs[key] = obs
	reactiveObsMu.Unlock()
}

// failedReactiveState records a failure marker so the cooldown applies. A 429
// extends the marker to the provider's Retry-After when that is longer than the
// house cooldown, so the next tick waits until ReactiveCooldownEnd.
func failedReactiveState(last schedule.ReactiveState, now time.Time, cause error) schedule.ReactiveState {
	var requested time.Duration
	var rl *reactiveRateLimited
	if errors.As(cause, &rl) {
		requested = rl.retryAfter
	}
	last.FailedAt = schedule.ReactiveCooldownEnd(now, requested).UTC().Format(time.RFC3339Nano)
	return last
}

// reactiveCredentials resolves the connection's current access token and the
// http client its proxy pool mandates. The token goes through the chat
// handler's single-flight refresh so a reactive tick can never spend a refresh
// token real traffic just rotated.
func (d *DashboardReactiveDeps) reactiveCredentials(ctx context.Context, provider, connID string) (string, *http.Client, error) {
	conn, err := d.chatH.Repo.GetProviderConnectionByID(connID)
	if err != nil {
		return "", nil, err
	}
	// Eligibility is the connection row, not the settings map: an inactive,
	// removed or non-oauth connection must never be pinged.
	if conn == nil || conn.Provider != provider || conn.AuthType != "oauth" || conn.IsActive != 1 {
		return "", nil, nil
	}
	var data chat.ConnectionData
	if conn.Data != "" {
		if err := json.Unmarshal([]byte(conn.Data), &data); err != nil {
			return "", nil, err
		}
	}
	data.AuthType = conn.AuthType
	token := strings.TrimSpace(data.AccessToken)
	if token == "" {
		return "", nil, nil
	}
	token, _, err = d.chatH.RefreshOAuthTokenIfExpired(connID, token)
	if err != nil || token == "" {
		return "", nil, err
	}
	client, err := d.chatH.GetClientForConnection(&data)
	if err != nil {
		return "", nil, err
	}
	return token, client, nil
}

// observe reads one quota window over the connection's own client. For Claude a
// tick far from the cached deadline reuses the cached window instead of
// refetching usage every minute (upstream refreshAheadMs); Codex always reads
// because its idle deadline slides forward.
func (d *DashboardReactiveDeps) observe(ctx context.Context, provider, connID, token string, client *http.Client, cached reactiveObservation, last schedule.ReactiveState, now time.Time) (reactiveObservation, error) {
	switch provider {
	case "codex":
		quota, err := chat.RefreshCodexQuota(ctx, client, connID, token)
		if err != nil {
			return cached, err
		}
		return reactiveObservation{
			remaining:    quota.Session.RemainingPercentage,
			resetAt:      quotaResetAt(quota.Session.ResetAt),
			blockingDead: quota.HasWeekly && schedule.ReactiveExhausted(quota.Weekly.RemainingPercentage),
		}, nil
	case "claude":
		// Reuse the cached window while it is far from reset (upstream
		// refreshAheadMs), whatever the ping history: the 5m gate is about
		// how close the deadline is, not whether a ping already fired.
		if !schedule.ReactiveRefreshAhead(cached.resetAt, now) {
			return cached, nil
		}
		headers := map[string]string{
			"Authorization":     "Bearer " + token,
			"Accept":            "application/json",
			"anthropic-beta":    claudeUsageBeta,
			"anthropic-version": claudeUsageVersion,
			"User-Agent":        chat.ApplyClaudeCLIVersionHeader(claudeUsageUserAgent),
		}
		fetchURL := claudeUsageURL
		if !strings.Contains(fetchURL, "?") {
			fetchURL += "?"
		} else {
			fetchURL += "&"
		}
		status, hdr, body, err := usageDoWithClient(ctx, client, http.MethodGet, fetchURL+"cedar_ember=1&skip_spend=1", headers, nil)
		if err != nil {
			return cached, err
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return cached, errReactiveAuthExpired
		}
		if status == http.StatusTooManyRequests {
			// Respect the provider's Retry-After, but never retry sooner than
			// the house failure cooldown.
			return cached, &reactiveRateLimited{retryAfter: parseRetryAfter(hdr.Get("Retry-After"), now)}
		}
		if status < 200 || status >= 300 {
			return cached, errors.New("claude reactive usage unavailable")
		}
		res := parseClaudeUsage(usageJSON(body))
		row, _ := res.quotas["session (5h)"].(map[string]any)
		remaining, _ := row["remainingPercentage"].(float64)
		resetAt, _ := row["resetAt"].(string)
		return reactiveObservation{
			remaining: remaining,
			resetAt:   resetAt,
			// Claude eligibility is the session window only. The pinned upstream
			// config gives the blocking-window rule to Codex alone, so a spent
			// Claude weekly window must not suppress a session ping.
		}, nil
	default:
		return cached, nil
	}
}

func quotaResetAt(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func parseReactiveTime(v string) time.Time { t, _ := time.Parse(time.RFC3339Nano, v); return t }
