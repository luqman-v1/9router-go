// Command count-catalog prints the provider and model counts the README
// headline claims, computed from the catalog this binary serves so the number
// can never drift from the code. Regenerate with:
//
//	go run ./scripts/count-catalog
//
// It replaces a hand-edited count: the catalog changes with every provider
// port, and a count typed by hand in the README is stale the day after.
package main

import (
	"fmt"

	"9router/proxy/internal/providers"
)

func main() {
	models := make(map[string]bool)
	pairs := 0
	free := 0
	for id, meta := range providers.ProviderRegistry {
		for _, m := range providers.GetProviderModels(id) {
			models[m] = true
			pairs++
		}
		if meta.Category == providers.CategoryFree || meta.Category == providers.CategoryFreeTier {
			free++
		}
	}
	fmt.Printf("providers: %d\n", len(providers.ProviderRegistry))
	fmt.Printf("models (distinct ids): %d\n", len(models))
	fmt.Printf("models (provider/model pairs): %d\n", pairs)
	fmt.Printf("free providers: %d\n", free)
}
