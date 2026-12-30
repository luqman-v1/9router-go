package dashboard

import (
	"net/http"
	"time"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/quota"
)

// writeConnectionUsage writes the usage response with the burn-rate fields
// attached to the quota rows the estimator tracks (issue #2680).
func writeConnectionUsage(w http.ResponseWriter, connID string, resp map[string]any) {
	attachBurnRates(connID, resp)
	handlerutil.WriteJSON(w, http.StatusOK, resp)
}

// attachBurnRates merges the connection's burn rates into its quota rows: a
// row keyed like a tracked window ("<connectionID>/<key>") gains
// burnFractionPerHour plus the resetAt/observedAt the rate was measured
// against. Additive — rows without a tracked rate are untouched.
func attachBurnRates(connID string, resp map[string]any) {
	rates := quota.RatesFor(connID)
	if len(rates) == 0 {
		return
	}
	quotas, _ := resp["quotas"].(map[string]any)
	for key, row := range quotas {
		rate, ok := rates[key]
		if !ok {
			continue
		}
		rowMap, ok := row.(map[string]any)
		if !ok {
			continue
		}
		rowMap["burnFractionPerHour"] = rate.FractionPerHour
		rowMap["burnResetAt"] = rate.ResetAt.UTC().Format(time.RFC3339)
		rowMap["burnObservedAt"] = rate.ObservedAt.UTC().Format(time.RFC3339)
	}
}
