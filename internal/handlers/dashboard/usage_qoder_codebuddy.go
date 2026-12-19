package dashboard

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/proxy/executor"
)

// ---------- qoder: GET openapi quota/usage ----------

func fetchQoderUsage(ctx context.Context, accessToken string) usageResult {
	return fetchQoderUsageAt(ctx, accessToken, "https://openapi.qoder.sh/api/v2/quota/usage")
}

// fetchQoderUsageAt hits the provider's own openapi host, so Qoder and
// Qoder CN each read their own quota instead of sharing one endpoint.
// qoderQuotaJobTokenURL returns the PAT exchange endpoint matching the quota host.
var qoderQuotaJobTokenURL = func(usageURL string) string {
	if strings.Contains(usageURL, "qoder.com.cn") {
		return executor.QoderEndpointsFor("qoder-cn").JobTokenExchangeURL
	}
	return executor.QoderEndpointsFor("qoder").JobTokenExchangeURL
}

func fetchQoderUsageAt(ctx context.Context, accessToken, usageURL string) usageResult {
	token := strings.TrimSpace(accessToken)
	if token == "" {
		return usageResult{message: "Qoder usage unavailable: no access token", bare: true}
	}
	if executor.IsQoderPAT(token) {
		do := func(innerCtx context.Context, method, rawURL string, headers map[string]string, body []byte) (int, []byte, error) {
			status, _, out, err := usageDo(innerCtx, method, rawURL, headers, body)
			return status, out, err
		}
		jobToken, err := executor.ExchangeQoderJobToken(ctx, do, qoderQuotaJobTokenURL(usageURL), token)
		if err != nil {
			return usageResult{message: fmt.Sprintf("Qoder connected. Unable to fetch usage: %v", err), bare: true}
		}
		token = jobToken
	}
	status, _, out, err := usageGet(ctx, usageURL, map[string]string{
		"Authorization": "Bearer " + token,
		"Accept":        "application/json",
	})
	if err != nil {
		return usageResult{message: fmt.Sprintf("Qoder connected. Unable to fetch usage: %v", err), bare: true}
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		// The token is dead, not rate-limited. Qoder device tokens cannot be
		// refreshed — center.qoder.sh answers 403 for device tokens, which
		// upstream's own shared/qoder/constants.js documents — so re-authorizing
		// is the only way back. Say that instead of leaving a bare status code.
		return usageResult{
			plan:    "Qoder",
			message: "Qoder authentication expired. Please re-authorize this connection.",
			bare:    true,
		}
	}
	if status < 200 || status >= 300 {
		return usageResult{message: fmt.Sprintf("Qoder connected. Usage fetch returned %d.", status), bare: true}
	}
	body := usageJSON(out)
	if body == nil {
		return usageResult{message: "Qoder connected. Usage response was not JSON.", bare: true}
	}
	var expiresMs float64
	if e := usageNum(body["expiresAt"], 0); e > 0 {
		expiresMs = e
	}
	resetAt := ""
	if expiresMs > 0 {
		resetAt = time.UnixMilli(int64(expiresMs)).UTC().Format(time.RFC3339)
	}
	userQuota, _ := body["userQuota"].(map[string]any)
	orgQuota, _ := body["orgResourcePackage"].(map[string]any)
	addOnQuota, _ := body["addOnQuota"].(map[string]any)
	strOr := func(m map[string]any, k, fallback string) string {
		if s, _ := m[k].(string); s != "" {
			return s
		}
		return fallback
	}
	quotas := map[string]any{
		"user": map[string]any{
			"total": usageNum(userQuota["total"], 0), "used": usageNum(userQuota["used"], 0),
			"remaining": usageNum(userQuota["remaining"], 0), "unit": strOr(userQuota, "unit", "credits"),
			"resetAt": resetAt,
		},
		"organization": map[string]any{
			"total": usageNum(orgQuota["total"], 0), "used": usageNum(orgQuota["used"], 0),
			"remaining": usageNum(orgQuota["remaining"], 0), "unit": strOr(orgQuota, "unit", "credits"),
			"resetAt": resetAt,
		},
	}
	if addOnTotal := usageNum(addOnQuota["total"], 0); addOnTotal > 0 {
		addOnEntry := map[string]any{
			"total":        addOnTotal,
			"used":         usageNum(addOnQuota["used"], 0),
			"remaining":    usageNum(addOnQuota["remaining"], 0),
			"unit":         strOr(addOnQuota, "unit", "credits"),
			"resetAt":      "",
			"neverExpires": false,
		}
		if detailURL, ok := addOnQuota["detailUrl"].(string); ok && detailURL != "" {
			addOnEntry["detailUrl"] = detailURL
		}
		quotas["addOn"] = addOnEntry
	}
	extra := map[string]any{
		"totalUsagePercentage": usageNum(body["totalUsagePercentage"], 0),
	}
	if b, ok := body["isQuotaExceeded"].(bool); ok {
		extra["isQuotaExceeded"] = b
	}
	if expiresMs > 0 {
		extra["expiresAt"] = expiresMs
	}
	return usageResult{quotas: quotas, extra: extra}
}

// ---------- codebuddy-intl: POST billing meter ----------

var codebuddyIntlHeaders = map[string]string{
	"User-Agent":          "IDE/2.108.1 CodeBuddy/2.108.1",
	"X-Product":           "SaaS",
	"X-IDE-Type":          "IDE",
	"X-IDE-Name":          "IDE",
	"X-Requested-With":    "XMLHttpRequest",
	"X-Codebuddy-Request": "1",
	"Content-Type":        "application/json",
	"Accept":              "application/json",
}

func codebuddyNum(precise, plain any) float64 {
	if s, ok := precise.(string); ok && strings.TrimSpace(s) != "" {
		if f, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f
		}
	}
	return usageNum(plain, 0)
}

func codebuddyCycleEndMs(acc map[string]any) float64 {
	if s := usageResetTime(acc["CycleEndTime"]); s != "" {
		if tm, err := time.Parse(time.RFC3339, s); err == nil {
			return float64(tm.UnixMilli())
		}
	}
	return math.Inf(1)
}

func codebuddyIsRefill(acc map[string]any) bool {
	ce := codebuddyCycleEndMs(acc)
	// DeductionEndTime arrives in unix MILLISECONDS (e.g. 1790429257000);
	// upstream compares it directly against the cycle-end ms.
	de, ok := usageFiniteNum(acc["DeductionEndTime"])
	if math.IsInf(ce, 1) || !ok {
		return false
	}
	return de-ce > float64(2*24*60*60*1000)
}

func codebuddyCadence(acc map[string]any) string {
	start, end := usageResetTime(acc["CycleStartTime"]), usageResetTime(acc["CycleEndTime"])
	if start != "" && end != "" {
		if ts, err1 := time.Parse(time.RFC3339, start); err1 == nil {
			if te, err2 := time.Parse(time.RFC3339, end); err2 == nil {
				days := te.Sub(ts).Hours() / 24
				if days <= 1.5 {
					return "Daily"
				}
				if days <= 10 {
					return "Weekly"
				}
			}
		}
	}
	return "Monthly"
}
