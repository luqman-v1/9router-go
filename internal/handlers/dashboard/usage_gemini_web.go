package dashboard

import (
	"context"
	"fmt"
	"strings"

	"9router/proxy/internal/proxy/executor"
)

func fetchGeminiWebUsage(ctx context.Context, apiKey string) usageResult {
	cookie := executor.GeminiWebCookieHeader(apiKey)
	if strings.TrimSpace(cookie) == "" {
		return usageResult{
			plan:    "Gemini Web",
			message: "No cookie configured — an anonymous gemini.google.com session has no quota to report.",
		}
	}
	buckets, err := executor.GeminiWebQuota(ctx, cookie)
	if err != nil {
		return usageResult{plan: "Gemini Web", message: fmt.Sprintf("Failed to fetch Gemini Web quota: %v", err)}
	}
	if len(buckets) == 0 {
		// The quota RPC is answered by a signed-in session only. A credential
		// with nothing to sign is answered as a visitor's, and a visitor has
		// no allowance to report — so the emptiness is the site's answer, not
		// a missing feature.
		message := "Gemini Web connected, but the site reported no quota windows."
		if !executor.GeminiWebHasSessionTimestamp(cookie) {
			message = "Gemini Web connected, but the site reported no quota: the cookie carries no " +
				"__Secure-1PSIDTS, so it is answered as an anonymous visitor. Copy the whole cookie header, " +
				"including __Secure-1PSIDTS, to see the account's windows."
		}
		return usageResult{plan: "Gemini Web", message: message}
	}
	quotas := make(map[string]any, len(buckets))
	for _, bucket := range buckets {
		row := map[string]any{
			"used":        bucket.Used,
			"total":       bucket.Total,
			"remaining":   bucket.Remaining,
			"displayName": bucket.Label,
		}
		if bucket.ResetAt != "" {
			row["resetAt"] = bucket.ResetAt
		}
		if bucket.Total > 0 {
			row["remainingPercentage"] = bucket.Remaining * 100 / bucket.Total
		}
		if bucket.Unlimited {
			row["unlimited"] = true
		}
		quotas[bucket.ID] = row
	}
	return usageResult{plan: "Gemini Web", quotas: quotas}
}
