package dashboard

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// fetchOpenRouterUsage ports upstream open-sse/services/usage/openrouter.js
// (decolua/9router 0f4689cdf): GET /api/v1/key for the key limits, plus
// /api/v1/credits on paid tiers for the USD balance. Each counter becomes its
// own quota row; the credits fetch is best-effort and must never hide the
// limits the key endpoint already answered with.
func fetchOpenRouterUsage(ctx context.Context, apiKey, baseURL string) usageResult {
	const plan = "OpenRouter"
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		return usageResult{plan: plan, message: "OpenRouter API key not available. Add a key to view usage."}
	}
	if baseURL == "" {
		baseURL = "https://openrouter.ai"
	}
	baseURL = strings.TrimRight(baseURL, "/")
	headers := map[string]string{
		"Authorization": "Bearer " + apiKey,
		"Accept":        "application/json",
	}
	status, _, out, err := usageGet(ctx, baseURL+"/api/v1/key", headers)
	if err != nil {
		return usageResult{plan: plan, message: fmt.Sprintf("Unable to fetch OpenRouter usage right now. (%v)", err)}
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return usageResult{plan: plan, message: "OpenRouter authentication failed. Check the API key."}
	}
	if status < 200 || status >= 300 {
		msg := fmt.Sprintf("OpenRouter usage API error (%d)", status)
		if t := strings.TrimSpace(string(out)); t != "" {
			if len(t) > 120 {
				t = t[:120]
			}
			msg += ": " + t
		}
		return usageResult{plan: plan, message: msg}
	}
	data := usageJSON(out)
	if data == nil {
		return usageResult{message: "OpenRouter usage response was not JSON."}
	}
	key, ok := data["data"].(map[string]any)
	if !ok {
		return usageResult{message: "OpenRouter usage response was not JSON."}
	}

	isFreeTier := false
	if v, ok := key["is_free_tier"].(bool); ok && v {
		isFreeTier = true
	}
	quotas := map[string]any{}
	if !isFreeTier {
		if credits := fetchOpenRouterCredits(ctx, baseURL, headers); credits != nil {
			quotas["Credits"] = credits
		}
		// Effective in-flight budget ({ limit_usd, spend_usd, resets_at }); a
		// row with an unreadable limit would render as a dead 0-total bar.
		if budget, ok := key["effective_budget"].(map[string]any); ok {
			if limit, ok := usageFiniteNum(budget["limit_usd"]); ok {
				quotas["Budget"] = usageQuota(usageNum(budget["spend_usd"], 0), limit, usageResetTime(budget["resets_at"]))
			}
		}
	}
	// Free-model daily requests counter, reported for free and paid keys.
	if fr, ok := key["free_model_daily_requests"].(map[string]any); ok {
		quotas["Free requests"] = usageQuota(usageNum(fr["used"], 0), usageNum(fr["limit"], 0), openrouterNextUtcMidnight())
	}
	return usageResult{plan: plan, quotas: quotas}
}

// fetchOpenRouterCredits reads the USD balance from /api/v1/credits, expected
// as { data: { total_credits, total_usage } } (alternative field names kept
// from upstream). Returns nil when the endpoint is unavailable — paid-tier
// accounts without billing data still show their limits.
func fetchOpenRouterCredits(ctx context.Context, baseURL string, headers map[string]string) map[string]any {
	creditsCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	status, _, out, err := usageGet(creditsCtx, baseURL+"/api/v1/credits", headers)
	if err != nil || status < 200 || status >= 300 {
		return nil
	}
	data := usageJSON(out)
	if data == nil {
		return nil
	}
	cd, ok := data["data"].(map[string]any)
	if !ok {
		cd = data
	}
	total := usageNum(firstNonEmptyAny(cd["total_credits"], cd["balance"], cd["credit_balance"], cd["limit"]), 0)
	used := usageNum(firstNonEmptyAny(cd["total_usage"], cd["used"], cd["spent"], cd["usage"]), 0)
	quota := usageQuota(used, total, "")
	quota["isCreditBalance"] = true
	quota["currency"] = "USD"
	return quota
}

// openrouterNextUtcMidnight is the daily reset for free-model requests.
func openrouterNextUtcMidnight() string {
	tomorrow := time.Now().UTC().AddDate(0, 0, 1)
	return time.Date(tomorrow.Year(), tomorrow.Month(), tomorrow.Day(), 0, 0, 0, 0, time.UTC).Format(time.RFC3339)
}
