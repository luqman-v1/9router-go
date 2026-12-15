package pricing

import (
	"strings"
	"sync"
)

// UserPricingOverrides is the operator price layer: provider -> model ->
// per-million-token rates. Port of the OmniRoute user-pricing overlay
// contract (src/lib/catalogUserPricing.ts over db/modelPricing.ts pricing
// source `user`): an operator-set price must win over the models.dev /
// LiteLLM synced catalog and the built-in tables, in cost accounting and in
// GET /v1/models alike. The write surface is the settings row
// (userModelPricing), which the dashboard's settings endpoint already
// carries; there is no new endpoint.

type UserPricingOverrides map[string]map[string]ModelPricing

var (
	userPricingMu      sync.RWMutex
	userPricingOverlay UserPricingOverrides
)

// SetUserPricingOverrides replaces the overlay wholesale (a pricing write
// replaces the source, as upstream's replacePricingSource does). Keys are
// lowercased so a lookup never depends on the spelling the operator typed,
// and a zero-rate row is dropped: an all-zero override is not a price.
func SetUserPricingOverrides(o UserPricingOverrides) {
	norm := make(UserPricingOverrides, len(o))
	for provider, models := range o {
		p := strings.ToLower(strings.TrimSpace(provider))
		if p == "" || len(models) == 0 {
			continue
		}
		row := make(map[string]ModelPricing, len(models))
		for model, rates := range models {
			m := strings.ToLower(strings.TrimSpace(model))
			if m == "" || rates == (ModelPricing{}) {
				continue
			}
			row[m] = rates
		}
		if len(row) > 0 {
			norm[p] = row
		}
	}
	userPricingMu.Lock()
	userPricingOverlay = norm
	userPricingMu.Unlock()
}

// LookupUserPricing resolves an operator price for provider/model. The
// fallbacks mirror the spec's lookupUserCatalogPricing: the provider with a
// "-cn" suffix stripped, and the model with dots folded to hyphens or its
// path tail, so one operator spelling still prices the model a request
// names.
func LookupUserPricing(provider, model string) (ModelPricing, bool) {
	userPricingMu.RLock()
	defer userPricingMu.RUnlock()
	if len(userPricingOverlay) == 0 || provider == "" || model == "" {
		return ModelPricing{}, false
	}
	lowerProvider := strings.ToLower(provider)
	row, ok := userPricingOverlay[lowerProvider]
	if !ok {
		row, ok = userPricingOverlay[strings.TrimSuffix(lowerProvider, "-cn")]
		if !ok {
			return ModelPricing{}, false
		}
	}
	lower := strings.ToLower(model)
	for _, key := range [...]string{lower, strings.ReplaceAll(lower, ".", "-"), tailAfterSlash(lower)} {
		if key == "" {
			continue
		}
		if p, ok := row[key]; ok {
			return p, true
		}
	}
	return ModelPricing{}, false
}

func tailAfterSlash(s string) string {
	if idx := strings.LastIndex(s, "/"); idx != -1 {
		return s[idx+1:]
	}
	return s
}
