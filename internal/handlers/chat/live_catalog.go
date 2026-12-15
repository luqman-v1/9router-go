package chat

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	json "encoding/json/v2"

	"golang.org/x/sync/singleflight"

	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

// Live model discovery for /v1/models, ported from the upstream
// LIVE_MODEL_RESOLVERS in src/app/api/v1/models/route.js.
//
// Upstream prefers a provider's live catalog over the static registry when a
// connection exists and no explicit enabledModels are configured, which is why
// `kiro` publishes `auto`/`minimax-m2.1` variants that are not in the registry
// and `grok-cli` publishes only the model its account may use.

const (
	liveCatalogTTL       = 5 * time.Minute
	liveCatalogNegTTL    = 60 * time.Second
	liveCatalogFastHTTP  = 10 * time.Second
	kiroCatalogHTTP      = 30 * time.Second
	kiroRuntimeSDKVer    = "1.0.0"
	kiroAgentOS          = "windows"
	kiroAgentOSVersion   = "10.0.26200"
	kiroNodeVersion      = "22.21.1"
	kiroIDEVersion       = "0.10.32"
	kiroDefaultRegion    = "us-east-1"
	kiroDefaultContext   = 200_000
	grokCLIBaseURL       = "https://cli-chat-proxy.grok.com/v1"
	grokCLIVersion       = providers.GrokCLIVersion
	grokCLIUserAgent     = providers.GrokCLIUserAgent
	grokCLIIdentifier    = providers.GrokCLIClientIdentifier
	grokCLIDefaultModel  = "grok-build"
	grokCLIDefaultCtxLen = 500_000
	grokCLIDefaultMaxOut = 64_000
)

// Endpoints are variables so tests can point the resolvers at a local server.
var (
	kiroCatalogBaseURL = "https://q.%s.amazonaws.com"
	grokCLICatalogURL  = grokCLIBaseURL + "/models"
)

// LiveCapabilities is the capability block a live resolver can publish
// alongside a model. Kiro does (upstream buildVariants emits
// {thinking, agentic} per synthetic variant); grok-cli does not.
type LiveCapabilities struct {
	Thinking bool `json:"thinking"`
	Agentic  bool `json:"agentic"`

	// A catalogue may also state the model's real windows and effort levels.
	// Carrying them here lets the listing publish the provider's own numbers,
	// so no client has to hard-code an override for a model the provider
	// already describes.
	Vision             bool     `json:"vision,omitempty"`
	ContextWindow      int      `json:"contextWindow,omitempty"`
	MaxOutput          int      `json:"maxOutput,omitempty"`
	ThinkingLevels     []string `json:"thinkingLevels,omitempty"`
	ThinkingDefault    string   `json:"thinkingDefault,omitempty"`
	ThinkingCanDisable bool     `json:"thinkingCanDisable,omitempty"`
}

// LiveModel is one entry of a provider's live catalog.
type LiveModel struct {
	ID            string
	Name          string
	ContextLength int
	MaxOutput     int
	Capabilities  *LiveCapabilities
	// CompletionChat is Mistral's capabilities.completion_chat flag. Nil means
	// the feed did not state one; false marks an embedding/OCR/speech model
	// that must not appear in the Vibe chat catalog.
	CompletionChat *bool
	// LimitsAuthoritative marks a catalogue whose ContextLength/MaxOutput are
	// the provider's own numbers for this exact model, not a best guess. They
	// then outrank the static substring table, which only knows model families
	// and would otherwise report a neighbouring model's window.
	LimitsAuthoritative bool
	// Formats is the lane contract the feed itself declared for this model
	// (OpenCode's api + recommended_api). Nil means the feed stated no lane,
	// so routing keeps the static tables.
	Formats *providers.ModelFormats
}

type liveCatalogEntry struct {
	expiresAt time.Time
	models    []LiveModel
}

var liveCatalogStore = struct {
	mu         sync.RWMutex
	entries    map[string]liveCatalogEntry
	refreshing map[string]bool
}{entries: make(map[string]liveCatalogEntry), refreshing: make(map[string]bool)}

// liveCatalogFlight collapses concurrent discoveries for the same credential
// into one upstream call. Without it, N clients hitting /v1/models while the
// cache is cold would each fan out to the provider API (kiro, grok-cli, custom
// node) before the first result populates the cache.
var liveCatalogFlight singleflight.Group

// pinnedEnabledModels reports whether the operator pinned a model list on the
// connection. Such a connection already publishes exactly that list, so a live
// catalog cannot add anything — and fetching it once per combo leaf is what made
// /v1/models take minutes at thousands of connections.
func pinnedEnabledModels(cd *shared.ConnectionData) bool {
	if cd == nil || cd.ProviderSpecificData == nil {
		return false
	}
	switch v := cd.ProviderSpecificData["enabledModels"].(type) {
	case []any:
		return len(v) > 0
	case []string:
		return len(v) > 0
	}
	return false
}

// PrewarmLiveCatalogs warms the live catalog cache for every active connection
// before the first client asks /v1/models. It is exported so the app startup
// hook can run it in the background: a cold cache on a slow upstream would
// otherwise put the full feed latency on that first request.
//
// The work is bounded by resolveLiveCatalog's own per-fetch timeout and the
// caller's context; errors are swallowed because a cold cache simply falls
// back to the static registry, and logging one per connection at boot would
// be noise on installs with many dead credentials.
func (h *ChatHandler) PrewarmLiveCatalogs(ctx context.Context) {
	if h == nil || h.Repo == nil || ctx == nil {
		return
	}
	conns, err := h.Repo.GetProviderConnections("", false)
	if err != nil {
		return
	}
	for _, conn := range conns {
		if conn == nil || conn.IsActive == 0 {
			continue
		}
		var connData shared.ConnectionData
		if conn.Data != "" {
			_ = json.Unmarshal([]byte(conn.Data), &connData)
		}
		h.resolveLiveCatalog(ctx, conn, &connData, conn.Provider)
	}
}

// resolveLiveCatalog returns the live catalog for a provider connection, or nil
// when the provider has no live resolver or discovery failed. Callers fall back
// to the static registry, exactly like upstream's `live?.models?.length` guard.
func (h *ChatHandler) resolveLiveCatalog(ctx context.Context, conn *models.ProviderConnection, connData *shared.ConnectionData, providerID string) []LiveModel {
	if conn == nil || connData == nil {
		return nil
	}
	if pinnedEnabledModels(connData) {
		return nil
	}
	accessToken := connData.AccessToken
	if accessToken == "" {
		accessToken = connData.APIKey
	}
	if accessToken == "" && providerID != "opencode" && providerID != "oc" {
		return nil
	}

	var fetch func(context.Context, string) []LiveModel
	switch {
	case providerID == "kiro":
		fetch = func(ctx context.Context, token string) []LiveModel {
			return h.fetchKiroLiveCatalog(ctx, conn, connData, token)
		}
	case providerID == "grok-cli":
		fetch = func(ctx context.Context, token string) []LiveModel {
			return h.fetchGrokCLILiveCatalog(ctx, conn, connData, token)
		}
	case providerID == "zed":
		fetch = func(ctx context.Context, token string) []LiveModel {
			return h.fetchZedLiveCatalog(ctx, conn, connData, token)
		}
	case providerID == "codex":
		// The Codex CLI's own model list: what this account may run, with
		// the windows and reasoning levels the backend states. It replaces
		// the static registry for the connection, so a model released after
		// the last gateway build appears without a new release (#2255).
		fetch = func(ctx context.Context, token string) []LiveModel {
			return h.fetchCodexLiveCatalog(ctx, conn, connData, token)
		}
	case providers.ResolveAlias(providerID) == commandcodeCatalogProvider:
		// The CLI feed, not the public /v1/models list: only it carries the
		// per-model `hidden` flag and the windows the provider enforces.
		fetch = func(ctx context.Context, token string) []LiveModel {
			return h.fetchCommandcodeLiveCatalog(ctx, conn, token)
		}
	case isCompatibleProviderID(providerID):
		// Upstream fetchCompatibleModelIds: custom nodes publish whatever their
		// own /models endpoint reports.
		fetch = func(ctx context.Context, _ string) []LiveModel {
			return h.fetchCompatibleNodeModels(ctx, conn, connData, providerID)
		}
	case providerID == "opencode" || providerID == "oc":
		fetch = func(ctx context.Context, _ string) []LiveModel {
			return h.fetchOpenCodeLiveCatalog(ctx, conn, connData)
		}
	case providerID == "minimax":
		// The direct API-key lane resolves its catalogue live from both
		// authenticated MiniMax feeds (upstream bf0ad380a). minimax-cn keeps
		// the static catalogue, mirroring upstream's resolver table.
		fetch = func(ctx context.Context, token string) []LiveModel {
			return h.fetchMiniMaxLiveCatalog(ctx, conn, connData, token)
		}
	case providerID == "anthropic":
		fetch = func(ctx context.Context, token string) []LiveModel {
			return h.fetchAnthropicLiveCatalog(ctx, conn, connData, token)
		}
	case providerID == "claude":
		// The Claude Code OAuth connection lists models with the OAuth
		// bearer and the oauth-2025-04-20 beta header, not the x-api-key
		// lane the "anthropic" case uses (upstream decolua/9router@43bc940e:
		// its separate `claude` entry). The token the caller resolved is
		// the OAuth access token first, so a newly released Claude model
		// appears without waiting for a release.
		fetch = func(ctx context.Context, token string) []LiveModel {
			return h.fetchClaudeLiveCatalog(ctx, conn, connData, token)
		}
	case providerID == "qoder" || providerID == "qoder-cn" || providerID == "qoder-team":
		// Qoder signs its model list per account (COSY), so there is no
		// anonymous /v1/models feed. Fetch the account's own list the same way
		// the dashboard does, then publish every key — including enable:false
		// ones that the IDE hides but /v1/chat/completions still routes.
		fetch = func(ctx context.Context, token string) []LiveModel {
			return h.fetchQoderLiveCatalog(ctx, conn, connData, token)
		}
	case providers.ModelsListURL(providerID) != "" || providerHasModelsFetcher(providerID):
		// Providers that publish an OpenAI-style models feed with per-model
		// limits (nous, openrouter, tokenharbor, opencode zen/go, …). The feed
		// is the provider's own declaration of each window, so it outranks the
		// static tables.
		fetch = func(ctx context.Context, token string) []LiveModel {
			return h.fetchModelsFeedLiveCatalog(ctx, conn, connData, providerID, token)
		}
	default:
		return nil
	}

	cacheKey := liveCatalogKey(providerID, conn, connData)
	if cached, ok := liveCatalogCached(cacheKey); ok {
		return cached
	}
	// A feed whose upstream takes several seconds must not put that latency on
	// every /v1/models request when its 5-minute cache expires. Serve the last
	// good catalog immediately and refresh once in the background; only a
	// cold cache blocks the caller.
	if stale, ok := liveCatalogStale(cacheKey); ok && liveCatalogStartRefresh(cacheKey) {
		go h.refreshLiveCatalog(context.WithoutCancel(ctx), cacheKey, providerID, fetch, accessToken, conn)
		return stale
	}

	// One upstream call per credential even when many requests race a cold
	// cache: the losers wait for the winner's result instead of each fanning
	// out to the provider API.
	result, err, _ := liveCatalogFlight.Do(cacheKey, func() (any, error) {
		if cached, ok := liveCatalogCached(cacheKey); ok {
			return cached, nil
		}
		// The flight is shared across callers, so the work inside it must not
		// inherit the leader's cancellation: one client disconnecting would
		// otherwise cancel the fetch for every waiter, and an empty result
		// caches nothing, so the next dashboard poll repeats the whole call.
		// Detaching leaves each fetch's own liveCatalogFastHTTP timeout as the
		// only bound on the request.
		flightCtx := context.WithoutCancel(ctx)
		discovered := fetch(flightCtx, accessToken)
		if len(discovered) == 0 && liveCatalogRefreshToken(conn) != "" {
			// Upstream refreshes the credential on 401/403 and retries once.
			if refreshed, _, rErr := h.forceRefreshOAuthToken(conn.ID); rErr == nil && refreshed != "" {
				discovered = fetch(flightCtx, refreshed)
			} else if rErr != nil {
				log.Warn("models", "live catalog token refresh failed", "provider", providerID, "conn", conn.ID, "error", rErr)
			}
		}
		if len(discovered) == 0 {
			// Negative cache: a provider whose catalog endpoint times out used to be
			// re-fetched by every combo leaf (liveCapabilityLeaf) because nothing was
			// stored for a failure. At thousands of connections that turned
			// /v1/models into minutes of sequential 10s timeouts.
			liveCatalogStoreNegative(cacheKey)
			return nil, nil
		}
		liveCatalogStoreModels(cacheKey, discovered)
		publishLiveModelFormats(providerID, discovered)
		publishLiveTokenLimits(providerID, discovered)
		return discovered, nil
	})
	if err != nil || result == nil {
		return nil
	}
	discovered, _ := result.([]LiveModel)
	return discovered
}

func liveCatalogKey(providerID string, conn *models.ProviderConnection, connData *shared.ConnectionData) string {
	seed := providerID
	if psd := connData.ProviderSpecificData; psd != nil {
		if s, _ := psd["profileArn"].(string); s != "" {
			seed += "|" + s
		} else if s, _ := psd["clientId"].(string); s != "" {
			seed += "|" + s
		}
	}
	if seed == providerID {
		seed += "|" + conn.ID + "|" + liveCatalogRefreshToken(conn) + "|" + connData.AccessToken + "|" + connData.APIKey
	}
	return seed
}

// liveCatalogRefreshToken reads the OAuth refresh token straight from the
// connection blob — ConnectionData only carries the access token.
func liveCatalogRefreshToken(conn *models.ProviderConnection) string {
	if conn == nil || conn.Data == "" {
		return ""
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(conn.Data), &raw); err != nil {
		return ""
	}
	value, _ := raw["refreshToken"].(string)
	return value
}

func liveCatalogCached(key string) ([]LiveModel, bool) {
	liveCatalogStore.mu.RLock()
	defer liveCatalogStore.mu.RUnlock()
	entry, ok := liveCatalogStore.entries[key]
	if !ok || time.Now().After(entry.expiresAt) {
		return nil, false
	}
	return entry.models, true
}

func liveCatalogStoreModels(key string, discovered []LiveModel) {
	liveCatalogStore.mu.Lock()
	defer liveCatalogStore.mu.Unlock()
	liveCatalogStore.entries[key] = liveCatalogEntry{expiresAt: time.Now().Add(liveCatalogTTL), models: discovered}
}

func liveCatalogStoreNegative(key string) {
	liveCatalogStore.mu.Lock()
	defer liveCatalogStore.mu.Unlock()
	liveCatalogStore.entries[key] = liveCatalogEntry{expiresAt: time.Now().Add(liveCatalogNegTTL)}
}

// liveCatalogStale returns the last good catalog whose TTL has passed. Unlike
// liveCatalogCached it ignores the negative cache, so a failed refresh never
// replaces a catalog we already served.
func liveCatalogStale(key string) ([]LiveModel, bool) {
	liveCatalogStore.mu.RLock()
	defer liveCatalogStore.mu.RUnlock()
	entry, ok := liveCatalogStore.entries[key]
	if !ok || len(entry.models) == 0 || time.Now().Before(entry.expiresAt) {
		return nil, false
	}
	return entry.models, true
}

// liveCatalogStartRefresh claims a single background refresh per cache key.
// It returns false when another refresh is already in flight.
func liveCatalogStartRefresh(key string) bool {
	liveCatalogStore.mu.Lock()
	defer liveCatalogStore.mu.Unlock()
	if liveCatalogStore.refreshing[key] {
		return false
	}
	liveCatalogStore.refreshing[key] = true
	return true
}

func (h *ChatHandler) refreshLiveCatalog(ctx context.Context, key, providerID string, fetch func(context.Context, string) []LiveModel, token string, conn *models.ProviderConnection) {
	defer func() {
		liveCatalogStore.mu.Lock()
		delete(liveCatalogStore.refreshing, key)
		liveCatalogStore.mu.Unlock()
	}()
	discovered := fetch(ctx, token)
	if len(discovered) == 0 && liveCatalogRefreshToken(conn) != "" {
		if refreshed, _, err := h.forceRefreshOAuthToken(conn.ID); err == nil && refreshed != "" {
			discovered = fetch(ctx, refreshed)
		}
	}
	if len(discovered) > 0 {
		liveCatalogStoreModels(key, discovered)
		publishLiveModelFormats(providerID, discovered)
	}
}

// publishLiveModelFormats registers every lane contract a feed declared for
// this provider. Feeds are per-credential, but the lane declaration is a
// property of the model on that provider, so one successful catalog refresh
// is enough to route later requests for other connections too.
func publishLiveModelFormats(providerID string, models []LiveModel) {
	declared := make(map[string]providers.ModelFormats)
	for _, model := range models {
		if model.Formats == nil {
			continue
		}
		declared[model.ID] = *model.Formats
	}
	if len(declared) == 0 {
		return
	}
	providers.SetDynamicModelFormats(providerID, declared)
}

// publishLiveTokenLimits routes a live catalogue's own windows into the
// capability chain.
//
// A feed marks the entries whose ContextLength/MaxOutput are the provider's
// own figures for that exact model (LimitsAuthoritative); a resolver's best
// guess is not published, so a static table keeps answering it. Publishing
// replaces the provider's previous live entry, which is what makes the pin
// self-heal: a model the feed stops listing loses its entry on the next pass,
// and the static chain answers again — the OmniRoute reconciler's
// "drop a stale auto pin" half, without a stored override to remove.
//
// The operator's own declarations still win: GetCapabilitiesDetailForModel
// writes a custom row's limits at step 1 and stamps a manual
// ModelCapsOverride last, and both sit ahead of this table.
//
// shortcut: a fetch that returns nothing is recorded as a failure (the negative
// cache) rather than as discovery reporting no window, so a feed that
// legitimately empties keeps its previous pin until it lists something again.
// A genuine failure keeping the last good number is the right trade; upgrade
// only if a provider starts serving an empty catalog as a real state.
func publishLiveTokenLimits(providerID string, discovered []LiveModel) {
	limits := make(map[string][2]int, len(discovered))
	for _, model := range discovered {
		if !model.LimitsAuthoritative {
			continue
		}
		if model.ContextLength <= 0 && model.MaxOutput <= 0 {
			continue
		}
		limits[model.ID] = [2]int{model.ContextLength, model.MaxOutput}
	}
	providers.RegisterLiveProviderTokenLimits(providerID, limits)
}

// declaredModelFormats reads a feed entry's lane declaration. OpenCode states
// `api` (a map keyed by lane name) plus `recommended_api`; the general models
// feed carries the same two keys. Only the three conversation lanes this
// gateway routes translate: chat-completions, responses, and messages. A
// declared single lane wins the target; a multi-lane model keeps the
// recommended one as target and every translated lane as supported.
func declaredModelFormats(entry map[string]any) *providers.ModelFormats {
	lanes := map[string]string{}
	if api, ok := entry["api"].(map[string]any); ok {
		for name := range api {
			if lane, ok := laneFormat(name); ok {
				lanes[lane] = name
			}
		}
	}
	if recommended, ok := entry["recommended_api"].(string); ok {
		if lane, ok1 := laneFormat(recommended); ok1 {
			lanes[lane] = recommended
		}
	}
	if len(lanes) == 0 {
		return nil
	}
	supported := make([]string, 0, len(lanes))
	for lane := range lanes {
		supported = append(supported, lane)
	}
	slices.Sort(supported)
	target := supported[0]
	if recommended, ok := entry["recommended_api"].(string); ok {
		if lane, ok1 := laneFormat(recommended); ok1 {
			target = lane
		}
	}
	return &providers.ModelFormats{TargetFormat: target, SupportedFormats: supported}
}

func laneFormat(name string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "chat-completions", "chat_completions", "openai":
		return providers.FormatOpenAI, true
	case "responses", "openai-responses":
		return providers.FormatOpenAIResponses, true
	case "messages":
		return providers.FormatClaude, true
	}
	return "", false
}

// InvalidateLiveCatalog purges cached live catalog entries for a provider.
// If providerID is empty, it purges all cached entries.
func InvalidateLiveCatalog(providerID string) {
	liveCatalogStore.mu.Lock()
	defer liveCatalogStore.mu.Unlock()
	if providerID == "" {
		liveCatalogStore.entries = make(map[string]liveCatalogEntry)
		liveCatalogStore.refreshing = make(map[string]bool)
		return
	}
	prefix := providerID + "|"
	for k := range liveCatalogStore.entries {
		if k == providerID || strings.HasPrefix(k, prefix) {
			delete(liveCatalogStore.entries, k)
			delete(liveCatalogStore.refreshing, k)
		}
	}
}
