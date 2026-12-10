package dashboard

import (
	"9router/proxy/internal/headerquota"
)

// headerQuotaResponse renders a captured header-quota snapshot in the same
// shape the per-provider usage fetchers return, so the dashboard quota
// table needs no new code path (issue #2137).
//
// The row is keyed "daily": the upstream headers describe one rolling
// window (MegaSeek's is a UTC day), and the tracker renders rows by their
// key. remainingPercentage derives from total/used like usageQuota does,
// and resetAt keeps the canonical RFC3339 form.
func headerQuotaResponse(provider string, snap headerquota.Snapshot) map[string]any {
	row := map[string]any{
		"used":                snap.Used,
		"total":               snap.Total,
		"resetAt":             nil,
		"unlimited":           false,
		"remainingPercentage": float64(0),
	}
	if snap.Total > 0 {
		pct := 100 * (1 - snap.Used/snap.Total)
		if pct < 0 {
			pct = 0
		}
		row["remainingPercentage"] = pct
	}
	if snap.ResetAt != "" {
		row["resetAt"] = snap.ResetAt
	}
	return map[string]any{
		"plan":   provider,
		"quotas": map[string]any{"daily": row},
		// source tells the dashboard where the numbers came from, which is
		// useful when comparing against a fetched reading.
		"source": "response-headers",
	}
}
