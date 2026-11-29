package dashboard

import (
	"context"
	"errors"
	"net/http"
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
// configured, so a removed connection cannot leave state behind.
func pruneReactiveObs(keep map[string]struct{}) {
	reactiveObsMu.Lock()
	defer reactiveObsMu.Unlock()
	for k := range reactiveObs {
		if _, ok := keep[k]; !ok {
			delete(reactiveObs, k)
		}
	}
}

// ReactiveTick implements schedule.ReactiveDeps.
func (d *DashboardReactiveDeps) ReactiveTick(ctx context.Context, provider, connID string, cfg schedule.Config, last schedule.ReactiveState, ping schedule.PingFunc) (schedule.ReactiveState, bool, error) {
	if d == nil || d.chatH == nil || ping == nil || !cfg.Connections[connID] {
		return last, false, nil
	}
	now := time.Now().UTC()
	// Keep only this connection's cache entry: a connection removed from the
	// settings map must not leave state behind for the process life.
	pruneReactiveObs(map[string]struct{}{provider + ":" + connID: {}})
	if last.FailedAt != "" && now.Sub(parseReactiveTime(last.FailedAt)) < schedule.ReactiveFailureCooldown {
		return last, false, nil
	}
	token, client, err := d.reactiveCredentials(ctx, provider, connID)
	if err != nil {
		// An OAuth refresh failure is a connection failure: cool down, do not
		// retry the refresh every tick.
		return failedReactiveState(last, now), false, err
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
		// failure too: cool down rather than hammering the endpoint.
		return failedReactiveState(last, now), false, err
	}
	reactiveObsMu.Lock()
	reactiveObs[key] = obs
	reactiveObsMu.Unlock()
	if schedule.ReactiveExhausted(obs.remaining) || obs.blockingDead {
		return last, false, nil
	}
	shouldPing, resetAt := schedule.ShouldReactivePing(provider, last, cached.resetAt, obs.resetAt, now)
	if !shouldPing {
		return last, false, nil
	}
	state := last
	if err := ping(ctx, provider, connID); err != nil {
		state.FailedAt = now.UTC().Format(time.RFC3339Nano)
		return state, false, err
	}
	state.LastPingAt = now.UTC().Format(time.RFC3339Nano)
	state.LastResetAt = resetAt
	state.FailedAt = ""
	return state, true, nil
}

// failedReactiveState records a failure marker so the cooldown applies.
func failedReactiveState(last schedule.ReactiveState, now time.Time) schedule.ReactiveState {
	last.FailedAt = now.UTC().Format(time.RFC3339Nano)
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
			blockingDead: schedule.ReactiveExhausted(quota.Weekly.RemainingPercentage),
		}, nil
	case "claude":
		// Far from reset and nothing pinged yet: reuse the cached window
		// instead of asking the provider every minute (upstream refreshAheadMs).
		if last.LastResetAt == "" && !schedule.ReactiveRefreshAhead(cached.resetAt, now) {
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
		status, _, body, err := usageDoWithClient(ctx, client, http.MethodGet, fetchURL+"cedar_ember=1&skip_spend=1", headers, nil)
		if err != nil {
			return cached, err
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return cached, errReactiveAuthExpired
		}
		if status < 200 || status >= 300 {
			return cached, errors.New("claude reactive usage unavailable")
		}
		res := parseClaudeUsage(usageJSON(body))
		row, _ := res.quotas["session (5h)"].(map[string]any)
		remaining, _ := row["remainingPercentage"].(float64)
		resetAt, _ := row["resetAt"].(string)
		return reactiveObservation{
			remaining:    remaining,
			resetAt:      resetAt,
			blockingDead: claudeBlockingExhausted(res.quotas),
		}, nil
	default:
		return cached, nil
	}
}

// claudeBlockingExhausted reports whether any non-session Claude window is
// spent. Claude reports weekly and model-scoped weekly windows beside the 5h
// session window; a spent one blocks a ping the same way it does upstream.
func claudeBlockingExhausted(quotas map[string]any) bool {
	names := make([]string, 0, len(quotas))
	exhausted := map[string]bool{}
	for name, raw := range quotas {
		names = append(names, name)
		row, _ := raw.(map[string]any)
		remaining, _ := row["remainingPercentage"].(float64)
		exhausted[name] = schedule.ReactiveExhausted(remaining)
	}
	return schedule.ReactiveBlockingExhausted(names, exhausted, "session (5h)")
}

func quotaResetAt(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func parseReactiveTime(v string) time.Time { t, _ := time.Parse(time.RFC3339Nano, v); return t }
