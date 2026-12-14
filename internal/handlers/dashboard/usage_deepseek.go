package dashboard

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"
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

// deeprelayUsageURL is the best-effort spend history (upstream
// open-sse/services/usage/deeprelay.js): GET /v1/usage?bucket=day returns
// per-day rows whose cost_cents sum into the 30-day spend row. It is an
// optional extra — a failure or a slow answer here must never hide the
// balance row the user came for, so the read carries its own deadline.
var deeprelayUsageURL = "https://api.deeprelay.ai/v1/usage?bucket=day"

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
	if status == http.StatusUnauthorized {
		return usageResult{plan: plan, message: "DeepRelay authentication failed. Check the API key."}
	}
	if status == http.StatusForbidden {
		// Keys are scope-limited: without billing:read the wallet is invisible
		// even though the key is perfectly usable for chat calls.
		if usageErrorSlug(usageJSON(out)) == "insufficient_scope" {
			return usageResult{plan: plan, message: "DeepRelay key is missing the billing:read scope needed to read the wallet."}
		}
		return usageResult{plan: plan, message: "DeepRelay access forbidden for this API key."}
	}
	if status < 200 || status >= 300 {
		msg := fmt.Sprintf("DeepRelay balance API error (%d)", status)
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
	quotas := map[string]any{"Wallet Balance": quota}

	// Burn rate only means something when the account reports one; 0 would
	// render as a permanent "0 used · Unlimited" row.
	if burnCents, burnOK := usageFiniteNum(data["burn_cents_per_hour"]); burnOK && burnCents > 0 {
		burn := usageQuota(burnCents/100, 0, "")
		burn["remainingPercentage"] = float64(100)
		burn["unlimited"] = true
		quotas["Burn rate ($/h)"] = burn
	}

	if spend := fetchDeepRelaySpend(ctx, apiKey); spend != nil {
		quotas["Spend (30d)"] = spend
	}

	return usageResult{plan: plan, quotas: quotas}
}

// fetchDeepRelaySpend sums the vendor's per-day spend history into one row.
// Returns nil for an empty or unreadable history: rendering "0.00 spent" for
// an account that has no usage records at all is misleading, so the row is
// simply omitted (upstream spendQuota).
func fetchDeepRelaySpend(ctx context.Context, apiKey string) map[string]any {
	spendCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	status, _, out, err := usageGet(spendCtx, deeprelayUsageURL, map[string]string{
		"Authorization": "Bearer " + apiKey,
		"Accept":        "application/json",
	})
	if err != nil || status < 200 || status >= 300 {
		return nil
	}
	data := usageJSON(out)
	rows, _ := data["data"].([]any)
	if len(rows) == 0 {
		return nil
	}
	totalCents := 0.0
	for _, item := range rows {
		row, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if cents, ok := usageFiniteNum(row["cost_cents"]); ok {
			totalCents += cents
		}
	}
	spend := usageQuota(totalCents/100, 0, "")
	spend["remainingPercentage"] = float64(100)
	spend["unlimited"] = true
	return spend
}

// usageErrorSlug pulls the vendor's error slug so a refusal can say why the
// door closed (upstream readErrorCode).
func usageErrorSlug(body map[string]any) string {
	if body == nil {
		return ""
	}
	if errObj, ok := body["error"].(map[string]any); ok {
		if code := usageStr(errObj["code"]); code != "" {
			return code
		}
		return usageStr(errObj["type"])
	}
	return usageStr(body["code"])
}

func firstNonEmptyAny(vals ...any) any {
	for _, v := range vals {
		if v != nil {
			return v
		}
	}
	return nil
}

// ---------- synthetic: request quota on GET /v2/quotas ----------

// syntheticQuotasURL is the quota endpoint; the call itself does not count
// against the quota.
var syntheticQuotasURL = "https://api.synthetic.new/v2/quotas"

// fetchSyntheticUsage ports upstream open-sse/services/usage/synthetic.js:
// GET /v2/quotas with Bearer auth. Response shape:
// { subscription: { limit, requests, renewsAt },
//
//	search: { hourly: { limit, requests, renewsAt } },
//	planWeeklyLimit: { percentRemaining, nextRegenAt } }.
func fetchSyntheticUsage(ctx context.Context, apiKey string) usageResult {
	if strings.TrimSpace(apiKey) == "" {
		return usageResult{message: "Synthetic API key not available. Add a key to view usage."}
	}
	status, _, out, err := usageGet(ctx, syntheticQuotasURL, map[string]string{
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
		return usageResult{plan: "Synthetic", message: fmt.Sprintf("Synthetic quotas API error (%d)", status)}
	}
	data := usageJSON(out)
	if data == nil {
		return usageResult{plan: "Synthetic", message: "Synthetic quotas response was not JSON."}
	}

	quotas := map[string]any{}
	// Absolute count buckets: the subscription and the hourly search window.
	// A non-positive limit is not a quota ("0 / 0" is noise), so it is skipped.
	if row := syntheticCountRow(nestedMap(data, "subscription"), "Subscription requests"); row != nil {
		quotas["Requests"] = row
	}
	if row := syntheticCountRow(nestedMap(nestedMap(data, "search"), "hourly"), "Search (hourly)"); row != nil {
		quotas["Search (hourly)"] = row
	}
	// The weekly pool publishes only the percentage still available, so the
	// row renders that share and its complement as used (upstream weeklyQuota).
	if row := syntheticWeeklyRow(nestedMap(data, "planWeeklyLimit")); row != nil {
		quotas["Weekly"] = row
	}

	if len(quotas) == 0 {
		return usageResult{plan: "Synthetic", message: "Synthetic connected. No quota data reported for this key.", quotas: quotas}
	}
	return usageResult{plan: "Synthetic", quotas: quotas}
}

// syntheticCountRow maps one absolute request bucket ({limit, requests,
// renewsAt}) to a dashboard row. A missing bucket or a non-positive limit
// yields no row.
func syntheticCountRow(bucket map[string]any, name string) map[string]any {
	if bucket == nil {
		return nil
	}
	total := usageNum(bucket["limit"], 0)
	if total <= 0 {
		return nil
	}
	used := math.Min(math.Max(0, usageNum(bucket["requests"], 0)), total)
	return map[string]any{
		"name":                name,
		"used":                used,
		"total":               total,
		"remaining":           total - used,
		"percentage":          math.Round(used / total * 100),
		"colorPercentage":     math.Round((total - used) / total * 100),
		"percentageIsUsed":    true,
		"remainingPercentage": math.Round((total - used) / total * 100),
		"unlimited":           false,
		"resetAt":             usageResetTime(bucket["renewsAt"]),
	}
}

// syntheticWeeklyRow maps planWeeklyLimit ({percentRemaining, nextRegenAt})
// to a 0-100 bar: the vendor reports how much is left, so the complement is
// used. A missing percentage means the plan carries no weekly window (e.g.
// pay-as-you-go keys) — skip the row rather than fabricating 100%.
func syntheticWeeklyRow(weekly map[string]any) map[string]any {
	if weekly == nil {
		return nil
	}
	raw := weekly["percentRemaining"]
	if raw == nil || raw == "" {
		return nil
	}
	pct, ok := usageFiniteNum(raw)
	if !ok {
		return nil
	}
	remaining := math.Min(100, math.Max(0, pct))
	used := math.Round((100-remaining)*100) / 100
	return map[string]any{
		"name":                "Weekly",
		"used":                used,
		"total":               float64(100),
		"remaining":           remaining,
		"percentage":          used,
		"colorPercentage":     math.Round(remaining),
		"percentageIsUsed":    true,
		"remainingPercentage": remaining,
		"unlimited":           false,
		"resetAt":             usageResetTime(weekly["nextRegenAt"]),
	}
}
