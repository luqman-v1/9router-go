package dashboard

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strings"
)

// ---------- deepseek: GET /user/balance ----------

func fetchDeepseekUsage(ctx context.Context, apiKey string) usageResult {
	if strings.TrimSpace(apiKey) == "" {
		return usageResult{message: "DeepSeek API key not available. Add a key to view usage."}
	}
	status, _, out, err := usageGet(ctx, "https://api.deepseek.com/user/balance", map[string]string{
		"Authorization": "Bearer " + strings.TrimSpace(apiKey),
		"Accept":        "application/json",
	})
	if err != nil {
		return usageResult{message: fmt.Sprintf("DeepSeek error: %v", err)}
	}
	if status == 401 || status == 403 {
		return usageResult{plan: "DeepSeek", message: "DeepSeek authentication failed. Check the API key."}
	}
	if status < 200 || status >= 300 {
		msg := fmt.Sprintf("DeepSeek balance API error (%d)", status)
		if t := strings.TrimSpace(string(out)); t != "" {
			if len(t) > 120 {
				t = t[:120]
			}
			msg += ": " + t
		}
		return usageResult{plan: "DeepSeek", message: msg}
	}
	data := usageJSON(out)
	if data == nil {
		return usageResult{message: "DeepSeek balance response was not JSON."}
	}
	var list []any
	if l, ok := data["balance_infos"].([]any); ok {
		list = l
	}
	quotas := map[string]any{}
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		cur, _ := m["currency"].(string)
		cur = strings.ToUpper(strings.TrimSpace(cur))
		if cur == "" {
			continue
		}
		total := math.Max(0, usageNum(firstNonEmptyAny(m["total_balance"], m["totalBalance"]), 0))
		quotas[fmt.Sprintf("Balance (%s)", cur)] = map[string]any{
			"used": 0, "total": total,
			"remainingPercentage": func() float64 {
				if total > 0 {
					return 100
				}
				return 0
			}(),
			"resetAt": nil, "unlimited": false, "isCreditBalance": true, "currency": cur,
		}
	}
	if len(quotas) == 0 {
		return usageResult{plan: "DeepSeek", message: "DeepSeek connected. No balance data returned."}
	}
	plan := "DeepSeek"
	if data["is_available"] != true && data["isAvailable"] != true {
		plan = "DeepSeek (Insufficient Balance)"
	}
	return usageResult{plan: plan, quotas: quotas}
}

// ---------- deeprelay: GET /v1/billing/balance ----------

// deeprelayBalanceURL is the wallet endpoint. It reports the organization's
// remaining credit in both cents and dollars; the dashboard renders it as a
// credit balance, not a percentage, because there is no spend cap to divide by.
var deeprelayBalanceURL = "https://api.deeprelay.ai/v1/billing/balance"

func fetchDeepRelayUsage(ctx context.Context, apiKey string) usageResult {
	const plan = "DeepRelay"
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		return usageResult{plan: plan, message: "DeepRelay API key not available. Add a key to view usage."}
	}
	status, _, out, err := usageGet(ctx, deeprelayBalanceURL, map[string]string{
		"Authorization": "Bearer " + apiKey,
		"Accept":        "application/json",
	})
	if err != nil {
		return usageResult{plan: plan, message: fmt.Sprintf("DeepRelay error: %v", err)}
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return usageResult{plan: plan, message: "DeepRelay rejected the API key. A key needs the billing:read scope to read the wallet."}
	}
	if status < 200 || status >= 300 {
		return usageResult{plan: plan, message: fmt.Sprintf("DeepRelay balance API error (%d).", status)}
	}
	data := usageJSON(out)
	if data == nil {
		return usageResult{plan: plan, message: "DeepRelay balance response was not JSON."}
	}

	// balance_dollars is the documented figure; balance_cents is the same value
	// in the smallest unit and is used when the dollars field is absent.
	balance, ok := usageFiniteNum(data["balance_dollars"])
	if !ok {
		if cents, centsOK := usageFiniteNum(data["balance_cents"]); centsOK {
			balance, ok = cents/100, true
		}
	}
	if !ok {
		return usageResult{plan: plan, message: "DeepRelay balance response did not contain a balance."}
	}

	quota := usageQuota(0, math.Max(0, balance), "")
	quota["isCreditBalance"] = true
	quota["currency"] = "$"
	return usageResult{plan: plan, quotas: map[string]any{"Wallet Balance": quota}}
}

func firstNonEmptyAny(vals ...any) any {
	for _, v := range vals {
		if v != nil {
			return v
		}
	}
	return nil
}

// ---------- synthetic: subscription quota on GET /v2/quotas ----------

// fetchSyntheticUsage ports upstream open-sse/services/usage/synthetic.js:
// GET https://api.synthetic.new/v2/quotas with Bearer auth; the call itself
// does not count against the quota. Response shape:
// { subscription: { limit, requests, renewsAt } }.
func fetchSyntheticUsage(ctx context.Context, apiKey string) usageResult {
	if strings.TrimSpace(apiKey) == "" {
		return usageResult{message: "Synthetic API key not available. Add a key to view usage."}
	}
	status, _, out, err := usageGet(ctx, "https://api.synthetic.new/v2/quotas", map[string]string{
		"Authorization": "Bearer " + strings.TrimSpace(apiKey),
		"Accept":        "application/json",
	})
	if err != nil {
		return usageResult{plan: "Synthetic", message: fmt.Sprintf("Synthetic error: %v", err)}
	}
	if status == 401 || status == 403 {
		return usageResult{plan: "Synthetic", message: "Synthetic authentication failed. Check the API key."}
	}
	if status < 200 || status >= 300 {
		return usageResult{plan: "Synthetic", message: fmt.Sprintf("Synthetic usage API error (%d)", status)}
	}
	data := usageJSON(out)
	if data == nil {
		return usageResult{plan: "Synthetic", message: "Synthetic returned no subscription quota."}
	}
	sub, _ := data["subscription"].(map[string]any)
	if sub == nil {
		return usageResult{plan: "Synthetic", message: "Synthetic returned no subscription quota."}
	}
	total := usageNum(sub["limit"], 0)
	if total <= 0 {
		return usageResult{plan: "Synthetic", message: "No Synthetic subscription quota found for this key."}
	}
	used := math.Max(0, usageNum(sub["requests"], 0))
	remaining := math.Max(0, total-used)
	return usageResult{plan: "Synthetic", quotas: map[string]any{
		"Requests": map[string]any{
			"name":             "Subscription requests",
			"used":             used,
			"total":            total,
			"remaining":        remaining,
			"percentage":       math.Round(used / total * 100),
			"colorPercentage":  math.Round(remaining / total * 100),
			"percentageIsUsed": true,
			"unlimited":        false,
			"resetAt":          usageResetTime(sub["renewsAt"]),
		},
	}}
}
