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

const freebuffCatalogTimeout = 10 * time.Second

// freebuffCatalog is the upstream model catalog.
type freebuffCatalog struct {
	Rows []freebuffCatalogRow `json:"rows"`
}

type freebuffCatalogRow struct {
	Key    string `json:"key"`
	Handle string `json:"handle"`
}

type freebuffCatalogCache struct {
	mu    sync.Mutex
	byKey map[string]*freebuffCatalogEntry
}

type freebuffCatalogEntry struct {
	catalog   *freebuffCatalog
	expiresAt time.Time
}

const freebuffCatalogTTL = time.Hour

var freebuffCatalogs = &freebuffCatalogCache{byKey: map[string]*freebuffCatalogEntry{}}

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

func (c *freebuffCatalogCache) lookup(token, model string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.byKey[token+"::"+model]
	if !ok || time.Now().After(entry.expiresAt) {
		return ""
	}
	return agentIDFromCatalog(entry.catalog, model)
}

func (c *freebuffCatalogCache) store(token, model string, catalog *freebuffCatalog) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.byKey[token+"::"+model] = &freebuffCatalogEntry{
		catalog:   catalog,
		expiresAt: time.Now().Add(freebuffCatalogTTL),
	}
}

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
