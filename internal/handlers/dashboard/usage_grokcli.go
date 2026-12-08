package dashboard

import (
	"context"
	"encoding/base64"
	json "encoding/json/v2"
	"fmt"
	"math"
	"strings"

	"9router/proxy/internal/providers"
)

// ---------- grok-cli: billing + user ----------

const (
	grokCliVersion          = providers.GrokCLIVersion
	grokCliClientIdentifier = providers.GrokCLIClientIdentifier
	grokCliUserAgent        = providers.GrokCLIUserAgent
	grokCliBillingURL       = "https://cli-chat-proxy.grok.com/v1/billing?format=credits"
	grokCliUserURL          = "https://cli-chat-proxy.grok.com/v1/user?include=subscription"
)

func grokCliHeaders(accessToken string, psd map[string]any) map[string]string {
	h := map[string]string{
		"Authorization":            "Bearer " + accessToken,
		"Accept":                   "application/json",
		"User-Agent":               grokCliUserAgent,
		"x-xai-token-auth":         "xai-grok-cli",
		"x-grok-client-identifier": grokCliClientIdentifier,
		"x-grok-client-version":    grokCliVersion,
		"x-grok-client-mode":       "headless",
	}
	if email := psdStr(psd, "email"); email != "" {
		h["x-email"] = email
	}
	if uid := psdStr(psd, "userId", "principalId"); uid != "" {
		h["x-userid"] = uid
	}
	return h
}

func grokMakeQuota(used, total float64, resetAt string) map[string]any {
	// Mirror upstream makeQuota: total<=0 renders as an unlimited row with
	// total=0 (the FE treats total===0 as unlimited).
	if total <= 0 {
		return map[string]any{
			"used": math.Max(0, used), "total": 0,
			"remainingPercentage": 100,
			"resetAt":             nil, "unlimited": true,
		}
	}
	return usageQuota(used, total, resetAt)
}

func grokSubscriptionTier(user, config map[string]any) string {
	maps := []map[string]any{user, config}
	for i, m := range maps {
		for _, k := range []string{"subscriptionTier", "subscription_tier", "tier"} {
			if k == "tier" && i == 1 {
				continue
			}
			if s, _ := m[k].(string); strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
		if sub, ok := m["subscription"].(map[string]any); ok {
			if s, _ := sub["tier"].(string); strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func grokResolvePlan(user, config map[string]any) string {
	tier := grokSubscriptionTier(user, config)
	if tier != "" {
		parts := strings.Fields(strings.NewReplacer("_", " ", "-", " ").Replace(tier))
		for i, p := range parts {
			if len(p) > 0 {
				parts[i] = strings.ToUpper(p[:1]) + p[1:]
			}
		}
		return strings.Join(parts, " ")
	}
	if user["hasGrokCodeAccess"] == true {
		return "Grok Code"
	}
	return "Grok Build"
}

func grokPlanFromToken(accessToken string) string {
	parts := strings.Split(accessToken, ".")
	if len(parts) < 2 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(payload, &m); err != nil {
		return ""
	}
	tiers := map[float64]string{
		0: "Free", 1: "SuperGrok", 2: "X Basic", 3: "X Premium",
		4: "X Premium Plus", 5: "SuperGrok Heavy", 6: "SuperGrok Lite",
	}
	if t, ok := m["tier"].(float64); ok {
		return tiers[t]
	}
	return ""
}

func fetchGrokCliUsage(ctx context.Context, accessToken string, psd map[string]any) usageResult {
	if strings.TrimSpace(accessToken) == "" {
		return usageResult{message: "Grok CLI access token not available."}
	}
	headers := grokCliHeaders(accessToken, psd)
	type fetchRes struct {
		status int
		out    []byte
		err    error
	}
	billingCh := make(chan fetchRes, 1)
	userCh := make(chan fetchRes, 1)
	go func() {
		s, _, o, e := usageGet(ctx, grokCliBillingURL, headers)
		billingCh <- fetchRes{s, o, e}
	}()
	go func() {
		s, _, o, e := usageGet(ctx, grokCliUserURL, headers)
		userCh <- fetchRes{s, o, e}
	}()
	billingRes, userRes := <-billingCh, <-userCh
	if billingRes.err != nil {
		return usageResult{message: fmt.Sprintf("Grok CLI error: %v", billingRes.err)}
	}
	if billingRes.status == 401 || billingRes.status == 403 {
		return usageResult{message: "Grok CLI authentication expired. Please re-authorize."}
	}
	if billingRes.status < 200 || billingRes.status >= 300 {
		msg := fmt.Sprintf("Grok CLI billing API error (%d)", billingRes.status)
		if t := strings.TrimSpace(string(billingRes.out)); t != "" {
			if len(t) > 200 {
				t = t[:200]
			}
			msg += ": " + t
		}
		return usageResult{message: msg}
	}
	billing := usageJSON(billingRes.out)
	if billing == nil {
		return usageResult{message: "Grok CLI billing response was not JSON."}
	}
	var user map[string]any
	if userRes.err == nil && userRes.status >= 200 && userRes.status < 300 {
		user = usageJSON(userRes.out)
	}
	quotas, _ := parseGrokCliBilling(billing, user)
	plan := grokPlanFromToken(accessToken)
	if plan == "" {
		cfg, _ := quotas["_config"].(map[string]any)
		plan = grokResolvePlan(user, cfg)
	}
	delete(quotas, "_config")
	if len(quotas) == 0 {
		msg := "Grok Build connected, but no credit allotment was returned. Free promo may be exhausted."
		if subAccessOf(billing, user) {
			msg = "Subscription access is active; Grok does not expose a numeric included quota."
		}
		return usageResult{plan: plan, message: msg}
	}
	// Attach periodEnd only when quotas render (message would hide the table).
	// NOTE: upstream grok-cli never returns periodEnd (plan+quotas only), so
	// unlike other fetchers we do NOT set res.extra here.
	return usageResult{plan: plan, quotas: quotas}
}

func subAccessOf(billing, user map[string]any) bool {
	tier := grokSubscriptionTier(user, billing)
	if config, ok := billing["config"].(map[string]any); ok {
		if tier == "" {
			tier = grokSubscriptionTier(user, config)
		}
	}
	return tier != "" && !freeTierRe.MatchString(tier)
}

func parseGrokCliBilling(billing, user map[string]any) (map[string]any, string) {
	var config map[string]any
	if c, ok := billing["config"].(map[string]any); ok {
		config = c
	} else {
		config = billing
	}
	if config == nil {
		config = map[string]any{}
	}
	if user == nil {
		user = map[string]any{}
	}
	periodEnd := firstNonEmptyStr(
		usageResetTime(config["billingPeriodEnd"]), usageResetTime(config["billing_period_end"]),
		usageResetTime(nestedMap(config, "currentPeriod")["end"]),
		usageResetTime(config["resetAt"]), usageResetTime(config["resetsAt"]), usageResetTime(config["periodEnd"]),
		usageResetTime(billing["billingPeriodEnd"]), usageResetTime(billing["billing_period_end"]),
		usageResetTime(billing["resetAt"]), usageResetTime(billing["resetsAt"]), usageResetTime(billing["periodEnd"]),
	)
	quotas := map[string]any{"_config": config}
	tier := grokSubscriptionTier(user, config)
	subAccess := tier != "" && !freeTierRe.MatchString(tier)

	monthlyLimit := usageNum(firstNonEmptyAny(config["monthlyLimit"], config["monthly_limit"], billing["monthlyLimit"], billing["monthly_limit"]), math.NaN())
	includedUsed := usageNum(firstNonEmptyAny(config["includedUsed"], config["included_used"], billing["includedUsed"], billing["included_used"]), math.NaN())
	totalUsed := usageNum(firstNonEmptyAny(config["totalUsed"], config["total_used"], billing["totalUsed"], billing["total_used"]), math.NaN())
	if !math.IsNaN(monthlyLimit) && monthlyLimit > 0 {
		used := 0.0
		if !math.IsNaN(includedUsed) {
			used = includedUsed
		} else if !math.IsNaN(totalUsed) {
			used = totalUsed
		}
		quotas["Monthly included"] = grokMakeQuota(used, monthlyLimit, periodEnd)
	}
	onDemandCap := usageNum(firstNonEmptyAny(config["onDemandCap"], billing["onDemandCap"]), math.NaN())
	onDemandUsed := usageNum(firstNonEmptyAny(config["onDemandUsed"], billing["onDemandUsed"]), math.NaN())
	if !math.IsNaN(onDemandCap) && onDemandCap > 0 {
		used := 0.0
		if !math.IsNaN(onDemandUsed) {
			used = math.Max(0, onDemandUsed)
		}
		quotas["On-demand"] = grokMakeQuota(used, onDemandCap, periodEnd)
	} else if !subAccess && !math.IsNaN(onDemandCap) && onDemandCap == 0 && !math.IsNaN(onDemandUsed) {
		quotas["On-demand"] = map[string]any{
			"used": 1, "total": 1, "remainingPercentage": 0,
			"resetAt": nil, "unlimited": false,
		}
		if periodEnd != "" {
			quotas["On-demand"].(map[string]any)["resetAt"] = periodEnd
		}
	}
	prepaid := usageNum(firstNonEmptyAny(config["prepaidBalance"], billing["prepaidBalance"]), math.NaN())
	if !math.IsNaN(prepaid) && prepaid > 0 {
		quotas["Prepaid"] = map[string]any{
			"used": 0, "total": prepaid, "remainingPercentage": 100,
			"resetAt": nil, "unlimited": false,
		}
	}
	usedPct := usageNum(firstNonEmptyAny(config["creditUsagePercent"], config["credit_usage_percent"], billing["creditUsagePercent"]), math.NaN())
	if !math.IsNaN(usedPct) && usedPct >= 0 {
		quotas["Weekly SuperGrok"] = grokMakeQuota(math.Max(0, math.Min(100, usedPct)), 100, periodEnd)
	}
	for _, bag := range creditBags(billing, config) {
		total := usageNum(firstNonEmptyAny(bag["total"], bag["limit"], bag["cap"], bag["allocation"], bag["amount"]), math.NaN())
		used := usageNum(firstNonEmptyAny(bag["used"], bag["spent"], bag["consumed"]), math.NaN())
		remaining := usageNum(firstNonEmptyAny(bag["remaining"], bag["balance"], bag["left"]), math.NaN())
		if !math.IsNaN(total) && total > 0 {
			resolved := 0.0
			if !math.IsNaN(used) {
				resolved = used
			} else if !math.IsNaN(remaining) {
				resolved = math.Max(0, total-remaining)
			}
			if _, exists := quotas["Credits"]; !exists {
				reset := usageResetTime(firstNonEmptyAny(bag["resetAt"], bag["resetsAt"], bag["end"]))
				if reset == "" {
					reset = periodEnd
				}
				quotas["Credits"] = grokMakeQuota(resolved, total, reset)
			}
		} else if !math.IsNaN(remaining) && remaining >= 0 {
			if _, exists := quotas["Credits"]; !exists {
				tot := remaining
				pct := 100.0
				if remaining <= 0 {
					tot = 1
					pct = 0
				}
				quotas["Credits"] = map[string]any{
					"used": 0, "total": tot, "remainingPercentage": pct,
					"resetAt": nil, "unlimited": false,
				}
				if periodEnd != "" {
					quotas["Credits"].(map[string]any)["resetAt"] = periodEnd
				}
			}
		}
	}
	return quotas, periodEnd
}

func creditBags(billing, config map[string]any) []map[string]any {
	// Upstream order: root.credits, root.creditBalance, root.usage,
	// config.credits, config.includedCredits, config.subscriptionCredits.
	ordered := []map[string]any{}
	for _, bag := range []map[string]any{
		nestedMap(billing, "credits"), nestedMap(billing, "creditBalance"), nestedMap(billing, "usage"),
		nestedMap(config, "credits"), nestedMap(config, "includedCredits"), nestedMap(config, "subscriptionCredits"),
	} {
		if len(bag) > 0 {
			ordered = append(ordered, bag)
		}
	}
	return ordered
}
