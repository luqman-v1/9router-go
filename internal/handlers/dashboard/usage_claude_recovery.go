package dashboard

import (
	"context"
	json "encoding/json/v2"
	"strings"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
)

// Port of open-sse/services/claudeQuotaRecovery.js (upstream decolua/9router
// 33d105a4). A Claude 429 stores the window reset it was told about, but a
// reset grant consumed in claude.ai or Claude Code frees the window earlier,
// so the account idles out a deadline that already passed upstream. A live
// usage read is the only evidence that the window reopened, and this handler
// is where that read already happens.

// claudeWindowSpent reports whether one usage row is at or past its limit.
// Rows carry "used" as the percent spent; a missing or non-numeric pair means
// the window says nothing, which counts as not spent.
func claudeWindowSpent(row any) bool {
	m, ok := row.(map[string]any)
	if !ok {
		return false
	}
	if used, ok := usageFiniteNum(m["used"]); ok {
		return used >= 100
	}
	if remaining, ok := usageFiniteNum(m["remainingPercentage"]); ok {
		return remaining <= 0
	}
	return false
}

// claudeUsageAvailable mirrors isClaudeUsageAvailable: true only when the live
// payload explicitly reports capacity for every window that binds model. An
// error payload, a non-Claude plan or a payload without quota rows reports
// false, so a lock is never released on a reading that says nothing.
//
// An empty model asks about the account-wide windows alone: upstream only ever
// probes with a requested model, but the Go 429 writes an account cooldown
// beside the model lock, and a spent model window parks that model alone.
func claudeUsageAvailable(res usageResult, model string) bool {
	if res.plan != "Claude Code" || len(res.quotas) == 0 {
		return false
	}
	if claudeWindowSpent(res.quotas["session (5h)"]) || claudeWindowSpent(res.quotas["weekly (7d)"]) {
		return false
	}
	lowerModel := strings.ToLower(model)
	if lowerModel == "" {
		return true
	}
	for name, row := range res.quotas {
		family, ok := strings.CutPrefix(name, "weekly ")
		if !ok {
			continue
		}
		if family, ok = strings.CutSuffix(family, " (7d)"); !ok {
			continue
		}
		// A model-scoped window only binds the model it names.
		if strings.Contains(lowerModel, strings.ToLower(family)) && claudeWindowSpent(row) {
			return false
		}
	}
	return true
}

// unexpiredModelLocks lists the modelLock_* entries a connection still holds,
// keyed by model. Lapsed and unparseable values carry no lock.
func unexpiredModelLocks(rawData string) map[string]time.Time {
	var raw map[string]any
	if err := json.Unmarshal([]byte(rawData), &raw); err != nil {
		return nil
	}
	now := time.Now().UTC()
	locks := make(map[string]time.Time, len(raw))
	for k, v := range raw {
		model, ok := strings.CutPrefix(k, "modelLock_")
		if !ok || model == "" {
			continue
		}
		stamp, ok := v.(string)
		if !ok {
			continue
		}
		until, err := time.Parse(time.RFC3339, stamp)
		if err != nil || !until.After(now) {
			continue
		}
		locks[model] = until
	}
	return locks
}

// recoverClaudeUsageLocks releases the locks a live Claude usage reading
// proves stale. Windows the payload still reports spent keep their lock, and
// an error payload clears nothing. The account cooldown came from the same
// 429 window, so it is lifted only when the account-wide windows are the ones
// that reopened — a spent model window still parks that model alone.
func (h *DashboardHandler) recoverClaudeUsageLocks(ctx context.Context, conn *models.ProviderConnection, res usageResult) {
	if conn == nil || h.Repo == nil || res.plan != "Claude Code" {
		return
	}
	locks := unexpiredModelLocks(conn.Data)
	cooldownUntil, hasCooldown := db.ConnectionCooldownUntil(conn.Data)
	hasCooldown = hasCooldown && cooldownUntil.After(time.Now().UTC())
	if len(locks) == 0 && !hasCooldown {
		return
	}

	for model := range locks {
		if !claudeUsageAvailable(res, model) {
			continue
		}
		if err := h.Repo.UnlockConnectionModel(ctx, conn.ID, model); err != nil {
			log.Warn("usage", "claude lock recovery failed", "conn", conn.ID, "model", model, "error", err)
			continue
		}
		log.Info("usage", "claude upstream reset detected, cleared model lock", "conn", conn.ID, "model", model)
	}
	if hasCooldown && claudeUsageAvailable(res, "") {
		if err := h.Repo.ClearConnectionRateLimit(ctx, conn.ID); err != nil {
			log.Warn("usage", "claude cooldown recovery failed", "conn", conn.ID, "error", err)
			return
		}
		log.Info("usage", "claude upstream reset detected, cleared account cooldown", "conn", conn.ID)
	}
}
