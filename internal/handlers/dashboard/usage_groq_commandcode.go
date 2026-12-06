package dashboard

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ---------- groq: rate-limit headers on GET /openai/v1/models ----------

// freeTierRe classifies subscription tiers that carry no paid capacity. It
// sits at package scope because the grok usage parsers run it per billing
// record: recompiling per call cost 15.4 us and 92 allocations per check
// (issue #1630), against ~0.2 us and no allocations for the compiled form.
var freeTierRe = regexp.MustCompile(`^(?i)(free|none|null)$`)

var groqDurationRe = regexp.MustCompile(`(\d+(?:\.\d+)?)(ms|s|m|h)`)

func parseGroqDurationMs(value string) (int64, bool) {
	matches := groqDurationRe.FindAllStringSubmatch(value, -1)
	if len(matches) == 0 {
		return 0, false
	}
	var total float64
	for _, m := range matches {
		amt, _ := strconv.ParseFloat(m[1], 64)
		switch m[2] {
		case "h":
			total += amt * 3600000
		case "m":
			total += amt * 60000
		case "ms":
			total += amt
		default:
			total += amt * 1000
		}
	}
	return int64(total), true
}

func groqRateLimitQuota(h http.Header, limitKey, remainingKey, resetKey string) map[string]any {
	limitRaw, remainingRaw := h.Get(limitKey), h.Get(remainingKey)
	if limitRaw == "" || remainingRaw == "" {
		return nil
	}
	limit, err1 := strconv.ParseFloat(strings.TrimSpace(limitRaw), 64)
	remaining, err2 := strconv.ParseFloat(strings.TrimSpace(remainingRaw), 64)
	if err1 != nil || err2 != nil || math.IsNaN(limit) || math.IsNaN(remaining) {
		return nil
	}
	resetAt := ""
	if ms, ok := parseGroqDurationMs(h.Get(resetKey)); ok {
		resetAt = time.Now().Add(time.Duration(ms) * time.Millisecond).UTC().Format(time.RFC3339)
	}
	return usageQuota(limit-remaining, limit, resetAt)
}

func fetchGroqUsage(ctx context.Context, apiKey string) usageResult {
	if strings.TrimSpace(apiKey) == "" {
		return usageResult{message: "Groq API key not available. Add a key to view usage."}
	}
	status, headers, out, err := usageGet(ctx, "https://api.groq.com/openai/v1/models", map[string]string{
		"Authorization": "Bearer " + strings.TrimSpace(apiKey),
		"Accept":        "application/json",
	})
	if err != nil {
		return usageResult{message: fmt.Sprintf("Groq error: %v", err)}
	}
	if status == 401 || status == 403 {
		return usageResult{plan: "Groq", message: "Groq authentication failed. Check the API key."}
	}
	if status < 200 || status >= 300 {
		msg := fmt.Sprintf("Groq usage API error (%d)", status)
		if t := strings.TrimSpace(string(out)); t != "" {
			if len(t) > 120 {
				t = t[:120]
			}
			msg += ": " + t
		}
		return usageResult{plan: "Groq", message: msg}
	}
	requests := groqRateLimitQuota(headers, "x-ratelimit-limit-requests", "x-ratelimit-remaining-requests", "x-ratelimit-reset-requests")
	tokens := groqRateLimitQuota(headers, "x-ratelimit-limit-tokens", "x-ratelimit-remaining-tokens", "x-ratelimit-reset-tokens")
	if requests == nil && tokens == nil {
		return usageResult{plan: "Groq", message: "Groq connected. No rate-limit data reported for this key yet.", quotas: map[string]any{}}
	}
	quotas := map[string]any{}
	if requests != nil {
		quotas["Requests"] = requests
	}
	if tokens != nil {
		quotas["Tokens"] = tokens
	}
	return usageResult{plan: "Groq", quotas: quotas}
}

// ---------- commandcode: whoami → credits + subscriptions ----------

// commandCodeAPIBase is a var so tests can point the usage fetch and the
// connection probe at a local server.
var commandCodeAPIBase = "https://api.commandcode.ai"

var commandCodePlanNames = map[string]string{
	"individual-go": "Go", "individual-go-v1": "Go", "individual-goat": "GOAT",
	"individual-pro": "Pro", "individual-pro-v1": "Pro",
	"individual-provider": "Provider",
	"individual-max":      "Max", "individual-ultra": "Ultra", "teams-pro": "Teams Pro",
}

var commandCodePlanCaps = map[string]float64{
	"individual-go": 10, "individual-go-v1": 10, "individual-goat": 70,
	"individual-pro": 30, "individual-pro-v1": 80, "individual-provider": 15,
	"individual-max": 150, "individual-ultra": 300, "teams-pro": 40,
}

// The API also returns the bare tier ids ("go", "pro", ...); fold them onto
// the full plan ids the name/cap tables are keyed by.
var commandCodePlanAliases = map[string]string{
	"go": "individual-go", "go-v1": "individual-go-v1", "goat": "individual-goat",
	"pro": "individual-pro", "provider": "individual-provider",
	"max": "individual-max", "ultra": "individual-ultra",
}

func normalizeCommandCodePlanID(planID string) string {
	normalized := strings.ToLower(strings.TrimSpace(planID))
	if alias, ok := commandCodePlanAliases[normalized]; ok {
		return alias
	}
	return normalized
}

func commandCodeWindow(win any) map[string]any {
	m, ok := win.(map[string]any)
	if !ok {
		return nil
	}
	used := usageNum(m["used"], 0)
	total := usageNum(m["cap"], 0)
	if total <= 0 && used <= 0 {
		return nil
	}
	total = math.Max(0, total)
	used = math.Max(0, used)
	percentage, colorPercentage := 0.0, 100.0
	if total > 0 {
		percentage = math.Round(used / total * 100)
		colorPercentage = math.Round((total - used) / total * 100)
	}
	resetAt := usageResetTimeToNil(m["resetAt"])
	return map[string]any{
		"used": used, "total": total, "remaining": math.Max(0, total-used),
		"percentage": percentage, "colorPercentage": colorPercentage,
		"percentageIsUsed": true, "unlimited": false, "resetAt": resetAt,
		// A window with no usage and no reset is an idle window, not an
		// unknown one; the table says so instead of rendering N/A.
		"emptyMessage": emptyWindowMessage(used, resetAt),
	}
}

func emptyWindowMessage(used float64, resetAt any) any {
	if used == 0 && resetAt == nil {
		return "No usage in this window"
	}
	return nil
}

func usageResetTimeToNil(v any) any {
	if s := usageResetTime(v); s != "" {
		return s
	}
	return nil
}

func fetchCommandCodeUsage(ctx context.Context, apiKey string) usageResult {
	if strings.TrimSpace(apiKey) == "" {
		return usageResult{message: "Command Code API key not available. Add a key to view usage."}
	}
	base := strings.TrimSuffix(commandCodeAPIBase, "/")
	headers := map[string]string{
		"Authorization": "Bearer " + strings.TrimSpace(apiKey),
		"Accept":        "application/json",
	}
	authErr := usageResult{plan: "Command Code", message: "Command Code authentication failed. Check the API key."}
	status, _, out, err := usageGet(ctx, base+"/alpha/whoami?limits=1", headers)
	if err != nil {
		return usageResult{message: fmt.Sprintf("Command Code error: %v", err)}
	}
	if status == 401 || status == 403 {
		return authErr
	}
	if status < 200 || status >= 300 {
		return usageResult{plan: "Command Code", message: fmt.Sprintf("Command Code usage API error (%d)", status)}
	}
	whoami := usageJSON(out)
	var orgID string
	if org, ok := whoami["org"].(map[string]any); ok {
		orgID, _ = org["id"].(string)
	}
	q := ""
	if orgID != "" {
		q = "?orgId=" + url.QueryEscape(orgID)
	}
	type res struct {
		status int
		out    []byte
		err    error
	}
	creditsCh := make(chan res, 1)
	subsCh := make(chan res, 1)
	go func() {
		s, _, o, e := usageGet(ctx, base+"/alpha/billing/credits"+q, headers)
		creditsCh <- res{s, o, e}
	}()
	go func() {
		s, _, o, e := usageGet(ctx, base+"/alpha/billing/subscriptions"+q, headers)
		subsCh <- res{s, o, e}
	}()
	creditsRes, subsRes := <-creditsCh, <-subsCh
	if creditsRes.err != nil || subsRes.err != nil {
		first := creditsRes.err
		if first == nil {
			first = subsRes.err
		}
		return usageResult{message: fmt.Sprintf("Command Code error: %v", first)}
	}
	for _, s := range []int{creditsRes.status, subsRes.status} {
		if s == 401 || s == 403 {
			return authErr
		}
	}
	if creditsRes.status < 200 || creditsRes.status >= 300 {
		return usageResult{plan: "Command Code", message: fmt.Sprintf("Command Code credits API error (%d)", creditsRes.status)}
	}
	if subsRes.status < 200 || subsRes.status >= 300 {
		return usageResult{plan: "Command Code", message: fmt.Sprintf("Command Code subscriptions API error (%d)", subsRes.status)}
	}
	creditsBody := usageJSON(creditsRes.out)
	subsBody := usageJSON(subsRes.out)
	var rawPlanID string
	if d, ok := subsBody["data"].(map[string]any); ok {
		rawPlanID, _ = d["planId"].(string)
	}
	planID := normalizeCommandCodePlanID(rawPlanID)
	plan := commandCodePlanNames[planID]
	if plan == "" {
		plan = firstNonEmptyStr(rawPlanID, "Command Code")
	}
	capVal := commandCodePlanCaps[planID]
	var credits map[string]any
	if c, ok := creditsBody["credits"].(map[string]any); ok {
		credits = c
	}
	remaining := usageNum(credits["monthlyCredits"], 0) + usageNum(credits["purchasedCredits"], 0) + usageNum(credits["freeCredits"], 0)
	used, total := 0.0, remaining
	if capVal > 0 {
		used = math.Max(0, capVal-remaining)
		total = capVal
	}
	creditsPercentage, creditsColorPercentage := 0.0, 100.0
	if capVal > 0 {
		creditsPercentage = math.Round(used / capVal * 100)
		creditsColorPercentage = math.Round(remaining / capVal * 100)
	}
	var periodEnd any
	if d, ok := subsBody["data"].(map[string]any); ok {
		periodEnd = d["currentPeriodEnd"]
	}
	quotas := map[string]any{
		"Credits": map[string]any{
			"name": "Monthly",
			"used": used, "total": total, "remaining": remaining,
			"percentage": creditsPercentage, "colorPercentage": creditsColorPercentage,
			"percentageIsUsed": true,
			"unlimited":        capVal <= 0, "resetAt": usageResetTimeToNil(periodEnd),
		},
	}
	var windows map[string]any
	if w, ok := creditsBody["windowLimits"].(map[string]any); ok {
		windows = w
	}
	if w := commandCodeWindow(windows["fiveHour"]); w != nil {
		w["name"] = "5-hour limit"
		quotas["Session (5h)"] = w
	}
	if w := commandCodeWindow(windows["weekly"]); w != nil {
		w["name"] = "Weekly limit"
		quotas["Weekly"] = w
	}
	return usageResult{plan: plan, quotas: quotas}
}
