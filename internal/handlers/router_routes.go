package handlers

// The two route surfaces this package mounts: the public /v1 API surface
// (SetupRoutes) and the dashboard /api surface (SetupDashboardRoutes).
//
// They live apart from SetupServerRouter, which only composes them. A change to
// what a client can reach on /v1 and a change to what the dashboard exposes are
// different decisions, reviewed by different people, and they no longer share a
// 1000-line file with the OAuth mount and the console-log routes.

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"9router/proxy/internal/auth"
	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlers/dashboard"
	"9router/proxy/internal/handlers/media"
	"9router/proxy/internal/handlers/oauth"
	"9router/proxy/internal/handlers/sso"
	"9router/proxy/internal/observ"
	"9router/proxy/internal/usagetracker"
)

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
	// The hosted-web loop executes model-issued search/fetch calls through the
	// very lanes a client would call. Wired here, the only place both handlers
	// exist, and left nil when construction fails so the loop degrades to a
	// tool error instead of a dead turn.
	chatH.WebSearch = mediaH.RunWebSearch
	chatH.WebFetch = mediaH.RunWebFetch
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
	// AutoClaw credits. A static segment registered before the {connectionId}
	// route for the same reason as api-keys above.
	r.Get("/api/usage/autoclaw-credits", dashH.HandleGetAutoClawCredits)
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
	// AutoClaw credits. A static segment registered before the {connectionId}
	// route for the same reason as api-keys above.
	r.Get("/api/usage/autoclaw-credits", dashH.HandleGetAutoClawCredits)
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

	// Blocked IPs blacklist management. Registered here (the real server's
	// dashboard group, under RequireDashboardAuth + always-protected gate) as
	// well as in dashboard.RegisterRoutes (tests-only): a route added to that
	// table alone 404s on a production boot.
	r.Get("/api/blocked-ips", dashH.HandleListBlockedIPs)
	r.Post("/api/blocked-ips", dashH.HandleBlockIP)
	r.Delete("/api/blocked-ips", dashH.HandleUnblockIP)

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
