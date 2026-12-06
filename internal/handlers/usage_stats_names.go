package handlers

import (
	"9router/proxy/internal/db"
	"math"
	"strings"
)

// loadUsageStatsNames builds the three display-name maps the usage endpoint
// needs: connection id to a friendly account name, provider node id to its
// dashboard name, and every stored API-key form to the key's name.
func loadUsageStatsNames(repo *db.Repo) (connMap, nodeNameMap, keyNames map[string]string) {
	// Load connection mapping for friendly account names
	connMap = make(map[string]string)
	if conns, err := repo.GetProviderConnections("", true); err == nil {
		for _, c := range conns {
			name := c.ID
			if c.Name != nil && *c.Name != "" {
				name = *c.Name
			} else if c.Email != nil && *c.Email != "" {
				name = *c.Email
			}
			connMap[c.ID] = name
		}
	}

	// Load provider nodes for custom reverse-proxy display names
	nodeNameMap = make(map[string]string)
	if nodes, err := repo.GetProviderNodes(); err == nil {
		for _, n := range nodes {
			if n.ID != "" && n.Name != nil && *n.Name != "" {
				nodeNameMap[n.ID] = *n.Name
			}
		}
	}

	// Friendly names for the API-key breakdown. The stored value is not
	// uniform across the shared database: rows this build writes keep only
	// the masked key, while rows the Next.js dashboard wrote keep the full
	// one. Index both forms so a stored row resolves either way.
	keyNames = make(map[string]string)
	if keys, err := repo.GetApiKeys(); err == nil {
		for _, k := range keys {
			if k.Name == nil || *k.Name == "" {
				continue
			}
			trimmed := strings.TrimSpace(k.Key)
			if trimmed != "" {
				keyNames[trimmed] = *k.Name
				if m := maskAPIKeyForStats(trimmed); m != "" {
					keyNames[m] = *k.Name
				}
			}
			keyNames[k.Key] = *k.Name
			if m := maskAPIKeyForStats(k.Key); m != "" {
				keyNames[m] = *k.Name
			}
		}
	}
	return connMap, nodeNameMap, keyNames
}

// applyUsageStatsTotals rolls the per-provider buckets up into the response
// totals. Errors are counted separately, so the success rate is measured
// against requests plus errors rather than against the buckets alone.
func applyUsageStatsTotals(resp *UsageStatsResponse) {
	successfulRequests := 0
	for _, p := range resp.ByProvider {
		successfulRequests += p.Requests
		resp.TotalPromptTokens += p.PromptTokens
		resp.TotalCompletionTokens += p.CompletionTokens
		resp.TotalCachedTokens += p.CachedTokens
		resp.TotalCost += p.Cost
	}
	resp.TotalRequests = successfulRequests + resp.TotalErrors
	if resp.TotalRequests > 0 {
		rate := math.Round(float64(successfulRequests)/float64(resp.TotalRequests)*1000) / 10
		resp.SuccessRate = &rate
	}
}
