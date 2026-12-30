package dashboard

import (
	"net/http"
	"sort"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/providers"
)

func (h *DashboardHandler) HandleGetProviderCatalog(w http.ResponseWriter, r *http.Request) {
	byCategory := providers.GetCatalogByCategory()

	// Emit in the order the dashboard renders the sections, and include the
	// label and the member count per section so the client does not have to
	// derive either.
	type section struct {
		Key       string                   `json:"key"`
		Label     string                   `json:"label"`
		Count     int                      `json:"count"`
		Providers []providers.ProviderMeta `json:"providers"`
	}
	sections := make([]section, 0, len(providers.CategoryOrder))
	for _, cat := range providers.CategoryOrder {
		metas := byCategory[cat]
		sections = append(sections, section{
			Key:       string(cat),
			Label:     providers.GetCategoryLabel(cat),
			Count:     len(metas),
			Providers: metas,
		})
	}

	// The no-auth set is served alongside the sections rather than folded into
	// one, because it answers a different question: "which providers work
	// without me creating a connection?" — not "what section does this belong
	// to?" A provider appears in both, deliberately.
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"sections":   sections,
		"noAuth":     providers.NoAuthProviders(),
		"kinds":      providers.ServiceKindLabels(),
		"categories": providers.CategoryOrder,
		// The prefixes a provider node may not claim. The add/edit dialog
		// suggests a prefix derived from the node's name, and a suggestion the
		// server answers 409 for is worse than none — so the guard's own set
		// travels with the catalog instead of being re-guessed from the
		// sections above, which do not cover it (57 of 292 keys are absent).
		"reservedPrefixes": providers.ReservedProviderPrefixes(),
		// The providers whose model catalogue HandleGetConnectionModels can
		// enumerate. The dashboard gates its "Check Latest Models" and
		// "Import from /models" actions on this set; the hand-copied lists it
		// replaces drifted, hiding the buttons for providers the backend
		// served (github, codebuddy-cn/intl, free-pi, nous, hcnsec, workbuddy,
		// minimax, commandcode-goat) and dropping "Import from /models" for
		// roughly fifteen more.
		"canListModels": canListModelsProviderIDs(),
	})
}

// canListModelsProviderIDs lists the registry providers providerSupportsModelListing
// accepts, sorted so the payload is stable.
func canListModelsProviderIDs() []string {
	ids := make([]string, 0, 32)
	for id := range providers.ProviderRegistry {
		if providerSupportsModelListing(id) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}
