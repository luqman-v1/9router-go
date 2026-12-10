package executor

import (
	"context"
	json "encoding/json/v2"
	"io"
	"net/http"
	"sync"
	"time"
)

// The Freebuff CLI resolves the agent it starts a run with from the model
// catalog upstream publishes at GET /api/v1/freebuff/models. The catalog row
// carries a "handle" — the agent id — for every model the CLI can serve.
//
// The proxy used to hardcode that mapping, which drifts: every upstream model
// addition or rename left the proxy pointing at an agent the CLI no longer
// uses, and a run started against a stale agent id is not a run the CLI would
// have produced. The catalog is fetched instead, and the hardcoded table is
// only the fallback for when the catalog is unreachable.

const freebuffCatalogPath = "/api/v1/freebuff/models"

// freebuffCatalogTimeout bounds the catalog fetch. The CLI uses 10s; the
// proxy's fallback table means a slow catalog must not delay a turn.
const freebuffCatalogTimeout = 10 * time.Second

// freebuffCatalog is the upstream model catalog.
type freebuffCatalog struct {
	Rows []freebuffCatalogRow `json:"rows"`
}

// freebuffCatalogRow is one model the catalog publishes.
type freebuffCatalogRow struct {
	Key    string `json:"key"`
	Handle string `json:"handle"`
}

// freebuffCatalogCache caches the catalog per token+model for the lifetime of
// a session, so one turn does not refetch it.
type freebuffCatalogCache struct {
	mu    sync.Mutex
	byKey map[string]*freebuffCatalogEntry
}

type freebuffCatalogEntry struct {
	catalog   *freebuffCatalog
	expiresAt time.Time
}

// freebuffCatalogTTL bounds how long a fetched catalog is trusted. The CLI
// refetches on its own refresh schedule; one hour matches its default cache.
const freebuffCatalogTTL = time.Hour

var freebuffCatalogs = &freebuffCatalogCache{byKey: map[string]*freebuffCatalogEntry{}}

// catalogFor returns the agent id the catalog publishes for a model.
//
// The lookup order is catalog first, hardcoded table second. The CLI always
// uses the catalog, so a model the catalog knows but the table does not still
// resolves here.
func (c *freebuffCatalogCache) catalogFor(ctx context.Context, client *http.Client, baseURL, token, model string) string {
	if agent := c.lookup(token, model); agent != "" {
		return agent
	}
	if catalog := c.fetch(ctx, client, baseURL, token, model); catalog != nil {
		if agent := agentIDFromCatalog(catalog, model); agent != "" {
			c.store(token, model, catalog)
			return agent
		}
	}
	return rootAgentIdForModel(model)
}

// lookup returns the cached agent id for a token+model, if the entry is still
// fresh.
func (c *freebuffCatalogCache) lookup(token, model string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.byKey[token+"::"+model]
	if !ok || time.Now().After(entry.expiresAt) {
		return ""
	}
	return agentIDFromCatalog(entry.catalog, model)
}

// store caches a fetched catalog for a token+model.
func (c *freebuffCatalogCache) store(token, model string, catalog *freebuffCatalog) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.byKey[token+"::"+model] = &freebuffCatalogEntry{
		catalog:   catalog,
		expiresAt: time.Now().Add(freebuffCatalogTTL),
	}
}

// agentIDFromCatalog finds the agent id the catalog publishes for a model.
func agentIDFromCatalog(catalog *freebuffCatalog, model string) string {
	if catalog == nil {
		return ""
	}
	for _, row := range catalog.Rows {
		if row.Key == model && row.Handle != "" {
			return row.Handle
		}
	}
	return ""
}

// fetch retrieves the model catalog. A failure is not an error: the caller
// falls back to the hardcoded mapping, which is what the proxy did before.
func (c *freebuffCatalogCache) fetch(ctx context.Context, client *http.Client, baseURL, token, model string) *freebuffCatalog {
	if client == nil {
		client = http.DefaultClient
	}
	reqCtx, cancel := context.WithTimeout(ctx, freebuffCatalogTimeout)
	defer cancel()

	reqURL := freebuffOrigin(baseURL) + freebuffCatalogPath
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set(freebuffCatalogProtocolHeader, freebuffCatalogProtocolValue)
	req.Header.Set(freebuffClientHeader, freebuffClientHeaderValue)
	req.Header.Set(freebuffClientVersionHeader, freebuffCLIVersion)
	applyFreebuffIdentityHeaders(req)

	resp, err := DoFreebuffHTTP(reqCtx, client, req)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil
	}

	var catalog freebuffCatalog
	if err := json.Unmarshal(bodyBytes, &catalog); err != nil {
		return nil
	}
	if len(catalog.Rows) == 0 {
		return nil
	}
	return &catalog
}

// freebuffAgentIDForModel resolves the agent id for a model, preferring the
// upstream catalog and falling back to the hardcoded table.
func freebuffAgentIDForModel(ctx context.Context, client *http.Client, baseURL, token, model string) string {
	return freebuffCatalogs.catalogFor(ctx, client, baseURL, token, model)
}
