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

const claudeReactiveUsageURL = "https://api.anthropic.com/api/oauth/usage"

var errReactiveAuthExpired = errors.New("reactive usage authentication expired")

// reactiveObservation is one quota reading: fraction remaining and the reset
// deadline the provider stated. Cached per connection so a tick that cannot
// reach the provider still decides from the last known window instead of
// dropping the cycle.
type reactiveObservation struct {
	remaining float64
	resetAt   string
}

// DashboardReactiveDeps is the production ReactiveDeps: it reads the stored
// connection, refreshes its OAuth token through the chat handler (the same
// single-flight path real traffic uses), observes the quota window over the
// connection's own scoped client, and only then asks the scheduler's decision
// function whether a ping is due.
type DashboardReactiveDeps struct {
	chatH *chat.ChatHandler
	now   func() time.Time
}

// NewDashboardReactiveDeps builds the adapter. chatH is the same instance the
// routes serve; a nil handler makes every tick a no-op rather than a panic.
func NewDashboardReactiveDeps(chatH *chat.ChatHandler, now func() time.Time) *DashboardReactiveDeps {
	if now == nil {
		now = time.Now
	}
	return &DashboardReactiveDeps{chatH: chatH, now: now}
}

// reactiveObsCache is the last reading per provider:connection. Bounded by the
// number of configured connections and overwritten every tick.
var (
	reactiveObsMu sync.RWMutex
	reactiveObs   = map[string]reactiveObservation{}
)

// ReactiveTick implements schedule.ReactiveDeps.
func (d *DashboardReactiveDeps) ReactiveTick(ctx context.Context, provider, connID string, cfg schedule.Config, last schedule.ReactiveState, ping schedule.PingFunc) (schedule.ReactiveState, bool, error) {
	if d == nil || d.chatH == nil || d.now == nil || ping == nil || !cfg.Connections[connID] {
		return last, false, nil
	}
	now := d.now()
	if last.FailedAt != "" && now.Sub(parseReactiveTime(last.FailedAt)) < schedule.ReactiveFailureCooldown {
		return last, false, nil
	}
	token, client, err := d.reactiveCredentials(ctx, provider, connID)
	if err != nil {
		return last, false, err
	}
	if token == "" || client == nil {
		return last, false, nil
	}
	key := provider + ":" + connID
	reactiveObsMu.RLock()
	cached := reactiveObs[key]
	reactiveObsMu.RUnlock()
	obs, err := d.observe(ctx, provider, connID, token, client, cached)
	if err != nil {
		return last, false, err
	}
	reactiveObsMu.Lock()
	reactiveObs[key] = obs
	reactiveObsMu.Unlock()
	if obs.remaining <= 0 {
		return last, false, nil
	}
	shouldPing, resetAt := schedule.ShouldReactivePing(provider, last, obs.resetAt, now)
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

// reactiveCredentials resolves the connection's current access token and the
// http client its proxy pool mandates. The token goes through the chat
// handler's single-flight refresh so a reactive tick can never spend a refresh
// token real traffic just rotated.
func (d *DashboardReactiveDeps) reactiveCredentials(ctx context.Context, provider, connID string) (string, *http.Client, error) {
	conn, err := d.chatH.Repo.GetProviderConnectionByID(connID)
	if err != nil {
		return "", nil, err
	}
	if conn == nil || conn.Provider != provider || conn.AuthType != "oauth" {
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

// observe reads one quota window over the connection's own client.
func (d *DashboardReactiveDeps) observe(ctx context.Context, provider, connID, token string, client *http.Client, cached reactiveObservation) (reactiveObservation, error) {
	switch provider {
	case "codex":
		quota, err := chat.RefreshCodexQuota(ctx, client, connID, token)
		if err != nil {
			return cached, err
		}
		return reactiveObservation{remaining: quota.Session.RemainingPercentage, resetAt: quotaResetAt(quota.Session.ResetAt)}, nil
	case "claude":
		headers := map[string]string{
			"Authorization":     "Bearer " + token,
			"Accept":            "application/json",
			"anthropic-beta":    claudeUsageBeta,
			"anthropic-version": claudeUsageVersion,
			"User-Agent":        chat.ApplyClaudeCLIVersionHeader(claudeUsageUserAgent),
		}
		status, _, body, err := usageDoWithClient(ctx, client, http.MethodGet, claudeReactiveUsageURL+"?cedar_ember=1&skip_spend=1", headers, nil)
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
		return reactiveObservation{remaining: remaining, resetAt: resetAt}, nil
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
