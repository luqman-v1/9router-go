package executor

// Zed's model resolution: which wire provider serves a requested model id,
// and the account catalogue that answers it authoritatively.
//
// The catalogue cache is bounded by entry count and TTL, so it lives here
// rather than in the serving lane.

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/providers"
)

// zedCatalogTTL matches upstream's MODEL_CACHE_TTL_MS (one hour). The cache is
// bounded by entry count: unbounded maps keyed by a credential hash would be a
// memory leak on a router serving many accounts.
const (
	zedCatalogTTL      = time.Hour
	zedCatalogCacheMax = 128
)

type zedCatalogEntry struct {
	byID      map[string]string
	expiresAt time.Time
}

var (
	zedCatalogMu    sync.Mutex
	zedCatalogCache = make(map[string]zedCatalogEntry, zedCatalogCacheMax)
)

// ZedWireModel is the (provider, model) pair Zed's envelope carries: the
// provider names the nested body's dialect, the model is the id inside it.
type ZedWireModel struct {
	Provider string
	Model    string
}

// ZedModelOverrides maps a client-facing model id to an explicit wire target.
// A nil map means "resolve from the model id prefix alone". A value with an
// empty Model keeps the client's id and only pins the provider.
type ZedModelOverrides map[string]ZedWireModel

// ResolveZedModel decides the wire provider and inner model id for a requested
// model. With overrides it uses the account's live catalogue first (upstream
// resolveModel): the catalogue is authoritative because Zed fronts several
// backends and a model id is not a reliable provider hint. The prefix table is
// only the fallback when the catalogue is unavailable or omits the model.
func ResolveZedModel(requested string, overrides ZedModelOverrides) (ZedWireModel, error) {
	id := zedStripModelPrefix(requested)
	if id == "" {
		return ZedWireModel{}, fmt.Errorf("zed: request carries no model id")
	}
	if wire, ok := overrides[id]; ok {
		if wire.Model == "" {
			wire.Model = id
		}
		if wire.Provider == "" {
			wire.Provider = providers.ZedWireProvider(id)
		}
		if wire.Provider == "" {
			return ZedWireModel{}, fmt.Errorf("zed: model %q has no wire provider", id)
		}
		return wire, nil
	}
	provider := providers.ZedWireProvider(id)
	if provider == "" {
		return ZedWireModel{}, fmt.Errorf("zed: model %q is not served by Zed (unknown provider)", id)
	}
	return ZedWireModel{Provider: provider, Model: id}, nil
}

// resolveZedWireModel resolves a model through the account's live catalogue,
// falling back to the id-prefix inference when the catalogue can't say. The
// cache is bounded by entry count and TTL so a process serving many accounts
// cannot grow it without limit.
func resolveZedWireModel(ctx context.Context, client *http.Client, origin string, creds providers.ZedCredentials, requested string) ZedWireModel {
	id := zedStripModelPrefix(requested)
	fallback := ZedWireModel{Model: id, Provider: providers.ZedWireProvider(id)}
	if id == "" {
		return fallback
	}
	key := zedCatalogCacheKey(origin, creds)
	now := time.Now()
	zedCatalogMu.Lock()
	entry, ok := zedCatalogCache[key]
	if ok && now.Before(entry.expiresAt) {
		zedCatalogMu.Unlock()
		return zedWireFromCatalog(entry.byID, id, fallback)
	}
	zedCatalogMu.Unlock()

	catalog, err := providers.ZedFetchModels(ctx, client, creds)
	if err != nil || len(catalog) == 0 {
		return fallback
	}
	byID := make(map[string]string, len(catalog))
	for _, model := range catalog {
		if model.ID == "" || model.IsDisabled {
			continue
		}
		if wire := providers.NormalizeZedWireProvider(model.Provider); wire != "" {
			byID[model.ID] = wire
		}
	}
	zedCatalogMu.Lock()
	if len(zedCatalogCache) >= zedCatalogCacheMax {
		// Cheap bounded eviction: drop the oldest-expiring entry. The catalog
		// is a pure optimization; losing one just costs a fresh fetch.
		var oldest string
		var oldestAt time.Time
		for k, v := range zedCatalogCache {
			if oldest == "" || v.expiresAt.Before(oldestAt) {
				oldest, oldestAt = k, v.expiresAt
			}
		}
		delete(zedCatalogCache, oldest)
	}
	zedCatalogCache[key] = zedCatalogEntry{byID: byID, expiresAt: now.Add(zedCatalogTTL)}
	zedCatalogMu.Unlock()
	return zedWireFromCatalog(byID, id, fallback)
}

func zedWireFromCatalog(byID map[string]string, id string, fallback ZedWireModel) ZedWireModel {
	if wire, ok := byID[id]; ok && wire != "" {
		return ZedWireModel{Model: id, Provider: wire}
	}
	return fallback
}

// zedStripModelPrefix removes a provider prefix a client may echo
// ("zed/claude-…", "zed:claude-…") so the wire model is the bare id.
func zedStripModelPrefix(model string) string {
	id := strings.TrimSpace(model)
	for _, prefix := range []string{"zed/", "zed:", "zed."} {
		if rest, ok := strings.CutPrefix(id, prefix); ok {
			return strings.TrimSpace(rest)
		}
	}
	return id
}
