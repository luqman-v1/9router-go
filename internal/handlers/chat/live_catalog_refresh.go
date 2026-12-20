package chat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
	"time"

	json "encoding/json/v2"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

// Live catalog refresh — the only paths that ever fetch a provider's live
// catalog. /v1/models itself never fetches: resolveLiveCatalog answers from
// the in-memory cache or the persisted KV copy, so a slow or dead provider
// cannot stall model discovery (previously a kiro connection behind a slow
// upstream held every /v1/models request for its full 30s timeout).
//
// Fetch happens in exactly two places:
//   - POST /api/models/live-catalog/refresh (dashboard "Sync Models" button)
//   - StartBackgroundLiveCatalogRefresh, once per day
//
// A successful fetch is persisted to the kv scope liveCatalogs keyed by
// connection id, so the list is warm even after a restart. When nothing has
// been fetched yet the model list falls back to the static registry — a
// client still gets a usable catalog, never a fetch wait.

const (
	liveCatalogKVScope      = "liveCatalogs"
	liveCatalogRefreshEvery = 24 * time.Hour
)

// persistedLiveCatalog is the KV record written by a successful refresh.
type persistedLiveCatalog struct {
	SyncedAt string `json:"syncedAt"`
	// Provider records which provider the discovery ran for, so an edited
	// connection cannot serve the previous provider's model list.
	Provider string `json:"provider,omitempty"`
	// CredentialFingerprint covers the credential/endpoint the discovery ran
	// with: editing the API key, access/refresh token or baseUrl must not
	// serve the previous credential's catalog until the next refresh.
	CredentialFingerprint string      `json:"credentialFingerprint,omitempty"`
	Models                []LiveModel `json:"models"`
}

// liveCatalogCredentialFingerprint hashes everything that can change the
// upstream the discovery talks to or the identity it presents.
func liveCatalogCredentialFingerprint(conn *models.ProviderConnection, connData *shared.ConnectionData) string {
	seed := conn.ID + "|" + connData.BaseURL + "|" + connData.AccessToken + "|" + connData.APIKey + "|" + liveCatalogRefreshToken(conn)
	sum := sha256.Sum256([]byte(seed))
	return hex.EncodeToString(sum[:8])
}

// hasLiveCatalogResolver reports whether a provider's connection would be
// fetched by a refresh (the same set resolveLiveCatalog used to fetch).
func hasLiveCatalogResolver(providerID string) bool {
	if providerID == "kiro" || providerID == "grok-cli" || providers.ResolveAlias(providerID) == commandcodeCatalogProvider ||
		providerID == "anthropic" || providerID == "claude" || providerID == "zed" ||
		providerID == "codex" || providerID == "minimax" || providerID == "opencode" || providerID == "oc" ||
		providerID == "qoder" || providerID == "qoder-cn" || providerID == "qoder-team" ||
		isCompatibleProviderID(providerID) {
		return true
	}
	return providers.ModelsListURL(providerID) != "" || providerHasModelsFetcher(providerID)
}

// RefreshLiveCatalogs fetches the live catalog for every active connection of
// the given provider ("" = every provider that has a resolver), persists each
// result to KV, and refreshes the in-memory cache. It returns the counts the
// dashboard endpoint reports.
func (h *ChatHandler) RefreshLiveCatalogs(ctx context.Context, providerFilter string) (refreshed, failed, skipped int, lastErr error) {
	if h.Repo == nil {
		return 0, 0, 0, nil
	}
	providerFilter = strings.TrimSpace(providerFilter)
	conns, err := h.Repo.GetProviderConnections(providerFilter, true)
	if err != nil {
		return 0, 0, 0, err
	}
	// Bound the sweep: one dead or slow provider must not stretch the whole
	// pass (or block the dashboard endpoint) behind every later connection.
	// Four workers cover the fleet without stampeding any single upstream.
	refreshable := make([]*models.ProviderConnection, 0, len(conns))
	for _, conn := range conns {
		if conn == nil || conn.Provider == "" || conn.IsActive == 0 {
			continue
		}
		if !hasLiveCatalogResolver(conn.Provider) {
			skipped++
			continue
		}
		// Pinned connections never reach the provider (upstream #782): their
		// published list is exactly what the operator chose, so a live
		// catalog adds nothing and the sweep must not call their upstream.
		var pinData shared.ConnectionData
		if conn.Data != "" {
			_ = json.Unmarshal([]byte(conn.Data), &pinData)
		}
		if pinnedEnabledModels(&pinData) {
			skipped++
			continue
		}
		refreshable = append(refreshable, conn)
	}
	const refreshWorkers = 4
	work := make(chan *models.ProviderConnection)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < refreshWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for conn := range work {
				var connData shared.ConnectionData
				if conn.Data != "" {
					_ = json.Unmarshal([]byte(conn.Data), &connData)
				}
				discovered := h.fetchAndStoreLiveCatalog(ctx, conn, &connData, conn.Provider)
				mu.Lock()
				if len(discovered) == 0 {
					// A per-connection failure must not trip the sweep-level
					// lastErr: the dashboard endpoint reports partial success
					// (200 with counts) and only answers 502 when nothing
					// refreshed. DB errors and cancellation keep lastErr.
					failed++
					log.Warn("live-catalog", "refresh failed", "provider", conn.Provider, "conn", conn.ID)
				} else {
					refreshed++
					log.Info("live-catalog", "catalog refreshed", "provider", conn.Provider, "conn", conn.ID, "models", len(discovered))
				}
				mu.Unlock()
			}
		}()
	}
	for _, conn := range refreshable {
		select {
		case work <- conn:
		case <-ctx.Done():
			// The caller gave up (dashboard request cancelled); stop feeding
			// and let the in-flight workers drain.
			close(work)
			wg.Wait()
			return refreshed, failed, skipped, ctx.Err()
		}
	}
	close(work)
	wg.Wait()
	return refreshed, failed, skipped, lastErr
}

// fetchAndStoreLiveCatalog performs one discovery attempt for a connection,
// including the upstream retry-on-401 token refresh, and stores the result in
// the memory cache and the KV persistence layer. Returns nil when discovery
// produced nothing.
func (h *ChatHandler) fetchAndStoreLiveCatalog(ctx context.Context, conn *models.ProviderConnection, connData *shared.ConnectionData, providerID string) []LiveModel {
	if conn == nil || connData == nil {
		return nil
	}
	accessToken := connData.AccessToken
	if accessToken == "" {
		accessToken = connData.APIKey
	}
	if accessToken == "" {
		// Keyless opencode/oc connections are NoAuth upstream; resolveLiveCatalog
		// allows them on the read path, so the refresh path must too.
		alias := providers.ResolveAlias(providerID)
		if alias != "opencode" && alias != "oc" {
			return nil
		}
	}

	fetch := h.liveCatalogFetcher(conn, connData, providerID)
	if fetch == nil {
		return nil
	}

	// The refresh serves every caller of this connection, so the fetch
	// must not inherit one dashboard request's cancellation (#364):
	// detaching leaves each fetch's own HTTP timeout as the only bound.
	flightCtx := context.WithoutCancel(ctx)
	discovered := fetch(flightCtx, accessToken)
	if len(discovered) == 0 && liveCatalogRefreshToken(conn) != "" && consumeAuthFailure(conn.ID) {
		// Upstream refreshes the credential on 401/403 and retries once;
		// fetchers flag the rejection, so empty results from an outage
		// (5xx, timeout, parse failure) do not spin the refresh token.
		if refreshed, _, rErr := h.forceRefreshOAuthToken(conn.ID); rErr == nil && refreshed != "" {
			discovered = fetch(flightCtx, refreshed)
		} else {
			log.Warn("live-catalog", "token refresh failed", "provider", providerID, "conn", conn.ID, "error", rErr)
		}
	}
	if len(discovered) == 0 {
		return nil
	}

	cacheKey := liveCatalogKey(providerID, conn, connData)
	liveCatalogStoreModels(cacheKey, discovered)
	// Upstream publishes formats/token limits from live discovery at store
	// time; keep that under the cache-only divergence too.
	publishLiveModelFormats(providerID, discovered)
	publishLiveTokenLimits(providerID, discovered)
	h.persistLiveCatalog(providerID, conn.ID, conn, connData, discovered)
	return discovered
}

// liveCatalogAuthFailure records, per connection, that the latest fetch saw
// 401/403 — the only statuses the credential retry may react to. Fetchers set
// it at their non-200 site; fetchAndStoreLiveCatalog reads and clears it around
// each attempt, so an outage with a refresh token present no longer calls
// forceRefreshOAuthToken once per connection per sweep.
var liveCatalogAuthFailures sync.Map // conn id -> struct{}

// noteLiveCatalogAuthFailure records an authentication rejection for connID.
func noteAuthFailure(connID string, status int) {
	if status == 401 || status == 403 {
		liveCatalogAuthFailures.Store(connID, struct{}{})
	}
}

// consumeAuthFailure reports whether the connection's latest fetch was
// rejected as unauthenticated, clearing the flag either way.
func consumeAuthFailure(connID string) bool {
	_, ok := liveCatalogAuthFailures.LoadAndDelete(connID)
	return ok
}

// RefreshedCatalogModelIDs returns the ids of the connection's refreshed live
// catalog — the in-memory copy written by RefreshLiveCatalogs, or the
// persisted KV record — without contacting the upstream. The dashboard Sync
// reconcile reuses this instead of fetching every connection a second time.
func (h *ChatHandler) RefreshedCatalogModelIDs(conn *models.ProviderConnection) []string {
	if conn == nil || conn.Provider == "" {
		return nil
	}
	connData := &shared.ConnectionData{}
	if conn.Data != "" {
		_ = json.Unmarshal([]byte(conn.Data), connData)
	}
	if pinnedEnabledModels(connData) {
		return nil
	}
	cacheKey := liveCatalogKey(conn.Provider, conn, connData)
	if cached, ok := liveCatalogCached(cacheKey); ok {
		return liveModelIDs(cached)
	}
	persisted := h.loadPersistedLiveCatalog(conn.Provider, conn.ID, conn, connData)
	ids := make([]string, 0, len(persisted))
	for _, m := range persisted {
		ids = append(ids, m.ID)
	}
	return ids
}

func liveModelIDs(models []LiveModel) []string {
	ids := make([]string, 0, len(models))
	for _, m := range models {
		ids = append(ids, m.ID)
	}
	return ids
}

// liveCatalogFetcher returns the discovery function for a provider connection,
// or nil when the provider has no live resolver.
func (h *ChatHandler) liveCatalogFetcher(conn *models.ProviderConnection, connData *shared.ConnectionData, providerID string) func(context.Context, string) []LiveModel {
	switch {
	case providerID == "kiro":
		return func(ctx context.Context, token string) []LiveModel {
			return h.fetchKiroLiveCatalog(ctx, conn, connData, token)
		}
	case providerID == "grok-cli":
		return func(ctx context.Context, token string) []LiveModel {
			return h.fetchGrokCLILiveCatalog(ctx, conn, connData, token)
		}
	case providers.ResolveAlias(providerID) == commandcodeCatalogProvider:
		return func(ctx context.Context, token string) []LiveModel {
			return h.fetchCommandcodeLiveCatalog(ctx, conn, token)
		}
	case isCompatibleProviderID(providerID):
		// Upstream fetchCompatibleModelIds: custom nodes publish whatever
		// their own /models endpoint reports.
		return func(ctx context.Context, _ string) []LiveModel {
			return h.fetchCompatibleNodeModels(ctx, conn, connData, providerID)
		}
	case providerID == "anthropic":
		return func(ctx context.Context, token string) []LiveModel {
			return h.fetchAnthropicLiveCatalog(ctx, conn, connData, token)
		}
	case providerID == "claude":
		// The Claude Code OAuth connection lists models with the OAuth bearer
		// and the oauth-2025-04-20 beta header (upstream decolua/9router@43bc940e).
		return func(ctx context.Context, token string) []LiveModel {
			return h.fetchClaudeLiveCatalog(ctx, conn, connData, token)
		}
	case providerID == "zed":
		return func(ctx context.Context, token string) []LiveModel {
			return h.fetchZedLiveCatalog(ctx, conn, connData, token)
		}
	case providerID == "codex":
		// The Codex CLI's own model list: what this account may run, with the
		// windows and reasoning levels the backend states (#2255).
		return func(ctx context.Context, token string) []LiveModel {
			return h.fetchCodexLiveCatalog(ctx, conn, connData, token)
		}
	case providerID == "minimax":
		// The direct API-key lane resolves its catalogue live from both
		// authenticated MiniMax feeds (upstream bf0ad380a). minimax-cn keeps
		// the static catalogue, mirroring upstream's resolver table.
		return func(ctx context.Context, token string) []LiveModel {
			return h.fetchMiniMaxLiveCatalog(ctx, conn, connData, token)
		}
	case providerID == "opencode" || providerID == "oc":
		return func(ctx context.Context, _ string) []LiveModel {
			return h.fetchOpenCodeLiveCatalog(ctx, conn, connData)
		}
	case providerID == "qoder" || providerID == "qoder-cn" || providerID == "qoder-team":
		// Qoder signs its model list per account (COSY), so there is no
		// anonymous /v1/models feed. qoder-team shares the account-keyed
		// fetch (upstream resolver parity).
		return func(ctx context.Context, token string) []LiveModel {
			return h.fetchQoderLiveCatalog(ctx, conn, connData, token)
		}
	case providers.ModelsListURL(providerID) != "" || providerHasModelsFetcher(providerID):
		// Providers that publish an OpenAI-style models feed with per-model
		// limits (nous, openrouter, tokenharbor, opencode zen/go, mistral, …).
		return func(ctx context.Context, token string) []LiveModel {
			return h.fetchModelsFeedLiveCatalog(ctx, conn, connData, providerID, token)
		}
	default:
		return nil
	}
}

// persistLiveCatalog writes the discovered list to the kv scope so a restart
// does not lose it. Failures are logged, not fatal: the in-memory cache still
// serves until the next refresh.
func (h *ChatHandler) persistLiveCatalog(providerID, connID string, conn *models.ProviderConnection, connData *shared.ConnectionData, discovered []LiveModel) {
	if h.Repo == nil || connID == "" {
		return
	}
	record := persistedLiveCatalog{
		SyncedAt:              time.Now().UTC().Format(time.RFC3339),
		Provider:              providerID,
		CredentialFingerprint: liveCatalogCredentialFingerprint(conn, connData),
		Models:                discovered,
	}
	b, err := json.Marshal(record)
	if err != nil {
		log.Warn("live-catalog", "persist marshal failed", "conn", connID, "error", err)
		return
	}
	if err := h.Repo.SetKV(liveCatalogKVScope, connID, string(b)); err != nil {
		log.Warn("live-catalog", "persist failed", "conn", connID, "error", err)
	}
	liveCatalogKVSnapshotReset()
}

// loadPersistedLiveCatalog reads the KV record for a connection. Returns nil
// when nothing has ever been refreshed for it, or when the record was written
// for a different provider — a connection whose provider was edited must not
// serve the previous provider's models until the next refresh.
// liveCatalogKVSnapshot caches the last full scope read. Each cache miss on
// the request path otherwise pays a full-scope SELECT — N connections listing
// models on a cold boot issue N identical queries. Mutators (persist, KV
// invalidate) reset it, so a dashboard write is never served stale.
var liveCatalogKVSnap struct {
	mu    sync.Mutex
	valid bool
	kv    map[string]string
}

func liveCatalogKVSnapshot(repo *db.Repo) (map[string]string, bool) {
	liveCatalogKVSnap.mu.Lock()
	defer liveCatalogKVSnap.mu.Unlock()
	if liveCatalogKVSnap.valid {
		return liveCatalogKVSnap.kv, true
	}
	kv, err := repo.GetKVScope(liveCatalogKVScope)
	if err != nil {
		return nil, false
	}
	liveCatalogKVSnap.kv = kv
	liveCatalogKVSnap.valid = true
	return kv, true
}

func liveCatalogKVSnapshotReset() {
	liveCatalogKVSnap.mu.Lock()
	liveCatalogKVSnap.valid = false
	liveCatalogKVSnap.mu.Unlock()
}

func (h *ChatHandler) loadPersistedLiveCatalog(providerID, connID string, conn *models.ProviderConnection, connData *shared.ConnectionData) []LiveModel {
	if h.Repo == nil || connID == "" {
		return nil
	}
	kv, ok := liveCatalogKVSnapshot(h.Repo)
	if !ok {
		return nil
	}
	raw := kv[connID]
	if raw == "" {
		return nil
	}
	var record persistedLiveCatalog
	if json.Unmarshal([]byte(raw), &record) != nil {
		return nil
	}
	// Compare canonical ids so alias spellings (commandcode/cmc) resolve the
	// same record, while a genuinely edited connection does not.
	if record.Provider != "" && providers.ResolveAlias(record.Provider) != providers.ResolveAlias(providerID) {
		return nil
	}
	if record.CredentialFingerprint != "" && conn != nil && connData != nil &&
		record.CredentialFingerprint != liveCatalogCredentialFingerprint(conn, connData) {
		return nil
	}
	return record.Models
}

// StartBackgroundLiveCatalogRefresh refreshes every connection's live catalog
// once at boot (after a short grace period) and then once per day. It never
// touches the request path: a slow provider only slows this loop.
func StartBackgroundLiveCatalogRefresh(ctx context.Context, repo *db.Repo) {
	if repo == nil {
		return
	}
	h := NewChatHandler(repo)
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(60 * time.Second):
		}
		if refreshed, failed, _, _ := h.RefreshLiveCatalogs(ctx, ""); refreshed+failed > 0 {
			log.Info("live-catalog", "background refresh done", "refreshed", refreshed, "failed", failed)
		}

		ticker := time.NewTicker(liveCatalogRefreshEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if refreshed, failed, _, _ := h.RefreshLiveCatalogs(ctx, ""); refreshed+failed > 0 {
					log.Info("live-catalog", "background refresh done", "refreshed", refreshed, "failed", failed)
				}
			}
		}
	}()
}

// errLiveCatalogUnavailable marks a connection whose discovery produced
// nothing; the refresh endpoint reports the last such error.
var errLiveCatalogUnavailable = &liveCatalogError{"live catalog unavailable"}

type liveCatalogError struct{ msg string }

func (e *liveCatalogError) Error() string { return e.msg }
