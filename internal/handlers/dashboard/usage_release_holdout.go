package dashboard

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"time"

	"9router/proxy/internal/log"
)

// billingHoldoutStatus is the only upstream verdict a healthy usage read may
// undo here: a 402 is a spent balance, and a top-up — visible to the usage
// read as quota capacity again — ends the hold before the stored billing
// window expires (9router-pro v0.5.109-pro.33: the account returns
// "automatically on first success after a top-up").
const billingHoldoutStatus = http.StatusPaymentRequired

func connectionLastErrorStatus(rawData string) (int, time.Time) {
	var raw map[string]any
	if err := json.Unmarshal([]byte(rawData), &raw); err != nil {
		return 0, time.Time{}
	}
	last, ok := raw["lastError"].(map[string]any)
	if !ok {
		return 0, time.Time{}
	}
	status, ok := last["status"].(float64)
	if !ok {
		return 0, time.Time{}
	}
	ts, _ := last["timestamp"].(string)
	at, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return int(status), time.Time{}
	}
	return int(status), at
}

func usageShowsBillingCapacity(quotas map[string]any) bool {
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

func (h *DashboardHandler) releaseBillingHoldoutOnUsage(ctx context.Context, connID string, res usageResult, readStartedAt time.Time) {
	if h.Repo == nil || connID == "" || res.message != "" || len(res.quotas) == 0 {
		return
	}
	conn, err := h.Repo.GetProviderConnectionByID(connID)
	if err != nil || conn == nil {
		return
	}
	status, at := connectionLastErrorStatus(conn.Data)
	if status != billingHoldoutStatus || at.After(readStartedAt) {
		return
	}
	if !usageShowsBillingCapacity(res.quotas) {
		return
	}
	if err := h.Repo.ClearConnectionModelLocks(ctx, connID); err != nil {
		log.Warn("usage", "release 402 model locks failed", "conn", connID, "error", err)
		return
	}
	if err := h.Repo.ClearConnectionRateLimit(ctx, connID); err != nil {
		log.Warn("usage", "release 402 hold-out failed", "conn", connID, "error", err)
		return
	}
	log.Info("usage", "billing balance available again, released 402 hold-out",
		"provider", conn.Provider, "conn", connID)
}
