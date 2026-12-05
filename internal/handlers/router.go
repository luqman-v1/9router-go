package handlers

import (
	"9router/proxy/internal/auth"
	"9router/proxy/internal/clientconfig"
	"9router/proxy/internal/constants"
	"9router/proxy/internal/db"
	"9router/proxy/internal/guardrails"
	"9router/proxy/internal/handlers/batches"
	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlers/dashboard"
	"9router/proxy/internal/handlers/media"
	"9router/proxy/internal/handlers/oauth"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/handlers/sso"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/observ"
	"9router/proxy/internal/usagetracker"
	"9router/proxy/web"
	"context"
	json "encoding/json/v2"
	"github.com/go-chi/chi/v5"
	"net/http"
	"net/http/pprof"
	"os"
	"strings"
	"time"
)

// Re-export TokenSaverConfig for root compatibility
type TokenSaverConfig = shared.TokenSaverConfig

// NewTokenSaverConfig re-exports shared.NewTokenSaverConfig.
func NewTokenSaverConfig(rtk, caveman, ponytail bool) *TokenSaverConfig {
	return shared.NewTokenSaverConfig(rtk, caveman, ponytail)
}

// SetupRoutes mounts all domain handlers on the provided router. It returns the
// engine's chat handler, which owns the semantic cache the engine actually
// reads and writes. The caller must pass that same handler to
// SetupDashboardRoutes: a second NewChatHandler builds a second
// PersistentStore over the same SQLite file with its own in-memory LRU, so the
// dashboard would report zero entries while the engine served hits, and
// clearing entries from the dashboard would leave the engine still serving them.
func SetupRoutes(r interface {
	Get(pattern string, handlerFn http.HandlerFunc)
	Post(pattern string, handlerFn http.HandlerFunc)
	Put(pattern string, handlerFn http.HandlerFunc)
	Patch(pattern string, handlerFn http.HandlerFunc)
	Delete(pattern string, handlerFn http.HandlerFunc)
	Options(pattern string, handlerFn http.HandlerFunc)
	HandleFunc(pattern string, handlerFn http.HandlerFunc)
}, repo *db.Repo, ts *TokenSaverConfig) *chat.ChatHandler {
	chatH := chat.NewChatHandler(repo, ts)
	mediaH := media.NewMediaHandler(repo, ts, chatH)
	oauthH := oauth.NewOAuthHandler(repo)

	dashH := dashboard.NewDashboardHandler(repo, ts)
	if chatH != nil {
		dashH.SemanticCache = chatH.SemanticCache
		// The resilience layer is owned by the data plane, because that is the
		// side that consults it on every request. The dashboard holds the same
		// instance so its panel reports the layer a request was judged
		// against, not a second one that can disagree with it.
		dashH.Resilience = chatH.Resilience
		// The same instance feeds the usage SSE stream, so an operator watching
		// the request flow sees an egress's breaker go OPEN beside the requests
		// that stopped being served. The tracker takes a closure rather than
		// the controller because it must not import the resilience package
		// (see usagetracker.StreamPayload.Breakers).
		usagetracker.GetTracker().SetBreakerStatus(func() []usagetracker.BreakerSnapshot {
			if chatH.Resilience == nil {
				return nil
			}
			breakers, _ := chatH.Resilience.Statuses()
			out := make([]usagetracker.BreakerSnapshot, 0, len(breakers))
			for _, b := range breakers {
				out = append(out, usagetracker.BreakerSnapshot{
					Name:         b.Name,
					State:        string(b.State),
					FailureCount: b.FailureCount,
					SuccessCount: b.SuccessCount,
					RetryAfterMs: b.RetryAfterMs,
				})
			}
			return out
		})
	}
	// Chat & Models Domain (no version here: the four version GETs are
	// public in SetupServerRouter, upstream PUBLIC_API_PATHS parity).
	r.Get("/changelog", chatH.HandleChangelog)
	r.Get("/api/changelog", chatH.HandleChangelog)
	r.Get("/models", chatH.HandleModels)
	r.Get("/models/info", chatH.HandleModelsInfo)
	r.Get("/models/{kind}", chatH.HandleModelsByKind)
	r.Get("/models/*", chatH.HandleModelLookup)
	r.Get("/v1/models", chatH.HandleModels)
	// Gemini API surface. A Gemini SDK speaks only this protocol — it lists
	// models, then posts contents[] to an action-suffixed path — so without
	// these routes a Gemini client cannot use the gateway at all.
	r.Get("/v1beta/models", chatH.HandleGeminiListModels)
	r.Post("/v1beta/models/*", chatH.HandleGeminiGenerateContent)
	r.Get("/v1/models/*", chatH.HandleModelLookup)
	r.Get("/api/v1/models", chatH.HandleModels)
	r.Get("/api/v1/models/*", chatH.HandleModelLookup)
	r.Get("/api/models", chatH.HandleModels)
	r.Get("/api/models/*", chatH.HandleModelLookup)
	r.Get("/api/models/catalog-sync", chatH.HandleCatalogSyncStatus)
	r.Post("/api/models/catalog-sync", chatH.HandleCatalogSyncTrigger)
	r.Get("/api/models", chatH.HandleModels)
	r.Post("/chat/completions", chatH.HandleChatCompletions)
	r.Post("/messages", chatH.HandleMessages)
	r.Post("/messages/count_tokens", chatH.HandleCountTokens)
	r.Post("/api/chat", chatH.HandleOllamaChat)
	// An Ollama client lists models before it chats; without this the gateway
	// looks like an Ollama server with nothing installed. The preflight for
	// these two paths is registered in SetupServerRouter, outside the API-key
	// group: a browser never sends credentials on an OPTIONS request, so a
	// preflight answered by this group 401s and the real GET never happens.
	r.Get("/api/tags", mediaH.HandleOllamaTags)
	r.Get("/tags", mediaH.HandleOllamaTags)

	// Media, Audio, Video & Web Tools Domain
	r.Post("/embeddings", mediaH.HandleEmbeddings)
	r.Post("/multimodal-embeddings", mediaH.HandleEmbeddings)
	r.Post("/v1/multimodal-embeddings", mediaH.HandleEmbeddings)
	r.Post("/rerank", mediaH.HandleRerank)
	// /v1/responses needs model resolution, combos, account fallback and usage
	// logging, none of which the media passthrough has, so it lives with the
	// chat handlers — the same place /v1/messages does.
	r.Post("/responses", chatH.HandleResponses)
	r.Post("/responses/compact", chatH.HandleResponsesCompact)
	r.Post("/images/generations", mediaH.HandleImages)
	r.Post("/images/edits", mediaH.HandleImageEdits)
	r.Post("/audio/speech", mediaH.HandleAudioSpeech)
	r.Post("/audio/music", mediaH.HandleAudioMusic)
	r.Post("/v1/audio/music", mediaH.HandleAudioMusic)
	r.Get("/audio/voices", mediaH.HandleAudioVoices)
	r.Get("/api/media-providers/tts/voices", mediaH.HandleAudioVoices)
	r.Get("/api/media-providers/tts/inworld/voices", mediaH.HandleAudioVoices)
	r.Get("/api/media-providers/tts/minimax/voices", mediaH.HandleAudioVoices)
	r.Get("/api/media-providers/tts/deepgram/voices", mediaH.HandleAudioVoices)
	r.Get("/api/media-providers/tts/elevenlabs/voices", mediaH.HandleAudioVoices)
	r.Post("/audio/transcriptions", mediaH.HandleAudioTranscriptions)
	r.Post("/audio/translations", mediaH.HandleAudioTranslations)
	r.Post("/v1/audio/translations", mediaH.HandleAudioTranslations)
	r.Post("/audio/sound-generation", mediaH.HandleAudioSoundGeneration)
	r.Post("/v1/audio/sound-generation", mediaH.HandleAudioSoundGeneration)
	r.Post("/videos/generations", mediaH.HandleVideoGenerations)
	r.Post("/videos/edits", mediaH.HandleVideoEdits)
	r.Post("/videos/extensions", mediaH.HandleVideoExtensions)
	r.Get("/videos/{id}", mediaH.HandleVideoGet)
	r.Post("/search", mediaH.HandleSearch)
	r.Post("/scrape", mediaH.HandleScrape)
	r.Post("/web/fetch", mediaH.HandleWebFetch)
	r.Post("/systemone", mediaH.HandleSystemone)

	// The relay-deploy endpoints live in the dashboard group below, mounted
	// under /api/proxy-pools/*-deploy behind RequireDashboardAuth (upstream
	// parity). They were registered here under RequireApiKey, so the dashboard
	// SPA — which authenticates with the session cookie and sends no engine
	// key — got 401 "Authentication required" from every Deploy button.

	// CLI Tools Status Domain (dashboard batch status for installed CLI tools)
	// The /api/cli-tools/all-statuses alias is registered in SetupServerRouter
	// under RequireDashboardAuth instead — it is a dashboard read. Registering it
	// here too would win the match under RequireApiKey and keep it unreachable
	// from the session cookie the SPA actually sends.
	r.Get("/cli-tools/all-statuses", media.NewCLIToolsHandler().HandleAllStatuses)

	// Headroom Management Domain (token-compression proxy lifecycle + dashboard proxy)
	headroomH := media.NewHeadroomHandler(repo)
	r.Post("/headroom/start", headroomH.HandleHeadroomStart)
	r.Post("/headroom/stop", headroomH.HandleHeadroomStop)
	r.Post("/headroom/restart", headroomH.HandleHeadroomRestart)
	r.Get("/headroom/status", headroomH.HandleHeadroomStatus)
	r.Get("/headroom/extras", headroomH.HandleHeadroomExtras)
	r.Post("/headroom/extras", headroomH.HandleHeadroomExtras)
	r.Delete("/headroom/extras", headroomH.HandleHeadroomExtras)
	r.HandleFunc("/headroom/proxy", headroomH.HandleHeadroomProxy)
	r.HandleFunc("/headroom/proxy/*", headroomH.HandleHeadroomProxy)
	r.Post("/mcp", headroomH.HandleMCP)

	r.Post("/api/headroom/start", headroomH.HandleHeadroomStart)
	r.Post("/api/headroom/stop", headroomH.HandleHeadroomStop)
	r.Post("/api/headroom/restart", headroomH.HandleHeadroomRestart)
	r.Get("/api/headroom/status", headroomH.HandleHeadroomStatus)
	r.Get("/api/headroom/extras", headroomH.HandleHeadroomExtras)
	r.Post("/api/headroom/extras", headroomH.HandleHeadroomExtras)
	r.Delete("/api/headroom/extras", headroomH.HandleHeadroomExtras)
	r.HandleFunc("/api/headroom/proxy", headroomH.HandleHeadroomProxy)
	r.HandleFunc("/api/headroom/proxy/*", headroomH.HandleHeadroomProxy)
	// OAuth & Import Tokens Domain
	mountOAuthRoutes(r, oauthH)

	// Self-service status & session reads for the authenticated key
	// (OmniRoute@v3.8.54 parity). Registered in both spellings for the
	// reason every engine route is: RequestLogger strips a leading /v1/
	// before routing, and the explicit /v1 form keeps the documented path
	// reachable through routers that do not mount that middleware.
	r.Get("/me/status", chatH.HandleMeStatus)
	r.Get("/v1/me/status", chatH.HandleMeStatus)
	r.Get("/me/sessions", chatH.HandleMeSessions)
	r.Get("/v1/me/sessions", chatH.HandleMeSessions)
	// Usage Real-time SSE Stream & Stats Domain (dashboard topology animation + recent requests)
	r.Get("/usage/stream", HandleUsageStream(repo))
	r.Get("/api/usage/stream", HandleUsageStream(repo))
	r.Get("/usage/stats", HandleUsageStats(repo))
	r.Get("/api/usage/stats", HandleUsageStats(repo))
	r.Get("/usage/chart", HandleUsageChart(repo))
	r.Get("/api/usage/chart", HandleUsageChart(repo))
	r.Get("/api/usage/dashboard", HandleUsageDashboard(repo))
	r.Get("/api/usage/request-details", HandleRequestDetails(repo))
	r.Get("/api/usage/export", HandleUsageExport(repo))
	r.Get("/api/usage/request-details/{id}", HandleRequestDetail(repo))
	// Qoder daily-credit check-in state (read-only).
	r.Get("/api/qoder/checkins", dashH.HandleGetQoderCheckins)
	r.Get("/api/usage/providers", dashH.HandleGetUsageProviders)
	// Usage per client API key. Registered before the {connectionId} route:
	// chi matches in order, so a route added after it would be read as a
	// connection id.
	r.Get("/api/usage/api-keys", dashH.HandleGetUsageByAPIKey)
	r.Get("/api/usage/{connectionId}", dashH.HandleGetConnectionUsage)
	r.Get("/api/usage/{connectionId}/reset-credits", dashH.HandleListCodexResetCredits)
	r.Post("/api/usage/{connectionId}/reset-credits/consume", dashH.HandleConsumeCodexResetCredit)
	// GLM Reset Cards (Z.ai international)
	r.Get("/api/usage/{connectionId}/glm-reset-cards", dashH.HandleGetGLMResetCards)
	r.Post("/api/usage/{connectionId}/glm-reset-cards", dashH.HandleRedeemGLMResetCard)
	// Claude reset credits (cedar_ember grants)
	r.Get("/api/usage/{connectionId}/claude-reset-credits", dashH.HandleListClaudeResetCredits)
	r.Post("/api/usage/{connectionId}/claude-reset-credits/consume", dashH.HandleConsumeClaudeResetCredit)

	// Free-pi ad surface. The creative is served to the dashboard, and the
	// impression is reported only from the client's render event — an
	// impression for an ad nobody saw is a false report to the advertiser whose
	// spend funds the inference (see free_pi_ads.go).
	r.Get("/api/free-pi/ad", dashH.HandleGetFreePiAd)
	r.Post("/api/free-pi/ad/impression", dashH.HandleFreePiImpression)
	// Freebuff ad surface.
	r.Get("/api/freebuff/ad", dashH.HandleGetFreebuffAd)
	r.Post("/api/freebuff/ad/impression", dashH.HandleFreebuffImpression)

	// Debug Tracing Domain (p50/p95 latency per provider+model)
	r.Get("/debug/traces", HandleDebugTraces)
	return chatH
}

// SetupDashboardRoutes mounts the dashboard REST API. It is wrapped in
// RequireDashboardAuth by the server router, which lets a cookie-authenticated
// browser session, a valid API key or the local CLI token through when login is
// enabled (upstream dashboardGuard).
func SetupDashboardRoutes(r chi.Router, repo *db.Repo, chatH *chat.ChatHandler) {
	// Install the session revocation epoch before any token is issued: a token
	// minted against a stale epoch would be refused on its very next request.
	auth.LoadSessionEpoch(repo)
	var ts *TokenSaverConfig
	if chatH != nil {
		ts = chatH.TokenSaver
	}
	dashH := dashboard.NewDashboardHandler(repo, ts)
	if chatH != nil {
		dashH.SemanticCache = chatH.SemanticCache
		// The engine's handler holds the limiter the data plane meters provider
		// windows with, so the dashboard reports the same numbers the gate
		// enforces instead of its own private view of them.
		dashH.Limiter = chatH.RateLimiter
		// Same instance as the resilience panel reads: the data plane owns the
		// layer it consults on every request.
		dashH.Resilience = chatH.Resilience
		// The playground forwards its synthetic request to the engine's own
		// handler (dashboard/playground.go), so the turn takes the same
		// dispatch path as public traffic.
		dashH.ChatH = chatH
	}
	ssoH := sso.NewHandler(repo)

	r.Get("/api/connections", dashH.HandleGetConnections)
	r.Get("/api/providers", dashH.HandleGetProvidersClient)
	r.Get("/api/providers/client", dashH.HandleGetProvidersClient)
	r.Post("/api/connections", dashH.HandleCreateConnection)
	r.Post("/api/providers/validate", dashH.HandleValidateProvider)
	// The provider registry the dashboard renders its catalog from. Registered here as
	// well as in dashboard.RegisterRoutes, because that table is mounted by tests
	// only: a route added there alone is reachable in a unit test and 404s on the
	// real server.
	r.Get("/api/providers/catalog", dashH.HandleGetProviderCatalog)
	r.Post("/api/providers/gemini-web/browser-login", dashH.HandleGeminiWebBrowserLogin)
	r.Post("/api/providers/gemini-web/import-chrome", dashH.HandleGeminiWebImportChrome)
	r.Post("/api/providers/deepseek-web/browser-login", dashH.HandleDeepSeekWebBrowserLogin)
	r.Post("/api/providers/deepseek-web/import-chrome", dashH.HandleDeepSeekWebImportChrome)
	r.Post("/api/connections/{id}/renew-deepseek", dashH.HandleDeepSeekWebRenew)
	r.Put("/api/connections/{id}", dashH.HandleUpdateConnection)
	r.Put("/api/providers/{id}", dashH.HandleUpdateConnection)
	r.Delete("/api/connections/{id}", dashH.HandleDeleteConnection)
	r.Delete("/api/providers/{id}", dashH.HandleDeleteConnection)
	r.Post("/api/connections/{id}/test", dashH.HandleTestConnection)
	r.Post("/api/connections/{id}/reorder", dashH.HandleReorderConnection)
	r.Post("/api/providers/{id}/reorder", dashH.HandleReorderConnection)
	r.Post("/api/providers/{id}/test", dashH.HandleTestConnection)
	r.Get("/api/providers/suggested-models", HandleSuggestedModels)
	// Usage & Quota Endpoints (dashboard quota tracker, usage stats, and topology stream)
	r.Get("/api/usage/stream", HandleUsageStream(repo))
	r.Get("/usage/stream", HandleUsageStream(repo))
	r.Get("/api/usage/stats", HandleUsageStats(repo))
	r.Get("/usage/stats", HandleUsageStats(repo))
	r.Get("/api/usage/chart", HandleUsageChart(repo))
	r.Get("/api/usage/dashboard", HandleUsageDashboard(repo))
	r.Get("/api/usage/request-details", HandleRequestDetails(repo))
	r.Get("/api/usage/export", HandleUsageExport(repo))
	r.Get("/api/usage/request-details/{id}", HandleRequestDetail(repo))
	// MiniMax Code daily check-in state and the manual "Check in now" action.
	// Registered here (the real server's dashboard group, under
	// RequireDashboardAuth) as well as in dashboard.RegisterRoutes (tests-only):
	// a route added to that table alone 404s on a production boot.
	r.Get("/api/minimax/checkins", dashH.HandleGetMiniMaxCheckins)
	r.Post("/api/minimax/checkins/{connectionId}", dashH.HandleMiniMaxCheckinNow)
	r.Get("/api/usage/providers", dashH.HandleGetUsageProviders)
	// Usage per client API key. Registered before the {connectionId} route:
	// chi matches in order, so a route added after it would be read as a
	// connection id.
	r.Get("/api/usage/api-keys", dashH.HandleGetUsageByAPIKey)
	r.Get("/api/usage/{connectionId}", dashH.HandleGetConnectionUsage)

	r.Get("/api/usage/{connectionId}/reset-credits", dashH.HandleListCodexResetCredits)
	r.Post("/api/usage/{connectionId}/reset-credits/consume", dashH.HandleConsumeCodexResetCredit)
	// GLM Reset Cards (Z.ai international)
	r.Get("/api/usage/{connectionId}/glm-reset-cards", dashH.HandleGetGLMResetCards)
	r.Post("/api/usage/{connectionId}/glm-reset-cards", dashH.HandleRedeemGLMResetCard)
	// Claude reset credits (cedar_ember grants)
	r.Get("/api/usage/{connectionId}/claude-reset-credits", dashH.HandleListClaudeResetCredits)
	r.Post("/api/usage/{connectionId}/claude-reset-credits/consume", dashH.HandleConsumeClaudeResetCredit)

	// Free-pi ad surface. The creative is served to the dashboard, and the
	// impression is reported only from the client's render event — an
	// impression for an ad nobody saw is a false report to the advertiser whose
	// spend funds the inference (see free_pi_ads.go).
	r.Get("/api/free-pi/ad", dashH.HandleGetFreePiAd)
	r.Post("/api/free-pi/ad/impression", dashH.HandleFreePiImpression)
	// Freebuff ad surface.
	r.Get("/api/freebuff/ad", dashH.HandleGetFreebuffAd)
	r.Post("/api/freebuff/ad/impression", dashH.HandleFreebuffImpression)

	// Cache Analytics & Management
	r.Get("/api/cache", dashH.HandleGetCache)
	r.Delete("/api/cache", dashH.HandleDeleteCache)
	r.Get("/api/cache/entries", dashH.HandleGetCacheEntries)
	r.Delete("/api/cache/entries", dashH.HandleDeleteCacheEntry)
	r.Post("/api/cache/semantic/invalidate", dashH.HandleInvalidateSemanticCache)

	// Compression Analytics
	r.Get("/api/analytics/compression", dashH.HandleGetCompressionAnalytics)

	// Per-model circuit breaker (one provider/model pair, distinct from the
	// provider breaker). Registered here and in dashboard.RegisterRoutes (a
	// tests-only table); a route added there alone 404s on the real server.
	// The bulk reset comes first: chi matches in order, so a route registered
	// after the parameterised one is read as a model named "reset".
	r.Get("/api/model-breakers", dashH.HandleGetModelBreakers)
	r.Post("/api/model-breakers/reset", dashH.HandleResetAllModelBreakers)
	r.Post("/api/model-breakers/{provider}/{model}/reset", dashH.HandleResetModelBreaker)

	// Jailbreak: agent prompt presets + per-model binding. Registered here and in
	// dashboard.RegisterRoutes (a tests-only table); a route added there alone
	// 404s on the real server — the same trap as the per-node limits pair.
	r.Get("/api/jailbreak", dashH.HandleGetJailbreak)
	r.Put("/api/jailbreak", dashH.HandlePutJailbreak)
	// Agent-skills discovery: live GitHub search over the topic:agent-skills
	// ecosystem, plus a curated featured list for the cold-start case.
	r.Get("/api/skills/search", dashH.HandleSkillsSearch)
	r.Get("/api/skills/featured", dashH.HandleSkillsFeatured)
	r.Get("/api/jailbreak/presets", dashH.HandleListJailbreakPresets)
	r.Put("/api/jailbreak/presets", dashH.HandlePutJailbreakPreset)
	r.Delete("/api/jailbreak/presets/{id}", dashH.HandleDeleteJailbreakPreset)
	r.Post("/api/jailbreak/presets/{id}/duplicate", dashH.HandleDuplicateJailbreakPreset)
	r.Get("/api/jailbreak/models", dashH.HandleListJailbreakModels)
	r.Get("/api/jailbreak/models/catalog", dashH.HandleJailbreakModelCatalog)
	r.Put("/api/jailbreak/models", dashH.HandleSetJailbreakModel)
	r.Put("/api/jailbreak/keys/model", dashH.HandleSetJailbreakKeyModel)
	r.Delete("/api/jailbreak/keys/model", dashH.HandleDeleteJailbreakKeyModel)
	r.Get("/api/jailbreak/keys/bindings", dashH.HandleListJailbreakKeyBindings)
	r.Delete("/api/jailbreak/models", dashH.HandleDeleteJailbreakModel)
	r.Get("/api/jailbreak/excludes", dashH.HandleGetJailbreakExcludes)
	r.Put("/api/jailbreak/excludes", dashH.HandlePutJailbreakExcludes)
	r.Post("/api/jailbreak/import", dashH.HandleImportJailbreak)
	r.Post("/api/jailbreak/resolve", dashH.HandleExplainJailbreak)
	r.Get("/api/jailbreak/usage", dashH.HandleJailbreakUsage)
	r.Post("/api/jailbreak/preview", dashH.HandlePreviewJailbreak)
	r.Put("/api/jailbreak/presets/order", dashH.HandleReorderJailbreakPresets)
	r.Post("/api/jailbreak/presets/upload", dashH.HandleUploadJailbreakPreset)
	// Preset auto-sync: the standing-subscription version of the GitHub import
	// above, so a collection whose prompts change updates without the operator
	// re-importing it by hand.
	r.Get("/api/jailbreak/sync/sources", dashH.HandleListJailbreakSyncSources)
	r.Put("/api/jailbreak/sync/sources", dashH.HandleSaveJailbreakSyncSources)
	r.Post("/api/jailbreak/sync/run", dashH.HandleRunJailbreakSync)
	// GitHub credential and mirror: the api.github.com quota is 60 anonymous
	// requests an hour, which a library following several collections exhausts
	// inside one pass. A token raises it to 5,000, and an operator whose network
	// cannot reach GitHub directly can point both endpoints at a mirror.
	r.Get("/api/jailbreak/github", dashH.HandleGetJailbreakGithub)
	r.Put("/api/jailbreak/github/token", dashH.HandleSaveJailbreakGithubToken)

	r.Get("/api/provider-nodes", dashH.HandleGetProviderNodes)
	// Provider Nodes (Custom Endpoints) — see dashboard/routes.go for the twin registration.
	r.Post("/api"+dashboard.AvailabilityRoutePath, dashH.HandleCheckProviderNodeAvailability)
	r.Post("/api/provider-nodes", dashH.HandleCreateProviderNode)
	r.Put("/api/provider-nodes/{id}", dashH.HandleUpdateProviderNode)
	r.Delete("/api/provider-nodes/{id}", dashH.HandleDeleteProviderNode)
	r.Post("/api/provider-nodes/validate", dashH.HandleValidateProviderNode)
	// Per-node capacity limits (docs/provider-limits-plan.md). These live here as
	// well as in dashboard.RegisterRoutes because that table is mounted by tests
	// only: a route added there alone is reachable in a unit test and 404s on the
	// real server, which is how this pair was nearly shipped.
	r.Put("/api/provider-nodes/{id}/limits", dashH.HandleUpdateProviderNodeLimits)
	r.Post("/api/provider-nodes/{id}/quota/reset", dashH.HandleResetProviderNodeQuota)
	r.Get("/api/providers/{id}/models", dashH.HandleGetConnectionModels)
	r.Get("/api/providers/{id}/export-keys", dashH.HandleExportProviderKeys)
	// Bulk removal of a node's imported models; the single-row form stays at
	// DELETE /api/models/custom/{key}.
	r.Delete("/api/providers/{id}/models", dashH.HandleDeleteProviderModels)
	r.Get("/api/providers/{id}/overrides", dashH.HandleGetProviderOverrides)
	r.Put("/api/providers/{id}/overrides", dashH.HandleSaveProviderOverrides)
	// Per-model capability overrides. Registered here as well as in
	// dashboard.RegisterRoutes because that table is mounted by tests only: a
	// route added there alone answers 200 in a unit test and 404s on the real
	// server.
	r.Get("/api/providers/{id}/models/{model}/caps", dashH.HandleGetModelCapsOverride)
	r.Put("/api/providers/{id}/models/{model}/caps", dashH.HandleSaveModelCapsOverride)

	r.Get("/api/combos", dashH.HandleGetCombos)
	r.Post("/api/combos", dashH.HandleCreateCombo)
	r.Post("/api/combos/auto-free", dashH.HandleAutoFreeCombo)
	r.Post("/api/combos/auto-family", dashH.HandleAutoFamilyCombos)
	r.Get("/api/combos/presets", dashH.HandleGetComboPresets)
	r.Post("/api/combos/presets", dashH.HandleCreateComboPresets)
	r.Put("/api/combos/{id}", dashH.HandleUpdateCombo)
	// Smart select combo: dry-run a rule list, and apply every combo's rules on
	// demand. These live here as well as in dashboard.RegisterRoutes for the
	// same reason the node-limit pair does — that table is mounted by tests
	// only, so a route registered there alone answers 200 in a unit test and
	// "404 page not found" on the real server, which is exactly how the
	// smart-rules editor shipped.
	r.Post("/api/combos/reconcile", dashH.HandleReconcileSmartCombos)
	r.Post("/api/combos/{id}/smart/preview", dashH.HandleComboSmartPreview)
	r.Post("/api/combos/{id}/smart/load", dashH.HandleComboSmartLoad)
	r.Get("/api/models/meta", dashH.HandleGetModelMeta)
	// Playground: one chat turn from the dashboard through the engine's own
	// dispatch. Registered here as well as in dashboard.RegisterRoutes, because
	// that table is mounted by tests only (see the note on models/meta above).
	r.Post("/api/playground/chat", dashH.HandlePlaygroundChat)
	r.Delete("/api/combos/{id}", dashH.HandleDeleteCombo)

	r.Get("/api/proxy-pools", dashH.HandleGetProxyPools)
	r.Post("/api/proxy-pools", dashH.HandleCreateProxyPool)
	r.Put("/api/proxy-pools/{id}", dashH.HandleUpdateProxyPool)
	r.Delete("/api/proxy-pools/{id}", dashH.HandleDeleteProxyPool)
	r.Post("/api/proxy-pools/{id}/test", dashH.HandleTestProxyPool)

	// Relay deploy endpoints. Dashboard reads/writes, not engine traffic: the
	// SPA reaches them with its session cookie, exactly like the pool CRUD
	// above. chi prefers the static segment over {id}, so these four cannot
	// be shadowed by the parameterised routes registered first.
	relayH := media.NewMediaHandler(repo, nil, nil)
	r.Post("/api/proxy-pools/vercel-deploy", relayH.HandleVercelDeploy)
	r.Post("/api/proxy-pools/deno-deploy", relayH.HandleDenoDeploy)
	r.Post("/api/proxy-pools/cloudflare-deploy", relayH.HandleCloudflareDeploy)
	r.Post("/api/proxy-pools/netlify-deploy", relayH.HandleNetlifyDeploy)

	r.Get("/api/keys", dashH.HandleGetApiKeys)
	r.Post("/api/keys", dashH.HandleCreateApiKey)
	// Static segment before /api/keys/{id}, which would read "import" as an id.
	r.Post("/api/keys/import", dashH.HandleImportApiKey)
	r.Delete("/api/keys/{id}", dashH.HandleDeleteApiKey)
	r.Put("/api/keys/{id}/toggle", dashH.HandleToggleApiKey)
	r.Post("/api/keys/{id}/rotate", dashH.HandleRotateApiKey)
	r.Post("/api/keys/{id}/reset-quota", dashH.HandleResetApiKeyQuota)
	r.Get("/api/keys/{id}/models", dashH.HandleGetApiKeyModels)
	r.Put("/api/keys/{id}/models", dashH.HandleSetApiKeyModels)
	r.Get("/api/keys/{id}/budget", dashH.HandleGetApiKeyBudget)
	r.Put("/api/keys/{id}", dashH.HandleUpdateApiKey)
	r.Get("/api/plans", dashH.HandleListPlans)
	r.Post("/api/plans", dashH.HandleCreatePlan)
	r.Get("/api/plans/{id}", dashH.HandleGetPlan)
	r.Put("/api/plans/{id}", dashH.HandleUpdatePlan)
	r.Delete("/api/plans/{id}", dashH.HandleDeletePlan)
	r.Get("/api/plans/{id}/keys", dashH.HandlePlanKeys)
	r.Get("/api/metrics", observ.Handler().ServeHTTP)
	r.Get("/api/vault/status", dashH.HandleGetVaultStatus)
	r.Get("/api/guardrails/policies", dashH.HandleGetGuardrailPolicies)
	r.Post("/api/guardrails/policies", dashH.HandleCreateGuardrailPolicy)
	r.Put("/api/guardrails/policies/{id}", dashH.HandleUpdateGuardrailPolicy)
	r.Delete("/api/guardrails/policies/{id}", dashH.HandleDeleteGuardrailPolicy)
	r.Get("/api/guardrails/logs", dashH.HandleListGuardrailLogs)
	r.Post("/api/vault/rotate", dashH.HandleRotateVault)
	r.Get("/api/blocked-ips", dashH.HandleListBlockedIPs)
	r.Post("/api/blocked-ips", dashH.HandleBlockIP)
	r.Delete("/api/blocked-ips", dashH.HandleUnblockIP)
	r.Get("/api/models/custom", dashH.HandleGetCustomModels)
	r.Get("/api/models/caps", dashH.HandleGetModelCaps)
	r.Post("/api/models/custom", dashH.HandleSaveCustomModel)
	r.Delete("/api/models/custom/{key}", dashH.HandleDeleteCustomModel)
	r.Get("/api/models/disabled", dashH.HandleGetDisabledModels)
	r.Get("/api/models/inventory", dashH.HandleGetModelInventory)
	// mediaH needs the chat handler every chat-lane probe is forwarded through,
	// so it is built with chatH — not the nil-chat relay handler below, whose
	// probes would panic instead of reaching the provider.
	mediaH := media.NewMediaHandler(repo, nil, chatH)
	r.Post("/api/models/test", mediaH.HandleTestModel)
	r.Post("/api/combos/{id}/test-models", mediaH.HandleComboTestModels)
	r.Get("/api/media-providers/tts/voices", mediaH.HandleAudioVoices)
	r.Get("/api/media-providers/tts/inworld/voices", mediaH.HandleAudioVoices)
	r.Get("/api/media-providers/tts/minimax/voices", mediaH.HandleAudioVoices)
	r.Get("/api/media-providers/tts/deepgram/voices", mediaH.HandleAudioVoices)
	r.Get("/api/media-providers/tts/elevenlabs/voices", mediaH.HandleAudioVoices)
	r.Put("/api/models/disabled/{provider}", dashH.HandleSaveDisabledModels)
	r.Post("/api/models/auto-disable", dashH.HandleAutoDisableModels)
	r.Get("/api/models/health", dashH.HandleGetModelHealth)
	r.Put("/api/models/health", dashH.HandleSaveModelHealth)
	r.Get("/api/models/alias", dashH.HandleGetModelAliases)
	r.Get("/api/models/deprecations", dashH.HandleGetModelDeprecations)
	r.Post("/api/models/sync", dashH.HandleSyncProviderModels)
	r.Put("/api/models/alias", dashH.HandleSetModelAlias)
	r.Delete("/api/models/alias", dashH.HandleDeleteModelAlias)

	r.Get("/api/settings", dashH.HandleGetSettings)
	r.Put("/api/settings", dashH.HandleUpdateSettings)
	r.Patch("/api/settings", dashH.HandleUpdateSettings)
	r.Put("/settings", dashH.HandleUpdateSettings)
	r.Patch("/settings", dashH.HandleUpdateSettings)

	// Settings backup/restore + outbound proxy diagnostics (profile page)
	r.Get("/api/settings/database", dashH.HandleExportDatabase)
	r.Post("/api/settings/database", dashH.HandleImportDatabase)
	r.Get("/api/settings/database/stats", dashH.HandleGetDatabaseStats)
	r.Post("/api/settings/database/prune", dashH.HandlePruneDatabase)
	r.Post("/api/settings/database/prune-usage", dashH.HandlePruneUsageHistory)
	r.Post("/api/settings/database/vacuum", dashH.HandleVacuumDatabase)
	// Process control. The mirror of dashboard.RegisterRoutes, which is mounted
	// by tests only; a route added there alone 404s here on the real server.
	r.Post("/api/system/restart", dashH.HandleRestartGateway)
	r.Post("/api/settings/proxy-test", dashH.HandleProxyTest)
	// White-label logo upload: the file lands under DATA_DIR/uploads and
	// appLogoUrl is rewritten to the path this gateway serves it from.
	r.Post("/api/settings/logo", dashH.HandleUploadLogo)

	// Currency rates (profile page): reads live USD rates for the catalog codes
	// and stores the subset the display uses.
	r.Post("/api/settings/currency/refresh", dashH.HandleRefreshCurrencyRates)

	// Token saver testing benches & filter catalog
	r.Get("/api/tokensaver/rtk/filters", dashH.HandleGetRTKFilters)
	r.Post("/api/tokensaver/rtk/test", dashH.HandleTestRTK)
	r.Post("/api/tokensaver/caveman/test", dashH.HandleTestCaveman)

	// Headroom token-compression proxy management (dashboard parity)
	headroomH := media.NewHeadroomHandler(repo)
	r.Get("/api/headroom/status", headroomH.HandleHeadroomStatus)
	r.Post("/api/headroom/start", headroomH.HandleHeadroomStart)
	r.Post("/api/headroom/stop", headroomH.HandleHeadroomStop)
	r.Post("/api/headroom/restart", headroomH.HandleHeadroomRestart)
	r.Get("/api/headroom/extras", headroomH.HandleHeadroomExtras)
	r.Post("/api/headroom/extras", headroomH.HandleHeadroomExtras)
	r.Delete("/api/headroom/extras", headroomH.HandleHeadroomExtras)
	r.HandleFunc("/api/headroom/proxy", headroomH.HandleHeadroomProxy)
	r.HandleFunc("/api/headroom/proxy/*", headroomH.HandleHeadroomProxy)

	// Tunnel & Tailscale
	r.Get("/api/tunnel/status", dashH.HandleTunnelStatus)
	r.Post("/api/tunnel/enable", dashH.HandleTunnelEnable)
	r.Post("/api/tunnel/disable", dashH.HandleTunnelDisable)
	// The origin-repair action, registered here rather than left to
	// dashboard.RegisterRoutes: that table is mounted by tests only, so a route
	// declared in it alone answers a unit test and 404s the real server. The
	// dashboard has called this route (web/src/api/endpoints/tunnel.ts) since
	// the handler landed, so the button was answering "404 page not found" on
	// every gateway while the unit tests stayed green.
	r.Post("/api/tunnel/repair-origin", dashH.HandleTunnelRepairOrigin)
	r.Get("/api/tunnel/tailscale-check", dashH.HandleTailscaleCheck)
	r.Post("/api/tunnel/tailscale-enable", dashH.HandleTailscaleEnable)
	r.Post("/api/tunnel/tailscale-disable", dashH.HandleTailscaleDisable)

	// Single Sign-On settings checks (profile page). The browser login flows and
	// SP metadata are registered in SetupServerRouter instead: they have to be
	// reachable before a session exists.
	r.Post("/api/auth/oidc/test", ssoH.HandleOidcTest)
	r.Post("/api/auth/saml/test", ssoH.HandleSamlTest)

	// Mount OAuth routes under dashboard auth so web dashboard can initiate and exchange tokens
	oauthH := oauth.NewOAuthHandler(repo)
	mountOAuthRoutes(r, oauthH)
}

// SetupConsoleLogRoutes mounts operational log APIs behind a full dashboard
// session or local CLI token. Client API keys are intentionally rejected.
func SetupConsoleLogRoutes(r chi.Router, repo *db.Repo) {
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireConsoleLogAuth(repo))
		r.Get("/api/translator/console-logs", HandleConsoleLogsGet)
		r.Delete("/api/translator/console-logs", HandleConsoleLogsDelete)
		r.Get("/api/translator/console-logs/stream", HandleConsoleLogsStream)
		r.Get("/api/translator/console-logs/level", HandleConsoleLogsLevelGet)
		r.Put("/api/translator/console-logs/level", HandleConsoleLogsLevelPut)
	})
}

func mountOAuthRoutes(r interface {
	Get(pattern string, handlerFn http.HandlerFunc)
	Post(pattern string, handlerFn http.HandlerFunc)
}, oauthH *oauth.OAuthHandler) {
	r.Post("/api/oauth/{provider}/import", oauthH.HandleOAuthImport)
	// MiniMax Code lease auth: probe the desktop broker, then create a
	// connection that borrows the desktop app's sign-in.
	r.Get("/api/oauth/{provider}/lease-status", oauthH.HandleLeaseStatus)
	r.Post("/api/oauth/{provider}/lease-connect", oauthH.HandleLeaseConnect)
	r.Get("/api/oauth/kiro/social-authorize", oauthH.HandleOAuthKiroSocialAuthorize)
	r.Post("/api/oauth/kiro/social-exchange", oauthH.HandleOAuthKiroSocialExchange)
	r.Post("/api/oauth/kiro/import", oauthH.HandleKiroImport)
	r.Post("/api/oauth/kiro/import-cli-proxy", oauthH.HandleKiroImportCliProxy)
	r.Get("/api/oauth/kiro/auto-import", oauthH.HandleKiroAutoImport)
	r.Get("/api/oauth/commandcode/auto-import", oauthH.HandleCommandcodeAutoImport)
	r.Post("/api/oauth/kiro/api-key", oauthH.HandleKiroAPIKey)
	r.Post("/api/oauth/codex/bulk-import", oauthH.HandleOAuthCodexBulkImport)
	r.Post("/api/oauth/grok-cli/bulk-import", oauthH.HandleOAuthGrokCliBulkImport)
	r.Post("/api/oauth/freebuff/initiate", oauthH.HandleFreebuffInitiate)
	r.Post("/api/oauth/freebuff/poll", oauthH.HandleFreebuffPoll)
	r.Get("/api/oauth/freebuff/session", oauthH.HandleFreebuffSessionStatus)
	r.Post("/api/oauth/freebuff/session/switch", oauthH.HandleFreebuffSessionSwitch)
	// free-pi: GitHub device flow. initiate() refuses to call upstream unless the
	// request asserts the user accepted the consent screen, and the consent text
	// itself is served from here rather than duplicated in the SPA.
	r.Get("/api/oauth/free-pi/consent", oauthH.HandleFreePiConsent)
	r.Post("/api/oauth/free-pi/initiate", oauthH.HandleFreePiInitiate)
	r.Post("/api/oauth/free-pi/poll", oauthH.HandleFreePiPoll)
	// The dashboard equivalent of free-pi-cli's /close-other-session: a
	// deliberate user action, because the same call would also end a human's
	// running CLI session on that account.
	r.Post("/api/oauth/free-pi/session/reset", oauthH.HandleFreePiSessionReset)
	r.Get("/api/oauth/antigravity/authorize", oauthH.HandleAntigravityAuthorize)
	r.Post("/api/oauth/antigravity/exchange", oauthH.HandleAntigravityExchange)
	// agy-acp: same Google consumer OAuth client, its own connection rows.
	r.Get("/api/oauth/agy-acp/authorize", oauthH.HandleAGYACPAuthorize)
	r.Post("/api/oauth/agy-acp/exchange", oauthH.HandleAGYACPExchange)
	r.Get("/api/oauth/cline/authorize", oauthH.HandleClineAuthorize)
	r.Post("/api/oauth/cline/exchange", oauthH.HandleClineExchange)
	r.Get("/api/oauth/pkce/authorize", oauthH.HandlePKCEAuthorize)
	r.Post("/api/oauth/pkce/exchange", oauthH.HandlePKCEExchange)
	// Codex's OAuth client only accepts its registered loopback redirect URI,
	// so the callback is served by a dedicated fixed-port listener rather than
	// the dashboard's /callback page. See internal/handlers/oauth/codex_proxy.go.
	r.Get("/api/oauth/codex/start-proxy", oauthH.HandleCodexStartProxy)
	r.Get("/api/oauth/codex/poll-status", oauthH.HandleCodexPollStatus)
	r.Get("/api/oauth/codex/stop-proxy", oauthH.HandleCodexStopProxy)
	r.Get("/api/oauth/callback-result", oauthH.HandleCallbackResult)
	r.Get("/api/oauth/authcode/authorize", oauthH.HandleAuthCodeAuthorize)
	r.Post("/api/oauth/authcode/exchange", oauthH.HandleAuthCodeExchange)
	r.Get("/api/oauth/trae/authorize", oauthH.HandleTraeAuthorize)
	r.Post("/api/oauth/trae/exchange", oauthH.HandleTraeExchange)
	r.Get("/api/oauth/windsurf/authorize", oauthH.HandleWindsurfAuthorize)
	r.Post("/api/oauth/windsurf/exchange", oauthH.HandleWindsurfExchange)
	r.Get("/api/oauth/zed/authorize", oauthH.HandleZedAuthorize)
	r.Post("/api/oauth/zed/exchange", oauthH.HandleZedExchange)
	r.Get("/api/oauth/autoclaw/authorize", oauthH.HandleAutoclawAuthorize)
	r.Get("/api/oauth/autoclaw/captcha-config", oauthH.HandleAutoclawCaptchaConfig)
	r.Post("/api/oauth/autoclaw/exchange", oauthH.HandleAutoclawExchange)
	r.Post("/api/oauth/device/start", oauthH.HandleDeviceStart)
	r.Post("/api/oauth/device/poll", oauthH.HandleDevicePoll)
	r.Post("/api/oauth/cursor/import", oauthH.HandleCursorImport)
	r.Get("/api/oauth/cursor/auto-import", oauthH.HandleCursorAutoImport)
	r.Get("/api/oauth/kimchi/authorize", oauthH.HandleKimchiAuthorize)
	r.Post("/api/oauth/kimchi/exchange", oauthH.HandleKimchiExchange)
	r.Post("/api/oauth/gitlab/pat", oauthH.HandleGitlabPAT)
	r.Post("/api/oauth/iflow/cookie", oauthH.HandleIflowCookie)
	r.Get("/api/oauth/xiaomi-mimo/authorize", oauthH.HandleMimoAuthorize)
	r.Post("/api/oauth/xiaomi-mimo/exchange", oauthH.HandleMimoExchange)
}

// SetupServerRouter mounts public endpoints (/health, /api/hello) and
// API-key protected routes (all engine + admin routes) on the chi router.
//
// It returns the engine's chat handler: the one SetupRoutes built and the
// dashboard group is mounted on. The auto-ping scheduler sends its pings
// through that same instance, so a ping resolves credentials, refreshes OAuth
// and picks an executor the way real traffic does. Returning it is what keeps
// the gateway from building a second handler for the scheduler — see the
// warning on SetupRoutes about the two PersistentStores.
func SetupServerRouter(r chi.Router, repo *db.Repo, ts *TokenSaverConfig) *chat.ChatHandler {
	// Public (unauthenticated) endpoints
	healthH := func(w http.ResponseWriter, r *http.Request) {
		// The browser probes this endpoint from the dashboard's tunnel and
		// Tailscale cards (EndpointView.svelte clientPingUrl). A cross-origin
		// fetch needs CORS on the response or the probe fails on a healthy
		// gateway, so the headers are part of the contract, not decoration.
		handlerutil.WriteCORSHeaders(w)
		w.Header().Set(constants.HeaderContentType, constants.ContentTypeJSON)
		w.Write([]byte(`{"status":"ok"}`))
	}
	r.Get("/health", healthH)
	// Upstream serves the same answer under /api as well, and an older
	// dashboard build polls that path.
	r.Get("/api/health", healthH)
	// Preflights live here, not in the API-key group: an OPTIONS request never
	// carries credentials, so answering it behind RequireApiKey would 401 and
	// the browser would never send the real request. Registered per path rather
	// than as a blanket OPTIONS passthrough in the middleware, which would have
	// opened every protected route.
	corsPreflight := func(w http.ResponseWriter, r *http.Request) {
		handlerutil.WriteCORSPreflight(w)
	}
	r.Options("/health", corsPreflight)
	r.Options("/api/health", corsPreflight)
	// An Ollama client lists models before it chats, and a browser-based one
	// sends a preflight first.
	r.Options("/api/tags", corsPreflight)
	r.Options("/tags", corsPreflight)
	// Version info is public (upstream PUBLIC_API_PATHS): the Sidebar polls
	// /api/version on every dashboard page including /login, before any
	// session or API key exists.
	versionH := chat.NewChatHandler(repo, ts)
	r.Get("/version", versionH.HandleVersion)
	r.Get("/api/version", versionH.HandleVersion)
	r.Get("/api/version/status", versionH.HandleVersionStatus)
	r.Get("/api/version/check", versionH.HandleCheckUpdate)
	// Embedded Native Dashboard SPA
	webH := web.Handler()
	oauthH := oauth.NewOAuthHandler(repo)
	// Public OAuth landing page: providers redirect browsers here after login.
	// Browsers carry neither the dashboard session nor the engine API key.
	r.Get("/callback", oauthH.HandleCallbackPage)
	r.Get("/", webH.ServeHTTP)
	r.Get("/login", webH.ServeHTTP)
	// Dashboard pages require the login session when requireLogin is on; the
	// guard redirects browsers to /login (upstream dashboardGuard).
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireDashboardPage(repo))
		r.Get("/dashboard", webH.ServeHTTP)
		r.Get("/dashboard/*", webH.ServeHTTP)
	})
	r.Get("/media", webH.ServeHTTP)
	r.Get("/media-providers/*", webH.ServeHTTP)
	r.Get("/media-providers/web", webH.ServeHTTP)
	r.Get("/connections", webH.ServeHTTP)
	// Provider share link: a fragment-only URL that the dashboard SPA resolves.
	// Registered here, not under /dashboard/*, because the receiver may not have
	// a session yet — the SPA gates the write itself and preserves the fragment
	// across the login redirect. The fragment never reaches the server, so a key
	// embedded in the link is never logged.
	//
	// The pattern is "/add", not "/v1/add": RequestLogger
	// (internal/middleware/logging.go:70-77) strips a leading /v1/ from
	// req.URL.Path before the router sees it, so a "/v1/add" pattern would never
	// match. /v1/add still reaches this handler — the prefix is virtual, which
	// is why every engine route is registered twice below.
	//
	// It also must not go into SetupRoutes: that whole group is mounted inside
	// RequireApiKey (router.go:627-631), so an add route registered there would
	// answer 401 to the browser that is supposed to open it.
	r.Get("/add", webH.ServeHTTP)
	r.Get("/combos", webH.ServeHTTP)
	r.Get("/analytics", webH.ServeHTTP)
	r.Get("/terminal", webH.ServeHTTP)
	r.Get("/keys", webH.ServeHTTP)
	r.Get("/settings", webH.ServeHTTP)
	r.Get("/providers", webH.ServeHTTP)
	r.Get("/usage", webH.ServeHTTP)
	r.Get("/quota", webH.ServeHTTP)
	r.HandleFunc("/assets/*", webH.ServeHTTP)
	r.HandleFunc("/providers/*", webH.ServeHTTP)
	r.HandleFunc("/icons/*", webH.ServeHTTP)
	r.HandleFunc("/favicon.ico", webH.ServeHTTP)
	r.HandleFunc("/favicon.svg", webH.ServeHTTP)
	r.HandleFunc("/icons.svg", webH.ServeHTTP)
	r.HandleFunc("/sw.js", webH.ServeHTTP)
	r.HandleFunc("/manifest.webmanifest", webH.ServeHTTP)
	r.HandleFunc("/manifest.json", webH.ServeHTTP)
	r.HandleFunc("/api/hello", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			w.Write([]byte(`{"status":"ok","message":"hello"}`))
		}
	})
	// Dashboard login session. status/login/logout/require-login are public so
	// the login page can load before a cookie exists (upstream PUBLIC_API_PATHS).
	dashH := dashboard.NewDashboardHandler(repo, ts)
	if versionH != nil {
		dashH.SemanticCache = versionH.SemanticCache
		dashH.Resilience = versionH.Resilience
	}
	// Operator-supplied dashboard assets (the white-label logo). Behind the
	// same page gate as /dashboard/*, so an install that requires a login does
	// not serve its branding to an anonymous caller.
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireDashboardPage(repo))
		r.Get("/uploads/*", dashH.HandleServeUploads)
	})
	r.Get("/api/auth/status", dashH.HandleAuthStatus)
	r.Post("/api/auth/login", dashH.HandleAuthLogin)
	r.Post("/api/auth/logout", dashH.HandleAuthLogout)
	// First-run setup: an anonymous GET/POST pair that lets a fresh install set
	// the dashboard password from the browser. The handler itself refuses a
	// completed setup and a non-loopback peer, so the anonymity is only usable
	// before the gateway is configured.
	r.Get("/api/setup", dashH.HandleGetSetup)
	r.Post("/api/setup", dashH.HandlePostSetup)
	// Deliberately outside the admin group: this is the recovery path for an
	// operator who cannot log in, so it cannot require the session it is meant
	// to restore. The handler refuses anything but a loopback peer on the TCP
	// connection, and rejects cross-site POSTs.
	r.Post("/api/auth/reset-password", dashH.HandleResetPassword)
	// SSO browser login flows and SP metadata. Anonymous by necessity: they
	// exist precisely for the case where no session exists yet, so mounting
	// them behind RequireDashboardAuth 401'd the browser at the one moment they
	// are needed. The settings *tests* stay in the dashboard group, because
	// those are admin reads that echo the IdP configuration.
	ssoPubH := sso.NewHandler(repo)
	r.Get("/api/auth/oidc/start", ssoPubH.HandleOIDCStart)
	r.Get("/api/auth/oidc/callback", ssoPubH.HandleOIDCCallback)
	r.Get("/api/auth/saml/start", ssoPubH.HandleSAMLStart)
	r.Post("/api/auth/saml/acs", ssoPubH.HandleSAMLACS)
	r.Get("/api/auth/saml/metadata", ssoPubH.HandleSamlMetadata)
	r.Get("/api/settings/require-login", dashH.HandleRequireLogin)
	r.Get("/api/tunnel/status", dashH.HandleTunnelStatus)

	// Admin-only operations (health reset, shutdown, update) - strictly requires session cookie or CLI token.
	// Standard client API keys are rejected, matching upstream ALWAYS_PROTECTED.
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireAdminAuth())

		// Health reset endpoint — dashboard calls this via headroom proxy
		r.Post("/admin/health/reset", func(w http.ResponseWriter, r *http.Request) {
			provider := r.URL.Query().Get("provider")
			model := r.URL.Query().Get("model")
			if err := repo.ResetProviderHealth(r.Context(), provider, model); err != nil {
				handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
			w.Header().Set(constants.HeaderContentType, constants.ContentTypeJSON)
			json.MarshalWrite(w, map[string]string{"status": "ok"})
		})

		chatH := chat.NewChatHandler(repo, ts)
		r.Post("/api/version/update", chatH.HandleTriggerUpdate)
		r.Post("/api/version/auto-update", chatH.HandleToggleAutoUpdate)
		r.Post("/api/version/shutdown", HandleShutdown)

		// Profiling endpoints (pprof) — disabled by default in production for security;
		// enable explicitly via PPROF_ENABLED=true. Gated behind RequireAdminAuth
		// (issue #126) so debug surface is never exposed publicly.
		if strings.EqualFold(strings.TrimSpace(os.Getenv("PPROF_ENABLED")), "true") {
			r.HandleFunc("/debug/pprof/", pprof.Index)
			r.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
			r.HandleFunc("/debug/pprof/profile", pprof.Profile)
			r.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
			r.HandleFunc("/debug/pprof/trace", pprof.Trace)
			r.HandleFunc("/debug/pprof/*", pprof.Index)
		}
	})

	// API-key protected domain routes. The rate limiter sits after
	// RequireApiKey so it reads the per-key RPM/TPM/concurrency limits off the
	// authenticated key. Guardrails sit after both: a policy is scoped by API
	// key, and a caller the limiter already rejected must not be able to make
	// the gateway scan content either.
	// The limiter's window is a startup read: every in-memory sliding window is
	// sized against it, so changing it has to restart the gateway.
	window := time.Duration(repo.GetRateLimitDefaults().WindowSeconds) * time.Second
	rateLimiter := middleware.NewRateLimiter(window)
	// The plan tier (F-3) is resolved from the repository, so a plan change
	// applies to the next request without a restart.
	rateLimiter.SetPlanSource(repo)
	// The per-period budget (F-2) measures its spend from the same ledger the
	// Usage dashboard reads, so the ceiling and the dashboard cannot disagree
	// about what a key has spent.
	rateLimiter.SetBudgetReader(repo)
	// The fallback itself is read per request, so an operator can raise or drop
	// a global default without a restart. Only the window, which the live
	// windows already depend on, is pinned at boot. The read goes through the
	// request's settings holder, so the whole /v1 chain shares one row read.
	defaults := func(ctx context.Context) middleware.Limits {
		d := repo.RateLimitDefaultsForRequest(ctx)
		// The per-IP ceiling is read on the same call, so the limiter and the
		// key defaults can never be resolved from two different settings
		// snapshots. It is pushed even when the master switch is off: the IP
		// gate is checked against its own zero value, not against Enabled, so an
		// operator who configured only a host ceiling still gets it.
		rateLimiter.SetIPLimits(middleware.IPLimits{
			PerMinute:   d.PerIPMinute,
			PerHour:     d.PerIPHour,
			PerDay:      d.PerIPDay,
			Concurrency: d.PerIPConcurrency,
		})
		if !d.Enabled {
			return middleware.Limits{}
		}
		return middleware.Limits{RPM: d.RPM, TPM: d.TPM, Concurrency: d.Concurrency}
	}
	guardrailStore := guardrails.NewStore(repo.RawDB())
	// One switch for both taps. It reads the settings row through the request's
	// holder — one read per request shared with every other settings reader —
	// and buys an operator an off switch that does not require deleting their
	// policies.
	guardrailSwitch := guardrails.Switch(func(ctx context.Context) bool { return repo.GuardrailsEnabledForRequest(ctx) })
	var engineChatH *chat.ChatHandler
	r.Group(func(r chi.Router) {
		// Install the per-request holders before any middleware that reads:
		// one settings-row read and one guardrail policy resolution per request,
		// shared by the auth, rate-limit and guardrail middleware and every
		// failover attempt downstream. Both installs are idempotent, so the
		// chat handler's own install is a no-op.
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ctx := db.WithRequestSettings(r.Context())
				ctx = guardrails.WithResolveMemo(ctx)
				next.ServeHTTP(w, r.WithContext(ctx))
			})
		})
		r.Use(middleware.RequireApiKey(repo))
		r.Use(middleware.RequireRateLimit(rateLimiter, defaults, repo))
		r.Use(guardrails.Inbound(guardrailStore, guardrailAudit(repo), guardrailSwitch))
		engineChatH = SetupRoutes(r, repo, ts)

		fileH := batches.NewFileHandler(repo)
		batchH := batches.NewBatchHandler(repo)

		// File endpoints (OpenAI Batch API compatible)
		r.Post("/v1/files", fileH.HandleCreateFile)
		r.Post("/files", fileH.HandleCreateFile)
		r.Get("/v1/files", fileH.HandleListFiles)
		r.Get("/files", fileH.HandleListFiles)
		r.Get("/v1/files/{file_id}", fileH.HandleGetFile)
		r.Get("/files/{file_id}", fileH.HandleGetFile)
		r.Get("/v1/files/{file_id}/content", fileH.HandleGetFileContent)
		r.Get("/files/{file_id}/content", fileH.HandleGetFileContent)
		r.Delete("/v1/files/{file_id}", fileH.HandleDeleteFile)
		r.Delete("/files/{file_id}", fileH.HandleDeleteFile)

		// Batch endpoints (OpenAI Batch API compatible)
		r.Post("/v1/batches", batchH.HandleCreateBatch)
		r.Post("/batches", batchH.HandleCreateBatch)
		r.Get("/v1/batches", batchH.HandleListBatches)
		r.Get("/batches", batchH.HandleListBatches)
		r.Get("/v1/batches/{batch_id}", batchH.HandleGetBatch)
		r.Get("/batches/{batch_id}", batchH.HandleGetBatch)
		r.Post("/v1/batches/{batch_id}/cancel", batchH.HandleCancelBatch)
		r.Post("/batches/{batch_id}/cancel", batchH.HandleCancelBatch)
	})

	// The provider gate (docs/provider-limits-plan.md) reads the same limiter
	// for its per-node buckets, which the per-key middleware never touches.
	// Without this call the gate is inert on a real boot: its unit tests set
	// the field by hand, so only a booted router can tell the difference.
	engineChatH.SetRateLimiter(rateLimiter)

	// Dashboard management API: login-gated when requireLogin is on, but still
	// reachable with a valid API key or the local CLI token (upstream parity).
	// It reads the cache through the engine's chat handler: versionH was built
	// before any traffic, so the cache on that instance never fills.
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireDashboardAuth(repo))
		// The audit trail records every mutating dashboard request (plus the
		// sensitive reads it names) and serves the log itself. It reads the
		// recorder from the repo per request — the recorder starts in the boot
		// hook, after this router exists, so a nil recorder simply means
		// "auditing off" for a router built by hand in a unit test.
		r.Use(dashboard.AuditMiddleware(repo))
		SetupDashboardRoutes(r, repo, engineChatH)
		// The log itself: list, export, verify the chain, and the recorder
		// counters. Mounted in this group (not inside SetupDashboardRoutes) so
		// the endpoints are present in a production boot even though the tests
		// table RegisterRoutes mounts does not know them.
		r.Get("/api/audit", dashH.HandleAuditList)
		r.Get("/api/audit/export", dashH.HandleAuditExport)
		r.Get("/api/audit/verify", dashH.HandleAuditVerify)
		r.Get("/api/audit/status", dashH.HandleAuditStatus)
	})

	// CLI Tools status is a dashboard read: the SPA calls it with the session
	// cookie, never an LLM API key. It was registered inside SetupRoutes, which
	// is mounted under RequireApiKey, so every dashboard call 401'd and the view
	// bounced to the endpoint tab. Reachable with a session, an API key, or the
	// local CLI token — same policy as the rest of the dashboard group.
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireDashboardAuth(repo))
		r.Get("/api/cli-tools/all-statuses", media.NewCLIToolsHandler().HandleAllStatuses)
		// Hermes configuration is per-profile and writes into ~/.hermes on the
		// operator's disk, so it belongs to the dashboard group: the SPA reaches
		// it with the session cookie, never an engine API key.
		hermesH := media.NewHermesHandler()
		r.Get("/api/cli-tools/hermes-profiles", hermesH.HandleProfiles)
		r.Get("/api/cli-tools/hermes-settings", hermesH.HandleGet)
		r.Post("/api/cli-tools/hermes-settings", hermesH.HandlePost)
		r.Delete("/api/cli-tools/hermes-settings", hermesH.HandleDelete)
		// pi writes the same kind of file Hermes does — a CLI agent's own
		// config on the operator's disk — so it rides the same dashboard group.
		piH := media.NewPiHandler(repo)
		r.Get("/api/cli-tools/pi-settings", piH.HandleGet)
		r.Post("/api/cli-tools/pi-settings", piH.HandlePost)
		r.Delete("/api/cli-tools/pi-settings", piH.HandleDelete)
		// Codex CLI per-profile model selection: one
		// ~/.codex/<name>.config.toml per profile, used as `codex -p <name>`.
		// It writes into the operator's home like the handlers above.
		codexProfilesH := media.NewCodexProfilesHandler()
		r.Get("/api/cli-tools/codex-profiles", codexProfilesH.HandleProfiles)
		r.Post("/api/cli-tools/codex-profiles", codexProfilesH.HandleCreateProfile)
		r.Delete("/api/cli-tools/codex-profiles", codexProfilesH.HandleDeleteProfile)
		// The nine clientconfig adapters (claude, codex, opencode, droid,
		// crush, kilo, cline, pi, omp) each answer the same three verbs.
		// Upstream gives every client its own Next route; here one handler
		// resolves the id out of the path, so the adapter table stays the only
		// place a client is described.
		cliH := media.NewCLIToolHandler(engineChatH, repo)
		for _, id := range clientconfig.IDs() {
			// pi has its own handler above (it merges over a previously saved
			// block); skip it so the two cannot disagree about the same file.
			if id == "pi" {
				continue
			}
			route := "/api/cli-tools/" + id + "-settings"
			r.Get(route, cliH.HandleCLIToolGet)
			r.Post(route, cliH.HandleCLIToolPost)
			r.Delete(route, cliH.HandleCLIToolDelete)
		}
	})

	SetupConsoleLogRoutes(r, repo)
	return engineChatH
}
