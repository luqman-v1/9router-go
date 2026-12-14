package dashboard

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ---------- ollama cloud: GET /api/usage + POST /api/me ----------

// ollamaRatioQuota mirrors upstream ratioQuota: `usage` is a 0..1 ratio, and
// no absolute `remaining` is set because the UI reads remainingPercentage.
func ollamaRatioQuota(ratio float64, resetAt string) map[string]any {
	used := math.Round(math.Max(0, math.Min(1, ratio)) * 100)
	quota := map[string]any{
		"used": used, "total": float64(100), "remainingPercentage": 100 - used,
		"resetAt": nil, "unlimited": false,
	}
	if resetAt != "" {
		quota["resetAt"] = resetAt
	}
	return quota
}

// ollamaLimitWindows mirrors upstream OLLAMA_LIMIT_WINDOWS. The monthly entry
// is not optional: a free Ollama account reports `limits.monthly` and nothing
// else, so a port that only reads session/weekly reports "no usage limits" for
// exactly the accounts that do have a quota.
var ollamaLimitWindows = []struct{ Key, Label string }{
	{"session", "Session (5h)"},
	{"weekly", "Weekly (7d)"},
	{"monthly", "Monthly"},
}

// nextMonthlyResetFromSignup mirrors upstream nextMonthlyResetFromSignup:
// "usage resets monthly from the date you signed up" (ollama.com/pricing).
func nextMonthlyResetFromSignup(createdAt string, now time.Time) string {
	anchor, err := time.Parse(time.RFC3339, createdAt)
	if err != nil {
		return ""
	}
	anchor = anchor.UTC()
	elapsed := (now.Year()-anchor.Year())*12 + int(now.Month()) - int(anchor.Month())
	for i := max(elapsed, 0); i <= elapsed+1; i++ {
		candidate := addUTCMonths(anchor, i)
		if candidate.After(now) {
			return candidate.Format(time.RFC3339)
		}
	}
	return ""
}

// addUTCMonths clamps the day to the target month's length (Jan 31 + 1 month
// is Feb 28/29), matching upstream addUtcMonths.
func addUTCMonths(t time.Time, months int) time.Time {
	total := int(t.Month()) - 1 + months
	year := t.Year() + total/12
	month := time.Month(total%12 + 1)
	if total%12 < 0 {
		year = t.Year() + (total-11)/12
		month = time.Month(total%12 + 13)
	}
	lastDay := time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
	return time.Date(year, month, min(t.Day(), lastDay), t.Hour(), t.Minute(), t.Second(), 0, time.UTC)
}

// Ollama Cloud endpoints. Vars, not consts, so tests can point them at a
// local server.
var (
	ollamaUsageURL   = "https://ollama.com/api/usage"
	ollamaMeURL      = "https://ollama.com/api/me"
	ollamaBalanceURL = "https://ollama.com/api/balance"
)

func fetchOllamaUsage(ctx context.Context, apiKey string) usageResult {
	if strings.TrimSpace(apiKey) == "" {
		return usageResult{message: "Ollama Cloud API key not available."}
	}
	headers := map[string]string{
		"Authorization": "Bearer " + strings.TrimSpace(apiKey),
		"Accept":        "application/json",
	}
	status, _, out, err := usageGet(ctx, ollamaUsageURL, headers)
	if err != nil {
		return usageResult{message: fmt.Sprintf("Ollama Cloud error: %v", err)}
	}
	if status == 401 || status == 403 {
		return usageResult{message: "Ollama Cloud API key invalid or expired."}
	}
	if status < 200 || status >= 300 {
		return usageResult{message: fmt.Sprintf("Ollama Cloud usage API error (%d).", status)}
	}
	data := usageJSON(out)
	if data == nil {
		return usageResult{message: "Ollama Cloud usage response was not JSON."}
	}
	plan := "Ollama Cloud"
	meHeaders := map[string]string{
		"Authorization":  "Bearer " + strings.TrimSpace(apiKey),
		"Accept":         "application/json",
		"Content-Length": "0",
	}
	// /api/me also carries the raw plan name and signup date. The free plan
	// resets monthly from signup, and Ollama exposes no reset timestamp, so this
	// is the only source for the monthly row's reset.
	mePlanRaw, meCreatedAt := "", ""
	if s, _, meOut, meErr := usageDo(ctx, http.MethodPost, ollamaMeURL, meHeaders, nil); meErr == nil && s >= 200 && s < 300 {
		if me := usageJSON(meOut); me != nil {
			mePlanRaw = strings.TrimSpace(usageStr(me["Plan"]))
			meCreatedAt = usageStr(me["CreatedAt"])
			if mePlanRaw != "" {
				plan = strings.ToUpper(mePlanRaw[:1]) + strings.ToLower(mePlanRaw[1:])
			}
		}
	}
	monthlyResetAt := ""
	if strings.EqualFold(mePlanRaw, "free") && meCreatedAt != "" {
		monthlyResetAt = nextMonthlyResetFromSignup(meCreatedAt, time.Now().UTC())
	}
	var limits map[string]any
	if l, ok := data["limits"].(map[string]any); ok {
		limits = l
	}
	quotas := make(map[string]any, len(ollamaLimitWindows))
	for _, window := range ollamaLimitWindows {
		entry, ok := limits[window.Key].(map[string]any)
		if !ok {
			continue
		}
		raw, present := entry["usage"]
		if !present || raw == nil {
			continue
		}
		ratio, ok := usageNumOK(raw)
		if !ok {
			continue
		}
		resetAt := ""
		if window.Key == "monthly" {
			resetAt = monthlyResetAt
		}
		quotas[window.Label] = ollamaRatioQuota(ratio, resetAt)
	}
	// Ollama Cloud moved the active quota limits to /api/balance; /api/usage
	// now only carries activity history, so accounts on the new API report
	// nothing from the limits map above.
	if len(quotas) == 0 {
		ollamaBalanceQuotas(ctx, apiKey, quotas)
	}
	if len(quotas) == 0 {
		// "No usage limits reported" read as "this account has no limits"; the
		// account is connected and simply answered without a quota payload, so
		// the row says that instead of implying unlimited quota.
		return usageResult{plan: plan, message: "Ollama Cloud did not report quota data for this connection.", quotas: map[string]any{}}
	}
	return usageResult{plan: plan, quotas: quotas}
}

// ollamaBalanceQuotas parses https://ollama.com/api/balance into the quota
// table: the session (5h) and weekly (7d) remaining percentages with their
// reset timestamps, the USD allowance window, and purchased credits.
// Best-effort — a missing or malformed balance leaves the table empty so the
// caller keeps its "no usage limits" message.
func ollamaBalanceQuotas(ctx context.Context, apiKey string, quotas map[string]any) {
	headers := map[string]string{
		"Authorization": "Bearer " + strings.TrimSpace(apiKey),
		"Accept":        "application/json",
	}
	status, _, out, err := usageGet(ctx, ollamaBalanceURL, headers)
	if err != nil || status < 200 || status >= 300 {
		return
	}
	balance := usageJSON(out)
	if balance == nil {
		return
	}
	inc, _ := balance["included"].(map[string]any)
	ollamaRemainingWindow := func(key, label string) {
		entry, ok := inc[key].(map[string]any)
		if !ok {
			return
		}
		// A missing or non-numeric remaining_percent reads as untouched, not
		// as exhausted.
		rem := 100.0
		if v, ok := usageNumOK(entry["remaining_percent"]); ok {
			rem = math.Max(0, math.Min(100, v))
		}
		quota := map[string]any{
			"used": math.Round((100-rem)*100) / 100, "total": float64(100),
			"remainingPercentage": rem, "resetAt": nil, "unlimited": false,
		}
		if s := usageStr(entry["resets_at"]); s != "" {
			quota["resetAt"] = s
		}
		quotas[label] = quota
	}
	if inc != nil {
		ollamaRemainingWindow("session", "Session (5h)")
		ollamaRemainingWindow("weekly", "Weekly (7d)")

		_, aPresent := inc["allowance_usd"]
		_, bPresent := inc["balance_usd"]
		if aPresent && bPresent {
			allowance, _ := usageNumOK(inc["allowance_usd"])
			balanceUSD, _ := usageNumOK(inc["balance_usd"])
			remPct := 0.0
			if allowance > 0 {
				remPct = math.Round(balanceUSD/allowance*10000) / 100
			}
			quota := map[string]any{
				"used":  math.Max(0, math.Round((allowance-balanceUSD)*100)/100),
				"total": allowance, "remainingPercentage": remPct,
				"resetAt": nil, "unlimited": false, "unit": "USD",
			}
			if period, ok := inc["period"].(map[string]any); ok {
				if s := usageStr(period["until"]); s != "" {
					quota["resetAt"] = s
				}
			}
			quotas["Allowance ($)"] = quota
		}
	}
	if purchased, ok := balance["purchased"].(map[string]any); ok {
		if v, ok := usageNumOK(purchased["balance_usd"]); ok && v > 0 {
			quotas["Purchased Credits"] = map[string]any{
				"used": float64(0), "total": v, "remainingPercentage": float64(100),
				"isCreditBalance": true, "currency": "$",
			}
		}
	}
}

func usageNumOK(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		if !math.IsNaN(n) && !math.IsInf(n, 0) {
			return n, true
		}
	case string:
		if s := strings.TrimSpace(n); s != "" {
			if f, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
				return f, true
			}
		}
	}
	return 0, false
}
