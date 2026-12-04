package dashboard

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"9router/proxy/internal/providers"
)

func usageCreds(data map[string]any) (accessToken, apiKey string, psd map[string]any) {
	if data == nil {
		return "", "", nil
	}
	accessToken, _ = data["accessToken"].(string)
	apiKey, _ = data["apiKey"].(string)
	if psd, ok := data["providerSpecificData"].(map[string]any); ok {
		return accessToken, apiKey, psd
	}
	return accessToken, apiKey, map[string]any{}
}

// fetchZedUsage ports open-sse/services/usage/zed.js: GET /client/users/me
// with the layer-1 "{user_id} {access_token}" auth header. Zed's plan data is
// nested under `plan`, its quota buckets under `plan.usage`, and a
// model_requests limit of 0 means token billing (not a zero request quota).
func fetchZedUsage(ctx context.Context, accessToken string, psd map[string]any) usageResult {
	userID := psdStr(psd, "userId")
	if accessToken == "" {
		return usageResult{message: "Zed access token not available. Re-connect Zed to view quota."}
	}
	if userID == "" {
		return usageResult{message: "Zed credential is missing user id. Re-connect Zed to view quota."}
	}

	url := providers.ZedCloudBaseURL() + "/client/users/me"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return usageResult{message: "Zed error: " + err.Error()}
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", providers.ZedAuthHeader(providers.ZedCredentials{AccessToken: accessToken, UserID: userID}))
	if systemID := psdStr(psd, "systemId"); systemID != "" {
		req.Header.Set(providers.ZedSystemIDHeader, systemID)
	}
	client := &http.Client{Timeout: usageHTTPTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return usageResult{message: "Zed error: " + err.Error()}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return usageResult{message: "Zed error: " + err.Error()}
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return usageResult{message: "Zed authentication failed. Sign in again from the dashboard or Zed editor."}
	}
	if resp.StatusCode != http.StatusOK {
		return usageResult{message: fmt.Sprintf("Zed error: upstream returned %d", resp.StatusCode)}
	}
	return parseZedUsage(raw)
}

func parseZedUsage(raw []byte) usageResult {
	var doc struct {
		Plan struct {
			PlanV3             string `json:"plan_v3"`
			PlanV2             string `json:"plan_v2"`
			Plan               string `json:"plan"`
			HasOverdueInvoices bool   `json:"has_overdue_invoices"`
			TrialStartedAt     string `json:"trial_started_at"`
			SubscriptionPeriod struct {
				EndedAt string `json:"ended_at"`
			} `json:"subscription_period"`
			Usage map[string]jsontext.Value `json:"usage"`
		} `json:"plan"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return usageResult{message: "Zed error: " + err.Error()}
	}
	planID := firstNonEmptyStr(doc.Plan.PlanV3, doc.Plan.PlanV2, doc.Plan.Plan)
	label := formatZedPlanLabel(planID)
	if doc.Plan.TrialStartedAt != "" && !strings.Contains(strings.ToLower(label), "trial") {
		label += " (Trial active)"
	}
	resetAt := usageResetTime(doc.Plan.SubscriptionPeriod.EndedAt)

	quotas := make(map[string]any)
	var message string
	for _, spec := range []struct {
		key     string
		aliases []string
		label   string
	}{
		{"edit_predictions", []string{"edit_predictions", "editPredictions"}, "Edit Predictions"},
		{"model_requests", []string{"model_requests", "modelRequests"}, "Hosted Model Requests"},
	} {
		var bucket map[string]any
		for _, key := range spec.aliases {
			if val, ok := doc.Plan.Usage[key]; ok {
				_ = json.Unmarshal(val, &bucket)
				break
			}
		}
		if bucket == nil {
			continue
		}
		used := zedUsageNumber(bucket["used"])
		limit, unlimited := zedUsageLimit(bucket["limit"])
		if spec.key == "model_requests" && !unlimited && limit <= 0 {
			message = "Hosted AI models are billed per token (not request count). Edit Predictions are tracked below. Token spend is on dashboard.zed.dev."
			continue
		}
		quota := usageQuota(used, limit, resetAt)
		quota["unlimited"] = unlimited
		if unlimited {
			quota["remainingPercentage"] = 100.0
		}
		quotas[spec.label] = quota
	}
	if doc.Plan.HasOverdueInvoices {
		message = "This Zed account has overdue invoices. Usage may be blocked until billing is resolved."
	}
	return usageResult{plan: label, quotas: quotas, message: message}
}

func formatZedPlanLabel(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return "Zed"
	case "zed_free":
		return "Zed Free"
	case "zed_pro":
		return "Zed Pro"
	case "zed_pro_trial":
		return "Zed Pro Trial"
	case "zed_student":
		return "Zed Student"
	case "zed_business":
		return "Zed Business"
	}
	words := strings.Fields(strings.ReplaceAll(raw, "_", " "))
	for i, w := range words {
		if w == "" {
			continue
		}
		words[i] = strings.ToUpper(w[:1]) + strings.ToLower(w[1:])
	}
	return strings.Join(words, " ")
}

func zedUsageNumber(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f
	}
	return 0
}

func zedUsageLimit(v any) (float64, bool) {
	switch n := v.(type) {
	case string:
		if strings.EqualFold(strings.TrimSpace(n), "unlimited") {
			return 0, true
		}
		return zedUsageNumber(n), false
	case map[string]any:
		if n["unlimited"] == true {
			return 0, true
		}
		return zedUsageNumber(n["limited"]), false
	}
	return zedUsageNumber(v), false
}
