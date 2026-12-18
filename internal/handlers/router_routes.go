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

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlers/dashboard"
	"9router/proxy/internal/handlers/media"
	"9router/proxy/internal/handlers/oauth"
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
	// The process-lives-here handler owns the cache janitor: exactly one sweep
	// goroutine per boot (see PersistentLRUStore.StartJanitor).
	chatH.StartCacheJanitor()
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

	// Debug Tracing Domain (p50/p95 latency per provider+model)
	r.Get("/debug/traces", HandleDebugTraces)
	return chatH
}
