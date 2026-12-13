package chat

// Live MiniMax discovery for the direct API-key lane (`minimax`), ported from
// upstream open-sse/services/minimaxModels.js (bf0ad380a). MiniMax lists new
// models before the static registry knows them, so the gateway resolves the
// account's own catalogue from both authenticated feeds — the OpenAI-shaped
// /v1/models and the Anthropic-shaped /anthropic/v1/models — merges them,
// caches per credential (10 minutes when both feeds answered, 30 seconds
// otherwise), and falls back to the static registry when both fail.
//
// The merged result keeps every statically declared model (including the
// non-chat TTS/image entries) and layers the live names on top: a display_name
// from either feed wins, otherwise the static name survives. Whatever limit a
// feed states rides along as authoritative, so MiniMax's own numbers outrank
// the static tables and a sibling provider publishing the same id cannot lend
// its window (upstream modelCatalog/sync.js guard, mirrored in
// providers.GetCatalogLimits).
//
// Only the `minimax` provider resolves here. `minimax-cn` keeps its static
// catalogue upstream — its discovery endpoints are the .com hosts, which this
// port does not guess at; `minimax-code`/`minimax-code-global` keep their mavis
// fetcher. The registry declares passthroughModels for the same reason: any
// other id the account actually has is still accepted on the wire.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	json "encoding/json/v2"

	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

// MiniMax discovery endpoints. Variables so tests can point them at a local
// server, the same rule every live resolver in this package follows.
var (
	minimaxOpenAIModelsURL    = "https://api.minimax.io/v1/models"
	minimaxAnthropicModelsURL = "https://api.minimax.io/anthropic/v1/models"
	minimaxModelsTTL          = 10 * time.Minute
	minimaxModelsPartialTTL   = 30 * time.Second
	minimaxModelsMaxAccounts  = 128
	minimaxModelsFetchTimeout = 5 * time.Second
)

type minimaxModelsCacheEntry struct {
	expiresAt time.Time
	models    []LiveModel
	lists     map[string][]LiveModel // "openai" / "anthropic", kept for the partial-refresh merge
}

var minimaxModelsCache = struct {
	mu      sync.Mutex
	entries map[string]*minimaxModelsCacheEntry
	pending map[string]chan struct{}
}{entries: make(map[string]*minimaxModelsCacheEntry), pending: make(map[string]chan struct{})}

// fetchMiniMaxLiveCatalog resolves the account's live MiniMax catalogue. It is
// the fetch half of resolveLiveCatalog's switch: the outer live-catalogue
// cache/singleflight in live_catalog.go still owns request collapsing, and
// this inner cache owns the per-protocol lists so a refresh where one feed
// fails keeps the other feed's last good list, exactly like upstream.
func (h *ChatHandler) fetchMiniMaxLiveCatalog(ctx context.Context, conn *models.ProviderConnection, connData *shared.ConnectionData, token string) []LiveModel {
	key := connData.APIKey
	if key == "" {
		key = token
	}
	if key == "" {
		return nil
	}
	fingerprint := sha256.Sum256([]byte(key))
	cacheKey := hex.EncodeToString(fingerprint[:])

	minimaxModelsCache.mu.Lock()
	if entry, ok := minimaxModelsCache.entries[cacheKey]; ok && time.Now().Before(entry.expiresAt) {
		models := entry.models
		minimaxModelsCache.mu.Unlock()
		return models
	}
	if wait, ok := minimaxModelsCache.pending[cacheKey]; ok {
		minimaxModelsCache.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return nil
		}
		minimaxModelsCache.mu.Lock()
		entry := minimaxModelsCache.entries[cacheKey]
		minimaxModelsCache.mu.Unlock()
		if entry != nil {
			return entry.models
		}
		return nil
	}
	done := make(chan struct{})
	minimaxModelsCache.pending[cacheKey] = done
	if len(minimaxModelsCache.entries) >= minimaxModelsMaxAccounts {
		for oldest := range minimaxModelsCache.entries {
			delete(minimaxModelsCache.entries, oldest)
			break
		}
	}
	minimaxModelsCache.mu.Unlock()

	defer func() {
		minimaxModelsCache.mu.Lock()
		delete(minimaxModelsCache.pending, cacheKey)
		close(done)
		minimaxModelsCache.mu.Unlock()
	}()

	previous := func() map[string][]LiveModel {
		minimaxModelsCache.mu.Lock()
		defer minimaxModelsCache.mu.Unlock()
		if entry, ok := minimaxModelsCache.entries[cacheKey]; ok {
			return entry.lists
		}
		return nil
	}()

	// Both feeds race in parallel, like upstream's Promise.all: a dead
	// endpoint must not double the wait for the surviving one.
	type feedResult struct {
		feed   string
		models []LiveModel
	}
	feedCh := make(chan feedResult, 2)
	go func() {
		feedCh <- feedResult{"openai", h.fetchMiniMaxModelsFeed(ctx, minimaxOpenAIModelsURL, map[string]string{
			"Authorization": "Bearer " + key,
		})}
	}()
	go func() {
		feedCh <- feedResult{"anthropic", h.fetchMiniMaxModelsFeed(ctx, minimaxAnthropicModelsURL, map[string]string{
			"x-api-key":         key,
			"anthropic-version": "2023-06-01",
		})}
	}()
	var openaiList, anthropicList []LiveModel
	for range 2 {
		res := <-feedCh
		if res.feed == "openai" {
			openaiList = res.models
		} else {
			anthropicList = res.models
		}
	}

	lists := map[string][]LiveModel{
		"openai": openaiList, "anthropic": anthropicList,
	}
	if lists["openai"] == nil && previous != nil {
		lists["openai"] = previous["openai"]
	}
	if lists["anthropic"] == nil && previous != nil {
		lists["anthropic"] = previous["anthropic"]
	}

	merged := mergeMiniMaxLiveModels(lists["openai"], lists["anthropic"])
	publishMiniMaxDynamicLimits(merged)

	ttl := minimaxModelsPartialTTL
	if openaiList != nil && anthropicList != nil {
		ttl = minimaxModelsTTL
	}
	minimaxModelsCache.mu.Lock()
	minimaxModelsCache.entries[cacheKey] = &minimaxModelsCacheEntry{
		expiresAt: time.Now().Add(ttl),
		models:    merged,
		lists:     lists,
	}
	minimaxModelsCache.mu.Unlock()
	return merged
}

// fetchMiniMaxModelsFeed reads one authenticated MiniMax feed. Any failure —
// transport, non-200, malformed body, empty catalogue — yields nil so the
// caller keeps the other feed's (or the previous) list.
func (h *ChatHandler) fetchMiniMaxModelsFeed(ctx context.Context, url string, headers map[string]string) []LiveModel {
	reqCtx, cancel := context.WithTimeout(ctx, minimaxModelsFetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		return nil
	}
	// Upstream pins redirect:"error": a catalogue endpoint that redirects is
	// not the catalogue, and following it would leak the credential.
	req.Header.Set("Accept", "application/json")
	for key, value := range handlerutil.WithDefaultUserAgent(headers) {
		req.Header.Set(key, value)
	}
	client := h.Client
	if client == nil {
		client = http.DefaultClient
	}
	if client.CheckRedirect == nil {
		clone := *client
		clone.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		client = &clone
	}
	resp, err := client.Do(req)
	if err != nil {
		log.Warn("models", "minimax live catalog fetch failed", "url", url, "error", err)
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil
	}
	return parseMiniMaxModelsFeed(body)
}

// parseMiniMaxModelsFeed reads one feed's data array: id, display_name, and
// whatever token limits the feed states (context_length / limit.context and
// max_output_tokens / limit.output), marked authoritative when present.
func parseMiniMaxModelsFeed(body []byte) []LiveModel {
	var payload struct {
		Data []map[string]any `json:"data"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return nil
	}
	out := make([]LiveModel, 0, len(payload.Data))
	for _, entry := range payload.Data {
		id := firstNonEmptyString(entry, "id")
		if strings.TrimSpace(id) == "" {
			continue
		}
		ctxLen := firstPositiveInt(entry, "context_length", "contextLength", "context_window", "contextWindow")
		maxOut := firstPositiveInt(entry, "max_completion_tokens", "max_output_tokens", "maxOutputTokens", "maxOutput")
		if lim, ok := entry["limit"].(map[string]any); ok {
			if ctxLen == 0 {
				ctxLen = firstPositiveInt(lim, "context", "context_length", "contextLength")
			}
			if maxOut == 0 {
				maxOut = firstPositiveInt(lim, "output", "max_output_tokens", "maxOutputTokens")
			}
		}
		out = append(out, LiveModel{
			ID:                  id,
			Name:                firstNonEmptyString(entry, "display_name", "name"),
			ContextLength:       ctxLen,
			MaxOutput:           maxOut,
			LimitsAuthoritative: ctxLen > 0 || maxOut > 0,
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// mergeMiniMaxLiveModels layers both feeds over the static registry catalogue:
// statically declared models (chat and non-chat alike) always survive, live
// ids are added, and a feed's display name or stated limits win over the
// static entry. No live ids at all yields nil so the caller keeps the static
// registry, exactly like upstream's names.size guard.
func mergeMiniMaxLiveModels(openai, anthropic []LiveModel) []LiveModel {
	names := make(map[string]string)
	limits := make(map[string]LiveModel)
	for _, list := range [][]LiveModel{openai, anthropic} {
		for _, m := range list {
			if m.Name != "" && m.Name != m.ID {
				names[m.ID] = m.Name
			}
			if _, seen := limits[m.ID]; !seen && m.LimitsAuthoritative {
				limits[m.ID] = m
			}
		}
	}
	if len(names) == 0 && len(limits) == 0 {
		// Both feeds answered with bare ids (no names, no limits): still a
		// live catalogue — fall through and keep every live id.
		if len(openai) == 0 && len(anthropic) == 0 {
			return nil
		}
	}
	byID := make(map[string]LiveModel)
	order := make([]string, 0, 32)
	add := func(m LiveModel) {
		if _, exists := byID[m.ID]; !exists {
			order = append(order, m.ID)
		}
		byID[m.ID] = m
	}
	for _, id := range providers.GetProviderModels("minimax") {
		add(LiveModel{ID: id, Name: id})
	}
	for _, list := range [][]LiveModel{openai, anthropic} {
		for _, m := range list {
			name := m.Name
			if name == "" {
				name = names[m.ID]
			}
			if name == "" || name == m.ID {
				name = m.ID
			}
			merged := LiveModel{ID: m.ID, Name: name}
			if lim, ok := limits[m.ID]; ok {
				merged.ContextLength = lim.ContextLength
				merged.MaxOutput = lim.MaxOutput
				merged.LimitsAuthoritative = true
			}
			add(merged)
		}
	}
	out := make([]LiveModel, 0, len(order))
	for _, id := range order {
		out = append(out, byID[id])
	}
	return out
}

// publishMiniMaxDynamicLimits registers the limits a live feed stated for
// models the static registry does not know, into the provider-qualified
// token-limits table — ahead of the models.dev catalog and the substring
// floor in GetCapabilitiesDetailForModel. Registered ids keep their static
// resolution, mirroring upstream's sync.js guard: only MiniMax's own numbers
// may describe a MiniMax-only id (bf0ad380a).
func publishMiniMaxDynamicLimits(models []LiveModel) {
	if len(models) == 0 {
		return
	}
	registered := make(map[string]bool)
	for _, id := range providers.GetProviderModels("minimax") {
		registered[strings.ToLower(id)] = true
	}
	limits := make(map[string][2]int)
	for _, m := range models {
		if registered[strings.ToLower(m.ID)] || !m.LimitsAuthoritative {
			continue
		}
		if m.ContextLength > 0 || m.MaxOutput > 0 {
			limits[m.ID] = [2]int{m.ContextLength, m.MaxOutput}
		}
	}
	providers.RegisterProviderTokenLimits("minimax", limits)
}
