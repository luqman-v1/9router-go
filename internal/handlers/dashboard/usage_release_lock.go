package dashboard

import (
	"context"
	"net/http"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/log"
)

// rateLimitStatus is the only upstream verdict a healthy usage read may undo:
// a 429 is a quota window, and a window can reset before the cooldown this
// gateway stored for it expires.
const rateLimitStatus = http.StatusTooManyRequests

// usageShowsQuotaCapacity reports whether a usage read measured at least one
// quota window and none of them is exhausted. That is the only shape that
// proves the upstream limit behind a lock is gone (upstream hasQuotaCapacity):
// a payload of unlimited-only windows measured nothing, and one exhausted
// window is still a limit.
func usageShowsQuotaCapacity(quotas map[string]any) bool {
	measured := 0
	for _, raw := range quotas {
		window, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if unlimited, _ := window["unlimited"].(bool); unlimited {
			continue
		}
		pct, ok := usageFiniteNum(window["remainingPercentage"])
		if !ok {
			total, hasTotal := usageFiniteNum(window["total"])
			used, hasUsed := usageFiniteNum(window["used"])
			if !hasTotal || !hasUsed || total <= 0 {
				continue
			}
			pct = (total - used) / total * 100
		}
		measured++
		if pct <= 0 {
			return false
		}
	}
	return measured > 0
}

// releaseRateLimitLocksOnUsage drops a connection's 429 cooldown when the usage
// payload read for it shows the quota available again — a window reset or a
// grant bought outside the gateway (upstream d70dace4). Without it the account
// stays out of rotation until the stored deadline expires even though the
// provider would serve it now.
//
// Only a 429 releases anything: an auth or request-scoped strike is not
// disproved by a quota read, so a 401/403 keeps its locks. An OAuth park
// (oauthLockedUntil, reauth_required) is not read or written here at all — that
// is a dead grant, and no quota number can vouch for it. Depleted, unlimited-
// only and errored payloads change nothing.
func (h *DashboardHandler) releaseRateLimitLocksOnUsage(ctx context.Context, connID string, res usageResult, readStartedAt time.Time) {
	if h.Repo == nil || connID == "" || res.message != "" || len(res.quotas) == 0 {
		return
	}
	// Re-read the row: a fresh 429 may have landed while the usage call was in
	// flight, and that lock describes the present, not the payload before it.
	conn, err := h.Repo.GetProviderConnectionByID(connID)
	if err != nil || conn == nil {
		return
	}
	status, at := db.ConnectionErrorStatus(conn.Data)
	if status != rateLimitStatus || at.After(readStartedAt) {
		return
	}
	if !usageShowsQuotaCapacity(res.quotas) {
		return
	}
	if err := h.Repo.ClearConnectionModelLocks(ctx, connID); err != nil {
		log.Warn("usage", "release 429 model locks failed", "conn", connID, "error", err)
		return
	}
	if err := h.Repo.ClearConnectionRateLimit(ctx, connID); err != nil {
		log.Warn("usage", "release 429 cooldown failed", "conn", connID, "error", err)
		return
	}
	log.Info("usage", "quota available again, released 429 lock",
		"provider", conn.Provider, "conn", connID)
}
