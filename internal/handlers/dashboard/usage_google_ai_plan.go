package dashboard

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"

	json "encoding/json/v2"
)

// Google AI Ultra plan quota — upstream open-sse/services/usage/google-ai-plan.js
// (decolua/9router 61d3e1b3).
//
//   GET {quotaBase}/{model}:getUsagePerUserQuota   (v1alpha, per-model read)
//   Auth: Bearer <accessToken> (the plan's per-user quota scope)
//
// Each answer carries percent rows ({quotaItems: [{type, resetTime,
// remainingPercentage}]}) on a 100 base; a missing percentage means the
// allowance is spent. Models outside the plan answer 400 "not supported for
// per-user quota" — skipped, same as upstream.

// googleAiPlanQuotaBaseURL is the per-user-quota endpoint base. Chat rides
// v1beta; the quota read stays on v1alpha, per the upstream registry comment.
var googleAiPlanQuotaBaseURL = "https://generativelanguage.googleapis.com/v1alpha/models"

const (
	googleAiPlanPlan    = "Google AI Ultra"
	googleAiPlanUA      = "opencode/2.5.1"
	googleAiPlanQuotaPc = 100
)

// googleAiPlanModels is the plan's catalog with the display names upstream
// publishes in its registry models[] (the quota rows are labelled per model).
var googleAiPlanModels = []struct{ id, name string }{
	{"gemini-4-hydrogen", "Gemini 4 Hydrogen"},
	{"gemini-4-neon", "Gemini 4 Neon"},
	{"gemini-4-carbon", "Gemini 4 Carbon"},
	{"gemini-3.5-flash-lite", "Gemini 3.5 Flash-Lite"},
	{"gemini-flash-lite-latest", "Gemini Flash-Lite Latest"},
}

func fetchGoogleAiPlanUsage(ctx context.Context, accessToken string) usageResult {
	if strings.TrimSpace(accessToken) == "" {
		return usageResult{plan: googleAiPlanPlan, message: "Google AI Ultra access token not available."}
	}
	headers := map[string]string{
		"Accept":        "application/json",
		"Authorization": "Bearer " + accessToken,
		"User-Agent":    googleAiPlanUA,
	}
	quotas := map[string]any{}
	badStatus := 0
	for _, m := range googleAiPlanModels {
		url := googleAiPlanQuotaBaseURL + "/" + m.id + ":getUsagePerUserQuota"
		status, _, body, err := usageGet(ctx, url, headers)
		if err != nil {
			continue
		}
		if status != http.StatusOK {
			if status == http.StatusUnauthorized || badStatus == 0 {
				badStatus = status
			}
			continue
		}
		var parsed struct {
			QuotaItems []struct {
				Type                string `json:"type"`
				ResetTime           any    `json:"resetTime"`
				RemainingPercentage any    `json:"remainingPercentage"`
			} `json:"quotaItems"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			continue
		}
		for _, item := range parsed.QuotaItems {
			remaining := clampPercent(usageFloat(item.RemainingPercentage))
			typ := strings.ToLower(strings.TrimSpace(item.Type))
			key, name := m.id, m.name
			if typ != "" && typ != "tokens" {
				key, name = m.id+":"+typ, m.name+" ("+typ+")"
			}
			quotas[key] = map[string]any{
				"name":                name,
				"used":                float64(googleAiPlanQuotaPc) - remaining,
				"total":               float64(googleAiPlanQuotaPc),
				"remaining":           remaining,
				"remainingPercentage": remaining,
				"resetAt":             usageResetTime(item.ResetTime),
				"unlimited":           false,
			}
		}
	}
	if len(quotas) > 0 {
		return usageResult{plan: googleAiPlanPlan, quotas: quotas}
	}
	switch badStatus {
	case http.StatusUnauthorized:
		return usageResult{plan: googleAiPlanPlan, message: "Google AI Ultra authentication failed. Reconnect the account."}
	case http.StatusForbidden:
		return usageResult{plan: googleAiPlanPlan, message: "This Google account doesn't have an eligible Google AI Ultra plan."}
	case 0:
		return usageResult{plan: googleAiPlanPlan, message: "Google AI Ultra returned no quota data."}
	}
	return usageResult{plan: googleAiPlanPlan, message: fmt.Sprintf("Google AI Ultra quota error (%d).", badStatus)}
}

func clampPercent(v float64) float64 {
	return math.Max(0, math.Min(googleAiPlanQuotaPc, v))
}

func usageFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case string:
		// A percentage that arrives as a string ("75") still reads as a
		// remaining fraction; anything else is spent.
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		if err != nil {
			return 0
		}
		return f
	default:
		return 0
	}
}
