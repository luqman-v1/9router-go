package chat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	json "encoding/json/v2"

	"github.com/google/uuid"
	"golang.org/x/sync/singleflight"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy/executor"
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
		go h.refreshLiveCatalog(context.WithoutCancel(ctx), cacheKey, fetch, accessToken, conn)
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

func (h *ChatHandler) refreshLiveCatalog(ctx context.Context, key string, fetch func(context.Context, string) []LiveModel, token string, conn *models.ProviderConnection) {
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
	}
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

// ---- Kiro (AWS CodeWhisperer ListAvailableModels) ----

// kiroFingerprintHeaders mirrors upstream buildKiroFingerprintHeaders: the
// upstream rejects requests whose User-Agent does not look like Kiro IDE.
func kiroFingerprintHeaders(seed, accessToken string) map[string]string {
	sum := sha256.Sum256([]byte(seed))
	machineID := hex.EncodeToString(sum[:])
	userAgent := fmt.Sprintf(
		"aws-sdk-js/%s ua/2.1 os/%s#%s lang/js md/nodejs#%s api/codewhispererruntime#%s m/N,E KiroIDE-%s-%s",
		kiroRuntimeSDKVer, kiroAgentOS, kiroAgentOSVersion, kiroNodeVersion, kiroRuntimeSDKVer, kiroIDEVersion, machineID,
	)
	return map[string]string{
		"User-Agent":                  userAgent,
		"x-amz-user-agent":            fmt.Sprintf("aws-sdk-js/%s KiroIDE-%s-%s", kiroRuntimeSDKVer, kiroIDEVersion, machineID),
		"x-amzn-kiro-agent-mode":      "vibe",
		"x-amzn-codewhisperer-optout": "true",
		"amz-sdk-request":             "attempt=1; max=1",
		"amz-sdk-invocation-id":       uuid.NewString(),
		"Accept":                      "application/json",
		"Authorization":               "Bearer " + accessToken,
	}
}

// kiroRegion returns the region the q.* host is queried in. The ARN's region
// is only used when the host actually serves it; anything else falls back to
// us-east-1, because splicing an unserved region into the hostname makes the
// catalog request NXDOMAIN.
func kiroRegion(profileArn string) string {
	parts := strings.Split(profileArn, ":")
	if len(parts) >= 4 && parts[3] != "" {
		return providers.KiroCatalogRegion(parts[3])
	}
	return kiroDefaultRegion
}

type kiroRawModel struct {
	ModelID        string  `json:"modelId"`
	ModelName      string  `json:"modelName"`
	RateMultiplier float64 `json:"rateMultiplier"`
	Description    string  `json:"description"`
	TokenLimits    struct {
		MaxInputTokens int `json:"maxInputTokens"`
	} `json:"tokenLimits"`
}

func (h *ChatHandler) fetchKiroLiveCatalog(ctx context.Context, conn *models.ProviderConnection, connData *shared.ConnectionData, accessToken string) []LiveModel {
	profileArn, _ := connData.ProviderSpecificData["profileArn"].(string)
	seed, _ := connData.ProviderSpecificData["clientId"].(string)
	if seed == "" {
		seed = liveCatalogRefreshToken(conn)
	}
	if seed == "" {
		seed = profileArn
	}
	if seed == "" {
		seed = accessToken
	}
	if seed == "" {
		seed = "kiro-anonymous"
	}

	query := url.Values{"origin": []string{"AI_EDITOR"}}
	if profileArn != "" {
		query.Set("profileArn", profileArn)
	}
	endpoint := fmt.Sprintf(kiroCatalogBaseURL, kiroRegion(profileArn)) + "/ListAvailableModels?" + query.Encode()

	reqCtx, cancel := context.WithTimeout(ctx, kiroCatalogHTTP)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		log.Warn("models", "kiro catalog request failed", "conn", conn.ID, "error", err)
		return nil
	}
	for key, value := range kiroFingerprintHeaders(seed, accessToken) {
		req.Header.Set(key, value)
	}

	resp, err := h.Client.Do(req)
	if err != nil {
		log.Warn("models", "kiro catalog fetch failed", "conn", conn.ID, "error", err)
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Warn("models", "kiro catalog rejected", "conn", conn.ID, "status", resp.StatusCode)
		return nil
	}

	var payload struct {
		Models []kiroRawModel `json:"models"`
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil || json.Unmarshal(body, &payload) != nil {
		log.Warn("models", "kiro catalog parse failed", "conn", conn.ID, "error", err)
		return nil
	}

	var out []LiveModel
	for _, raw := range payload.Models {
		upstreamID := raw.ModelID
		if upstreamID == "" {
			continue
		}
		display := kiroDisplayName(raw.ModelName, upstreamID, raw.RateMultiplier)
		ctxLen := raw.TokenLimits.MaxInputTokens
		if ctxLen <= 0 {
			ctxLen = kiroDefaultContext
		}
		out = append(out, expandKiroVariants(upstreamID, display, ctxLen)...)
	}
	return out
}

func kiroDisplayName(modelName, modelID string, rateMultiplier float64) string {
	base := strings.TrimSpace(modelName)
	if base == "" {
		base = strings.TrimSpace(modelID)
	}
	if base == "" {
		base = "Kiro"
	}
	if rateMultiplier <= 0 || rateMultiplier == 1 {
		return "Kiro " + base
	}
	return fmt.Sprintf("Kiro %s (%.1fx credit)", base, rateMultiplier)
}

// expandKiroVariants builds the synthetic variant set upstream exposes: the
// base model, -thinking, and (except for `auto`) -agentic / -thinking-agentic.
// The suffixes do not exist upstream; the Kiro translator strips them.
func expandKiroVariants(upstreamID, display string, ctxLen int) []LiveModel {
	base := strings.TrimSuffix(upstreamID, "-agentic")
	base = strings.TrimSuffix(base, "-thinking")
	variants := []LiveModel{
		{ID: base, Name: display, ContextLength: ctxLen, Capabilities: &LiveCapabilities{}},
		{ID: base + "-thinking", Name: display + " (Thinking)", ContextLength: ctxLen, Capabilities: &LiveCapabilities{Thinking: true}},
	}
	if base != "auto" {
		variants = append(variants,
			LiveModel{ID: base + "-agentic", Name: display + " (Agentic)", ContextLength: ctxLen, Capabilities: &LiveCapabilities{Agentic: true}},
			LiveModel{ID: base + "-thinking-agentic", Name: display + " (Thinking + Agentic)", ContextLength: ctxLen, Capabilities: &LiveCapabilities{Thinking: true, Agentic: true}},
		)
	}
	return variants
}

// ---- Grok CLI ----

func grokCLIHeaders(accessToken string, psd map[string]any) map[string]string {
	headers := map[string]string{
		"Authorization":            "Bearer " + accessToken,
		"Accept":                   "application/json",
		"User-Agent":               grokCLIUserAgent,
		"x-xai-token-auth":         "xai-grok-cli",
		"x-grok-client-version":    grokCLIVersion,
		"x-grok-client-identifier": grokCLIIdentifier,
		"x-grok-client-mode":       "headless",
	}
	if psd != nil {
		if email, _ := psd["email"].(string); email != "" {
			headers["x-email"] = email
		}
		userID, _ := psd["userId"].(string)
		if userID == "" {
			userID, _ = psd["principalId"].(string)
		}
		if userID != "" {
			headers["x-userid"] = userID
		}
	}
	return headers
}

func (h *ChatHandler) fetchGrokCLILiveCatalog(ctx context.Context, conn *models.ProviderConnection, connData *shared.ConnectionData, accessToken string) []LiveModel {
	reqCtx, cancel := context.WithTimeout(ctx, liveCatalogFastHTTP)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, grokCLICatalogURL, nil)
	if err != nil {
		return nil
	}
	for key, value := range grokCLIHeaders(accessToken, connData.ProviderSpecificData) {
		req.Header.Set(key, value)
	}

	resp, err := h.Client.Do(req)
	if err != nil {
		log.Warn("models", "grok-cli catalog fetch failed", "conn", conn.ID, "error", err)
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Warn("models", "grok-cli catalog rejected", "conn", conn.ID, "status", resp.StatusCode)
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil
	}
	return parseGrokCLILiveModels(body)
}

// ---- OpenAI/Anthropic-compatible nodes ----

// fetchCompatibleNodeModels ports upstream fetchCompatibleModelIds: a custom
// node without configured models is asked directly (`GET <baseUrl>/models`),
// which is how a node can publish models its custom-model rows do not cover.
// The node's own feed is the authoritative source for its windows — the same
// parser the provider feeds use keeps context_length/limit.context, so a custom
// endpoint never budgets against the static family guess when it stated a limit.
func (h *ChatHandler) fetchCompatibleNodeModels(ctx context.Context, conn *models.ProviderConnection, connData *shared.ConnectionData, providerID string) []LiveModel {
	apiKey := connData.APIKey
	if apiKey == "" {
		apiKey = connData.AccessToken
	}
	baseURL := strings.TrimSpace(connData.BaseURL)
	if baseURL == "" {
		baseURL, _ = connData.ProviderSpecificData["baseUrl"].(string)
	}
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		// A compatible node keeps its endpoint on the node row, not on every
		// connection: adding a key under a node asks for the credential alone.
		// Without this lookup the catalogue request had no URL to call, so a
		// node that was configured and working never published a live list.
		if _, nodeData, err := h.Repo.GetProviderNodeByID(providerID); err == nil && nodeData != nil {
			baseURL = strings.TrimRight(strings.TrimSpace(nodeData.BaseURL), "/")
		}
	}
	if apiKey == "" || baseURL == "" {
		return nil
	}

	headers := map[string]string{"Content-Type": "application/json"}
	switch {
	case strings.HasPrefix(providerID, "openai-compatible-"):
		headers["Authorization"] = "Bearer " + apiKey
		baseURL = CompatibleNodeModelsURL(baseURL)
	case strings.HasPrefix(providerID, "anthropic-compatible-"):
		baseURL = strings.TrimSuffix(baseURL, "/messages/models")
		if !strings.HasSuffix(baseURL, "/messages") {
			baseURL += "/models"
		} else {
			baseURL = strings.TrimSuffix(baseURL, "/messages") + "/models"
		}
		headers["x-api-key"] = apiKey
		headers["anthropic-version"] = "2023-06-01"
		headers["Authorization"] = "Bearer " + apiKey
	default:
		return nil
	}

	reqCtx, cancel := context.WithTimeout(ctx, liveCatalogFastHTTP)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, baseURL, nil)
	if err != nil {
		return nil
	}
	for key, value := range handlerutil.WithDefaultUserAgent(headers) {
		req.Header.Set(key, value)
	}
	resp, err := h.Client.Do(req)
	if err != nil {
		log.Warn("models", "compatible node catalog fetch failed", "conn", conn.ID, "error", err)
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil
	}
	return parseModelsFeedLiveModels(body)
}

// CompatibleNodeModelsURL derives a compatible node's catalogue endpoint from
// the same completed chat route a request uses, so both routes sit on the
// prefix the operator configured. Appending a fixed "/v1/models" instead
// doubled the version in AnyRouter's documented base
// (https://anyrouter.dev/api/v1 became /api/v1/v1/models) while a bare host
// was asked for /models even though its chat route gains /v1 — neither is the
// models route belonging to the chat endpoint beside it.
//
// Exported because the dashboard's "Import from /models" fetch asks the same
// question for the same node, and its answer must agree with the live
// catalogue's.
func CompatibleNodeModelsURL(baseURL string) string {
	completed := ChatCompletionsURL(baseURL)
	if route := strings.TrimSuffix(completed, "/chat/completions"); route != completed {
		return route + "/models"
	}
	// A URL that names its own endpoint is left untouched by
	// ChatCompletionsURL; that endpoint keeps its own /models child, which is
	// what this call did before the derivation existed.
	return strings.TrimRight(completed, "/") + "/models"
}

// parseGrokCLILiveModels mirrors upstream parseGrokCliModels: the catalog may
// arrive as an array, {data|models|results: [...]}, or an id → entry object.
func parseGrokCLILiveModels(body []byte) []LiveModel {
	var payload any
	if json.Unmarshal(body, &payload) != nil {
		return nil
	}

	var entries []any
	var keyedEntry string
	switch value := payload.(type) {
	case []any:
		entries = value
	case map[string]any:
		for _, key := range []string{"data", "models", "results"} {
			if nested, ok := value[key]; ok {
				switch typed := nested.(type) {
				case []any:
					entries = typed
				case map[string]any:
					entries, keyedEntry = objectEntries(typed)
				}
				break
			}
		}
		if entries == nil {
			entries, keyedEntry = objectEntries(value)
		}
	}

	seen := make(map[string]bool, len(entries))
	var out []LiveModel
	for _, raw := range entries {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		id := firstNonEmptyString(item, "id", "model_id", "modelId", "model", "slug")
		if id == "" {
			id = firstNonEmptyString(item, "name")
		}
		if id == "" {
			id = keyedEntry
		}
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true

		model := LiveModel{ID: id}
		model.ContextLength = firstPositiveInt(item, "context_length", "contextLength", "context_window", "contextWindow")
		model.MaxOutput = firstPositiveInt(item, "max_output_tokens", "maxOutputTokens")
		if id == grokCLIDefaultModel {
			if model.ContextLength == 0 {
				model.ContextLength = grokCLIDefaultCtxLen
			}
			if model.MaxOutput == 0 {
				model.MaxOutput = grokCLIDefaultMaxOut
			}
		}
		out = append(out, model)
	}
	return out
}

func objectEntries(value map[string]any) ([]any, string) {
	entries := make([]any, 0, len(value))
	onlyKey := ""
	for key, item := range value {
		entries = append(entries, item)
		onlyKey = key
	}
	return entries, onlyKey
}

func firstNonEmptyString(item map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := item[key].(string); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func firstPositiveInt(item map[string]any, keys ...string) int {
	for _, key := range keys {
		switch value := item[key].(type) {
		case float64:
			if value > 0 {
				return int(value)
			}
		case int:
			if value > 0 {
				return value
			}
		}
	}
	return 0
}

// ---- Anthropic ----

// anthropicCatalogURL is the live catalog endpoint for the Anthropic provider.
var anthropicCatalogURL = "https://api.anthropic.com/v1/models?limit=1000"

// fetchClaudeLiveCatalog is the OAuth lane of the Anthropic models listing
// (upstream decolua/9router@43bc940e): the Claude Code OAuth token
// (sk-ant-oat) authenticates as a bearer and must carry the oauth-2025-04-20
// beta header; the x-api-key spelling answers 401 for it. Same endpoint, same
// parse, same fail-open to the static registry on any error.
func (h *ChatHandler) fetchClaudeLiveCatalog(ctx context.Context, conn *models.ProviderConnection, connData *shared.ConnectionData, accessToken string) []LiveModel {
	if accessToken == "" {
		return nil
	}

	reqCtx, cancel := context.WithTimeout(ctx, liveCatalogFastHTTP)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, anthropicCatalogURL, nil)
	if err != nil {
		log.Warn("models", "claude catalog request failed", "conn", conn.ID, "error", err)
		return nil
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("anthropic-beta", "oauth-2025-04-20")
	req.Header.Set("Accept", "application/json")
	req.Header.Set(constants.HeaderUserAgent, constants.DefaultClientUserAgent)

	resp, err := h.Client.Do(req)
	if err != nil {
		log.Warn("models", "claude catalog fetch failed", "conn", conn.ID, "error", err)
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		log.Warn("models", "claude catalog rejected", "conn", conn.ID, "status", resp.StatusCode)
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil
	}
	return parseAnthropicLiveModels(body)
}

// fetchAnthropicLiveCatalog ports upstream's Anthropic models listing: it calls
// https://api.anthropic.com/v1/models with x-api-key and anthropic-version
// headers, subject to a 10s timeout, and falls back to the static registry on
// any error (empty result).
func (h *ChatHandler) fetchAnthropicLiveCatalog(ctx context.Context, conn *models.ProviderConnection, connData *shared.ConnectionData, apiKey string) []LiveModel {
	if apiKey == "" {
		return nil
	}

	reqCtx, cancel := context.WithTimeout(ctx, liveCatalogFastHTTP)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, anthropicCatalogURL, nil)
	if err != nil {
		log.Warn("models", "anthropic catalog request failed", "conn", conn.ID, "error", err)
		return nil
	}
	req.Header.Set("x-api-key", apiKey)
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("Accept", "application/json")
	req.Header.Set(constants.HeaderUserAgent, constants.DefaultClientUserAgent)

	resp, err := h.Client.Do(req)
	if err != nil {
		log.Warn("models", "anthropic catalog fetch failed", "conn", conn.ID, "error", err)
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		log.Warn("models", "anthropic catalog rejected", "conn", conn.ID, "status", resp.StatusCode)
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil
	}
	return parseAnthropicLiveModels(body)
}

// parseAnthropicLiveModels reads the Anthropic /v1/models response, whose model
// entries live under `data` and expose `id`/`name`.
func parseAnthropicLiveModels(body []byte) []LiveModel {
	var payload struct {
		Data []map[string]any `json:"data"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return nil
	}

	seen := make(map[string]bool, len(payload.Data))
	out := make([]LiveModel, 0, len(payload.Data))
	for _, entry := range payload.Data {
		id := firstNonEmptyString(entry, "id", "name")
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, LiveModel{ID: id})
	}
	return out
}

// fetchQoderLiveCatalog publishes the account's own Qoder model list on
// /v1/models. Upstream's routableQoderModels is built from the same signed
// catalog and keeps enable:false keys, because the IDE hides those keys but
// the chat endpoint still accepts them. The gateway previously only shipped
// static aliases here, so a newly released Qoder model never appeared until
// someone shipped a code update.
func (h *ChatHandler) fetchQoderLiveCatalog(ctx context.Context, conn *models.ProviderConnection, connData *shared.ConnectionData, token string) []LiveModel {
	if token == "" {
		return nil
	}
	psd := connData.ProviderSpecificData
	userID := qoderLivePSDString(psd, "userId", "user_id", "id")
	machineID := qoderLivePSDString(psd, "machineId", "machine_id")

	alias := conn.Provider
	if resolved := providers.ResolveAlias(alias); resolved == "qoder-cn" || resolved == "qoder-team" {
		alias = resolved
	}
	endpoints := executor.QoderEndpointsFor(alias)
	do := qoderLiveDoer()

	if executor.IsQoderPAT(token) {
		jobToken, err := executor.ExchangeQoderJobToken(ctx, do, endpoints.JobTokenExchangeURL, token)
		if err != nil || jobToken == "" {
			return nil
		}
		token = jobToken
		if userID == "" {
			userID = executor.FetchQoderUserID(ctx, do, endpoints.UserInfoURL, token)
		}
	}
	if userID == "" {
		return nil
	}

	modelListURL := endpoints.ModelListURLForToken(token)
	creds := executor.QoderCosyCreds{UserID: userID, AuthToken: token, MachineID: machineID}
	headers, err := executor.BuildQoderCosyHeaders(nil, modelListURL, creds)
	if err != nil {
		return nil
	}
	status, body, err := do(ctx, http.MethodGet, modelListURL, headers, nil)
	if err != nil || status < 200 || status >= 300 {
		return nil
	}
	var parsed struct {
		Chat []struct {
			Key             string `json:"key"`
			DisplayName     string `json:"display_name"`
			Enable          *bool  `json:"enable"`
			MaxInputTokens  any    `json:"max_input_tokens"`
			MaxOutputTokens any    `json:"max_output_tokens"`
			IsVL            bool   `json:"is_vl"`
			IsReasoning     bool   `json:"is_reasoning"`
		} `json:"chat"`
	}
	if json.Unmarshal(body, &parsed) != nil {
		return nil
	}

	seen := make(map[string]bool, len(parsed.Chat)+2)
	out := make([]LiveModel, 0, len(parsed.Chat)+2)
	add := func(id, name string, ctxLen, maxOutput int, vision, reasoning bool) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		if name == "" {
			name = id
		}
		caps := &LiveCapabilities{Vision: vision, ContextWindow: ctxLen, MaxOutput: maxOutput}
		if reasoning {
			caps.ThinkingLevels = []string{"high"}
		}
		out = append(out, LiveModel{
			ID:                  id,
			Name:                name,
			ContextLength:       ctxLen,
			MaxOutput:           maxOutput,
			Capabilities:        caps,
			LimitsAuthoritative: ctxLen > 0 && maxOutput > 0,
		})
	}
	for _, entry := range parsed.Chat {
		if entry.Key == "" {
			continue
		}
		add(entry.Key, entry.DisplayName,
			qoderLiveIntOr(entry.MaxInputTokens, 131072),
			qoderLiveIntOr(entry.MaxOutputTokens, 0),
			entry.IsVL, entry.IsReasoning)
	}
	// Upstream keeps these two aliases routable even when the account's
	// catalog omits them; they are not new models, only stable keys.
	add("smodel", "Sonus", 131072, 0, false, false)
	add("cmodel", "Cantus", 131072, 0, false, false)
	return out
}

func qoderLivePSDString(psd map[string]any, keys ...string) string {
	for _, key := range keys {
		if s, ok := psd[key].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func qoderLiveIntOr(v any, fallback int) int {
	switch n := v.(type) {
	case float64:
		if n > 0 {
			return int(n)
		}
	case float32:
		if n > 0 {
			return int(n)
		}
	case int:
		if n > 0 {
			return n
		}
	case int64:
		if n > 0 {
			return int(n)
		}
	}
	return fallback
}

var qoderLiveDoer = func() executor.QoderDoer {
	return func(ctx context.Context, method, rawURL string, headers map[string]string, body []byte) (int, []byte, error) {
		reqCtx, cancel := context.WithTimeout(ctx, liveCatalogFastHTTP)
		defer cancel()
		var reader io.Reader
		if len(body) > 0 {
			reader = strings.NewReader(string(body))
		}
		req, err := http.NewRequestWithContext(reqCtx, method, rawURL, reader)
		if err != nil {
			return 0, nil, err
		}
		for key, value := range headers {
			req.Header.Set(key, value)
		}
		client := &http.Client{Timeout: liveCatalogFastHTTP}
		resp, err := client.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		data, err := io.ReadAll(resp.Body)
		return resp.StatusCode, data, err
	}
}
