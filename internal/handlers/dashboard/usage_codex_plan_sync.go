package dashboard

import (
	"context"
	json "encoding/json/v2"
	"strings"

	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
)

const codexPlanTypeKey = "chatgptPlanType"

var validCodexPlans = map[string]bool{
	"free":       true,
	"plus":       true,
	"pro":        true,
	"team":       true,
	"enterprise": true,
	"edu":        true,
}

func (h *DashboardHandler) syncCodexPlanFromUsage(ctx context.Context, conn *models.ProviderConnection, data map[string]any, plan string) {
	if h == nil || h.Repo == nil || conn == nil || data == nil {
		return
	}
	// Codex-only: another provider's row may carry the same field but is never
	// written by this sync.
	if conn.Provider != "codex" {
		return
	}
	plan = strings.ToLower(strings.TrimSpace(plan))
	if !validCodexPlans[plan] {
		return
	}

	psd, _ := data["providerSpecificData"].(map[string]any)
	if psd == nil {
		psd = map[string]any{}
	}
	if !codexPlanDiffers(psd, plan) {
		return
	}

	psd[codexPlanTypeKey] = plan
	data["providerSpecificData"] = psd
	encoded, err := json.Marshal(data)
	if err != nil {
		log.Warn("usage", "encode connection data for plan sync failed", "provider", conn.Provider, "conn", conn.ID, "error", err)
		return
	}
	if err := h.Repo.UpdateConnectionData(ctx, conn.ID, string(encoded)); err != nil {
		log.Warn("usage", "sync codex plan type failed", "conn", conn.ID, "plan", plan, "error", err)
	}
}

func codexPlanDiffers(psd map[string]any, plan string) bool {
	current, ok := psd[codexPlanTypeKey].(string)
	return !ok || current != plan
}
