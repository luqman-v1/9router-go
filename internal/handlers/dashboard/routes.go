package dashboard

import (
	"context"
	"net/http"
	"sync"
	"time"

	"9router/proxy/internal/assessment"
	"9router/proxy/internal/auth"
	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/modelhealth"
	"9router/proxy/internal/observ"
	"9router/proxy/internal/resilience"
	"9router/proxy/internal/semanticcache"
	"github.com/go-chi/chi/v5"
)

// trustEventSinkTimeout bounds the best-effort login-fail event write: it
// runs without a request context, so a wedged store delays the login response
// by at most this.
const trustEventSinkTimeout = 2 * time.Second

// Default probe URLs for proxy pool health checks.
const (
	DefaultPrimaryProbeURL   = "https://www.google.com/generate_204"
	DefaultSecondaryProbeURL = "https://cloudflare.com/cdn-cgi/trace"
)

// DashboardHandler handles dashboard REST API endpoints.
type DashboardHandler struct {
	Repo              *db.Repo
	PrimaryProbeURL   string
	SecondaryProbeURL string
	TokenSaver        *shared.TokenSaverConfig
	SemanticCache     *semanticcache.Cache
	// Resilience is the provider-level admission control the data plane
	// consults. Held here so the dashboard reports the same layer a request was
	// judged against rather than a second estimate that can drift from it. Nil
	// when the handler was built outside a boot (tests, tooling).
	Resilience *resilience.Controller
	// Limiter is the process-wide rate limiter, shared with the data plane so the
	// dashboard reports the same provider windows the dispatch gate enforces. It
	// is optional: a handler built outside a boot (tests, tooling) has none, and
	// the live usage fields then read zero rather than being invented.
	Limiter *middleware.RateLimiter
	// jailbreakImport fetches prompt collections from GitHub for the preset
	// library. Nil means the production importer; a test points it at an
	// httptest server.
	jailbreakImport *jailbreakImporter
	// jailbreakSync is the preset auto-sync worker: the standing subscription
	// version of the GitHub import. Optional for the same reason Limiter and
	// ModelHealth are — a handler built outside a boot has none, and the sync
	// endpoints answer "not configured" rather than panicking. It is read per
	// request because the router is built before the app's OnStart hook starts
	// the worker.
	jailbreakSync *jailbreakSync
	// ModelHealth is the automatic model-health loop. It is optional for the
	// same reason Limiter is: a handler built outside a boot has none, and the
	// operator-action recording the disabled-models write performs is skipped
	// rather than invented. Wiring it matters — without it a model the operator
	// re-enables stays marked scheduler-owned, so the loop either refuses to
	// disable it again or silently re-enables it on the next good probe.
	//
	// It is read per request rather than snapshotted: the router is built
	// before the app's OnStart hook starts the scheduler, so a handler that
	// captured the loop at construction would hold nil in production and
	// record nothing.
	ModelHealth *modelhealth.Loop
	// ChatH is the engine's chat handler: the one SetupRoutes built and the
	// data plane serves. The playground forwards its synthetic request to it
	// (dashboard/playground.go) so the turn takes the production dispatch path
	// instead of a parallel one. Nil when the handler was built outside a
	// boot — the playground endpoint then answers 503 rather than panicking.
	ChatH *chat.ChatHandler
	// assessDispatch is the assessment probe transport (dashboard/assess.go).
	// Production builds one from ChatH on the fly; a test installs a canned
	// transport here so no upstream is dialled.
	assessDispatch assessment.ProbeDispatch

	// monitoringMu guards the short-TTL snapshot behind GET /api/monitoring.
	// Per-handler, not global: a test builds its own handler and inherits a
	// cold cache.
	monitoringMu   sync.Mutex
	monitoringSnap *monitoringPayload
	monitoringAt   time.Time
	// monitoringNow is the cache clock; a test overrides it to prove the TTL
	// without sleeping. Nil means wall time.
	monitoringNow func() time.Time
}

func NewDashboardHandler(repo *db.Repo, ts ...*shared.TokenSaverConfig) *DashboardHandler {
	h := &DashboardHandler{
		Repo:              repo,
		PrimaryProbeURL:   DefaultPrimaryProbeURL,
		SecondaryProbeURL: DefaultSecondaryProbeURL,
	}
	if len(ts) > 0 && ts[0] != nil {
		h.TokenSaver = ts[0]
	}
	// Trust-inbox producer wiring (issue #2664): the dashboard login handler
	// owns the only production RecordLoginFail call sites, so the sink is
	// wired to this handler's repo here. Best-effort by contract: the repo
	// wrapper swallows errors, and the bounded context caps a wedged store
	// at trustEventSinkTimeout instead of stalling the login response.
	if repo != nil {
		auth.SetLoginFailSink(func(ip string, fails int) {
			ctx, cancel := context.WithTimeout(context.Background(), trustEventSinkTimeout)
			defer cancel()
			repo.RecordRepeatedFailedSignins(ctx, ip, fails)
		})
	}
	// The preset auto-sync worker is resolved per request rather than stored
	// (see syncStore): the loop is started once for the process by
	// StartJailbreakSync, and a handler built outside a boot still answers the
	// source endpoints by opening a store over the same repository.
	return h
}

// refreshSessionEpoch reinstalls the in-memory revocation state from the stored
// settings, the way boot does. Every handler that writes a password outside
// `changeDashboardPassword` — the reset that clears the hash, the setup wizard
// that writes the first one — must call this, or a token captured before the
// write keeps verifying against the stale fingerprint until a restart.
func (h *DashboardHandler) refreshSessionEpoch() {
	auth.LoadSessionEpoch(h.Repo)
}

// SetJailbreakSync installs the running worker behind the sync endpoints. The
// app calls it from OnStart, after the database is up and before the server
// accepts traffic, so a "Sync now" press on a freshly booted gateway reaches a
// live worker rather than a handler with no loop behind it.
func (h *DashboardHandler) SetJailbreakSync(s *jailbreakSync) {
	if h == nil || s == nil {
		return
	}
	h.jailbreakSync = s
}

// importer returns the configured GitHub importer, or the production one.
func (h *DashboardHandler) importer() *jailbreakImporter {
	if h.jailbreakImport != nil {
		return h.jailbreakImport
	}
	return defaultJailbreakImporter
}

// getURLParam retrieves a route parameter from Chi URLParam or standard PathValue.
func getURLParam(r *http.Request, key string) string {
	if v := chi.URLParam(r, key); v != "" {
		return v
	}
	if key == "key" {
		if v := chi.URLParam(r, "*"); v != "" {
			return v
		}
	}
	return r.PathValue(key)
}

// RegisterRoutes registers all dashboard REST endpoints under /api on the router.
func RegisterRoutes(r chi.Router, h *DashboardHandler) {
	r.Route("/api", func(r chi.Router) {
		// Connections
		r.Get("/connections", h.HandleGetConnections)
		// Credential expiration registry (issue #2679): per-connection expiry
		// rows plus the aggregate counts a header badge shows.
		r.Get("/connections/expiration", h.HandleGetConnectionExpirations)
		r.Post("/connections", h.HandleCreateConnection)
		r.Put("/connections/{id}", h.HandleUpdateConnection)
		r.Put("/providers/{id}", h.HandleUpdateConnection)
		r.Delete("/connections/{id}", h.HandleDeleteConnection)
		r.Delete("/providers/{id}", h.HandleDeleteConnection)
		r.Post("/connections/{id}/test", h.HandleTestConnection)
		r.Post("/providers/{id}/test", h.HandleTestConnection)
		r.Get("/providers/{id}/models", h.HandleGetConnectionModels)
		r.Get("/providers/{id}/export-keys", h.HandleExportProviderKeys)
		// Bulk removal for the rows the import path writes; the single-row form
		// stays at DELETE /models/custom/{key}.
		r.Delete("/providers/{id}/models", h.HandleDeleteProviderModels)
		r.Get("/providers/{id}/overrides", h.HandleGetProviderOverrides)
		r.Put("/providers/{id}/overrides", h.HandleSaveProviderOverrides)
		// Per-model capability overrides (model editor). The model segment is
		// percent-encoded because an id carries slashes and colons.
		r.Get("/providers/{id}/models/{model}/caps", h.HandleGetModelCapsOverride)
		r.Put("/providers/{id}/models/{model}/caps", h.HandleSaveModelCapsOverride)
		r.Post("/providers/validate", h.HandleValidateProvider)
		// The provider registry is the single source of truth for the dashboard's
		// catalog (category, icon, colour, auth type, service kinds), so the SPA
		// fetches it instead of shipping a second copy that can drift.
		r.Get("/providers/catalog", h.HandleGetProviderCatalog)

		// Provider Nodes (Custom Endpoints)
		r.Get("/provider-nodes", h.HandleGetProviderNodes)
		r.Post(AvailabilityRoutePath, h.HandleCheckProviderNodeAvailability)
		r.Post("/provider-nodes", h.HandleCreateProviderNode)
		r.Put("/provider-nodes/{id}", h.HandleUpdateProviderNode)
		r.Post("/provider-nodes/validate", h.HandleValidateProviderNode)
		r.Delete("/provider-nodes/{id}", h.HandleDeleteProviderNode)
		// Per-node capacity limits (docs/provider-limits-plan.md). The GET list
		// above carries them too; these two write the policy and lift a spent
		// token quota without touching the history the analytics reads.
		r.Put("/provider-nodes/{id}/limits", h.HandleUpdateProviderNodeLimits)
		r.Post("/provider-nodes/{id}/quota/reset", h.HandleResetProviderNodeQuota)

		// Combos
		r.Get("/combos", h.HandleGetCombos)
		r.Post("/combos", h.HandleCreateCombo)
		// Prompt template library (issue #2706): the templates the chat lane
		// expands through template://<slug>. Static /prompts/segments come
		// before any parameterised sibling that could shadow them.
		r.Get("/prompts", h.HandleGetPromptTemplates)
		r.Post("/prompts", h.HandleSavePromptTemplate)
		r.Get("/prompts/{slug}", h.HandleGetPromptTemplateVersions)
		r.Post("/prompts/{slug}/rollback", h.HandleRollbackPromptTemplate)
		// Variants: variant-based prompt injection. The combo each variant
		// resolves through is generated by POST /variants and kept in sync
		// by every write, so a variant never drifts from the combo it owns.
		r.Post("/variants", h.HandleCreateVariant)
		r.Put("/variants/{name}", h.HandleUpdateVariant)
		r.Delete("/variants/{name}", h.HandleDeleteVariant)
		r.Post("/combos/auto-free", h.HandleAutoFreeCombo)
		r.Post("/combos/auto-family", h.HandleAutoFamilyCombos)
		r.Get("/combos/presets", h.HandleGetComboPresets)
		r.Post("/combos/presets", h.HandleCreateComboPresets)
		r.Put("/combos/{id}", h.HandleUpdateCombo)
		// Smart select combo: dry-run a rule list, and apply every combo's rules
		// on demand. The automatic half runs on each model write.
		r.Post("/combos/reconcile", h.HandleReconcileSmartCombos)
		r.Post("/combos/{id}/smart/preview", h.HandleComboSmartPreview)
		r.Post("/combos/{id}/smart/load", h.HandleComboSmartLoad)
		r.Get("/models/meta", h.HandleGetModelMeta)
		// Playground: one chat turn from the dashboard through the engine's own
		// dispatch (dashboard/playground.go).
		r.Post("/playground/chat", h.HandlePlaygroundChat)
		// Eval runner: golden-set suites (issue #2682). Builtin suites ship
		// with the binary; custom suites persist in eval_suites/eval_cases and
		// a run's verdicts in eval_runs. Each case is one chat turn through the
		// engine's own dispatch (dashboard/evals.go).
		r.Get("/evals", h.HandleGetEvals)
		r.Post("/evals/run", h.HandleRunEvalSuite)
		r.Get("/evals/suites/{id}", h.HandleGetEvalSuite)
		r.Post("/evals/suites", h.HandleSaveEvalSuite)
		r.Delete("/evals/suites/{id}", h.HandleDeleteEvalSuite)
		r.Delete("/combos/{id}", h.HandleDeleteCombo)

		// Proxy Pools
		r.Get("/proxy-pools", h.HandleGetProxyPools)
		r.Post("/proxy-pools", h.HandleCreateProxyPool)
		r.Put("/proxy-pools/{id}", h.HandleUpdateProxyPool)
		r.Delete("/proxy-pools/{id}", h.HandleDeleteProxyPool)
		r.Post("/proxy-pools/{id}/test", h.HandleTestProxyPool)
		// Test All: one background pass over every pool (bounded concurrency),
		// with its progress read back from the same static path. The static
		// segment wins over {id} in chi, so it cannot be shadowed by the
		// parameterised pool routes above.
		r.Post("/proxy-pools/test-all", h.HandleTestAllProxyPools)
		r.Get("/proxy-pools/test-all", h.HandleGetProxyPoolHealthJob)

		// API Keys
		r.Get("/keys", h.HandleGetApiKeys)
		r.Post("/keys", h.HandleCreateApiKey)
		// Idempotent import (#1557). The static segment has to be registered
		// before the parameterised /keys/{id} routes below, which would
		// otherwise read "import" as an id.
		r.Post("/keys/import", h.HandleImportApiKey)
		// Bulk delete (#2659). Registered with the other static segment before
		// the parameterised /keys/{id} below, which would otherwise read
		// "bulk" as an id and delete nothing while answering ok.
		r.Delete("/keys/bulk", h.HandleBulkDeleteApiKeys)
		r.Delete("/keys/{id}", h.HandleDeleteApiKey)
		r.Put("/keys/{id}/toggle", h.HandleToggleApiKey)
		r.Post("/keys/{id}/rotate", h.HandleRotateApiKey)
		r.Get("/keys/{id}/models", h.HandleGetApiKeyModels)
		r.Put("/keys/{id}/models", h.HandleSetApiKeyModels)
		r.Get("/keys/{id}/budget", h.HandleGetApiKeyBudget)
		r.Put("/keys/{id}", h.HandleUpdateApiKey)

		// F-3 Plans: reusable policy templates the keys inherit from.
		r.Get("/plans", h.HandleListPlans)
		r.Post("/plans", h.HandleCreatePlan)
		r.Get("/plans/{id}", h.HandleGetPlan)
		r.Put("/plans/{id}", h.HandleUpdatePlan)
		r.Delete("/plans/{id}", h.HandleDeletePlan)
		r.Get("/plans/{id}/keys", h.HandlePlanKeys)

		// Teams: shared spend budgets over member keys, with per-key billing
		// history (issue #2676). Members and the assignment write ride under the
		// team; the billing-history read rides under the key it belongs to.
		r.Get("/teams", h.HandleListTeams)
		r.Post("/teams", h.HandleCreateTeam)
		r.Get("/teams/{id}", h.HandleGetTeam)
		r.Patch("/teams/{id}", h.HandleUpdateTeam)
		r.Delete("/teams/{id}", h.HandleArchiveTeam)
		r.Get("/teams/{id}/members", h.HandleListTeamMembers)
		r.Put("/teams/{id}/members", h.HandleAssignTeamMember)
		r.Delete("/teams/{id}/members", h.HandleUnassignTeamMember)
		r.Get("/teams/{id}/budget", h.HandleGetTeamBudget)
		r.Get("/keys/{id}/billing-history", h.HandleGetApiKeyBillingHistory)
		// Model access groups (#2717): named pattern sets an API key's
		// allowlist references as group:<name>; membership resolves at
		// request time, so editing a group re-scopes every key holding it.
		r.Get("/model-groups", h.HandleListModelGroups)
		r.Put("/model-groups/{name}", h.HandleSetModelGroup)
		r.Delete("/model-groups/{name}", h.HandleDeleteModelGroup)
		// Key Templates (#2707): named snapshots of one key's policy, taken
		// from a live key or a submitted policy body. Static /preview before
		// any parameterised sibling, same rule as /keys/import.
		r.Get("/key-templates", h.HandleListKeyTemplates)
		r.Post("/key-templates", h.HandleCreateKeyTemplate)
		r.Post("/key-templates/preview", h.HandlePreviewKeyTemplate)

		// F-5 Credential vault: status and master-key rotation.
		r.Get("/vault/status", h.HandleGetVaultStatus)
		r.Post("/vault/rotate", h.HandleRotateVault)
		r.Get("/metrics", observ.Handler().ServeHTTP)

		// Guardrails: policy CRUD and the audit log.
		r.Get("/guardrails/policies", h.HandleGetGuardrailPolicies)
		r.Post("/guardrails/policies", h.HandleCreateGuardrailPolicy)
		r.Put("/guardrails/policies/{id}", h.HandleUpdateGuardrailPolicy)
		r.Delete("/guardrails/policies/{id}", h.HandleDeleteGuardrailPolicy)
		r.Get("/guardrails/logs", h.HandleListGuardrailLogs)
		r.Get("/guardrails/stats", h.HandleGuardrailStats)

		// Jailbreak: agent prompt presets library; per-model preset binding.
		r.Get("/jailbreak", h.HandleGetJailbreak)
		r.Put("/jailbreak", h.HandlePutJailbreak)
		// Agent-skills discovery: live GitHub search plus a curated list.
		r.Get("/skills/search", h.HandleSkillsSearch)
		r.Get("/skills/featured", h.HandleSkillsFeatured)
		r.Get("/jailbreak/presets", h.HandleListJailbreakPresets)
		r.Put("/jailbreak/presets", h.HandlePutJailbreakPreset)
		r.Delete("/jailbreak/presets/{id}", h.HandleDeleteJailbreakPreset)
		r.Post("/jailbreak/presets/{id}/duplicate", h.HandleDuplicateJailbreakPreset)
		r.Get("/jailbreak/models", h.HandleListJailbreakModels)
		r.Get("/jailbreak/models/catalog", h.HandleJailbreakModelCatalog)
		r.Put("/jailbreak/models", h.HandleSetJailbreakModel)
		r.Put("/jailbreak/keys/model", h.HandleSetJailbreakKeyModel)
		r.Delete("/jailbreak/keys/model", h.HandleDeleteJailbreakKeyModel)
		r.Get("/jailbreak/keys/bindings", h.HandleListJailbreakKeyBindings)
		r.Delete("/jailbreak/models", h.HandleDeleteJailbreakModel)
		r.Get("/jailbreak/excludes", h.HandleGetJailbreakExcludes)
		r.Put("/jailbreak/excludes", h.HandlePutJailbreakExcludes)
		r.Post("/jailbreak/import", h.HandleImportJailbreak)
		r.Post("/jailbreak/resolve", h.HandleExplainJailbreak)
		r.Get("/jailbreak/usage", h.HandleJailbreakUsage)
		r.Post("/jailbreak/preview", h.HandlePreviewJailbreak)
		r.Put("/jailbreak/presets/order", h.HandleReorderJailbreakPresets)
		r.Post("/jailbreak/presets/upload", h.HandleUploadJailbreakPreset)
		r.Get("/jailbreak/sync/sources", h.HandleListJailbreakSyncSources)
		r.Put("/jailbreak/sync/sources", h.HandleSaveJailbreakSyncSources)
		r.Post("/jailbreak/sync/run", h.HandleRunJailbreakSync)
		r.Get("/jailbreak/github", h.HandleGetJailbreakGithub)
		r.Put("/jailbreak/github/token", h.HandleSaveJailbreakGithubToken)

		// Blocked IPs
		r.Get("/blocked-ips", h.HandleListBlockedIPs)
		r.Post("/blocked-ips", h.HandleBlockIP)
		r.Delete("/blocked-ips", h.HandleUnblockIP)

		// Spam ranking (issue #2661): windowed per-IP ranking, the recent
		// per-request capture log, and the blocklist in one read.
		r.Get("/spam-ranking", h.HandleGetSpamRanking)

		// Security: live login lockouts and the per-IP unlock.
		r.Get("/security/lockouts", h.HandleListLoginLockouts)
		r.Post("/security/lockouts", h.HandleUnlockLoginLockout)

		// Trust inbox (issue #2664): the durable notification list the
		// dashboard bell reads. Static /notifications, registered before any
		// parameterised sibling for the usual chi reason.
		r.Get("/notifications", h.HandleGetNotifications)
		r.Post("/notifications", h.HandleNotificationActions)

		// TOTP second factor for dashboard login (issue #2663).
		r.Get("/auth/totp", h.HandleAuthTotpGet)
		r.Post("/auth/totp", h.HandleAuthTotpPost)

		// Models
		r.Get("/models/custom", h.HandleGetCustomModels)
		r.Get("/models/caps", h.HandleGetModelCaps)
		r.Post("/models/custom", h.HandleSaveCustomModel)
		r.Delete("/models/custom/{key}", h.HandleDeleteCustomModel)
		r.Delete("/models/custom/*", h.HandleDeleteCustomModel)
		r.Get("/models/disabled", h.HandleGetDisabledModels)
		r.Put("/models/disabled/{provider}", h.HandleSaveDisabledModels)
		r.Get("/models/inventory", h.HandleGetModelInventory)
		r.Get("/models/routable", h.HandleGetRoutableModels)
		r.Get("/models/route-check", h.HandleCheckModelRoute)
		r.Post("/models/auto-disable", h.HandleAutoDisableModels)
		r.Get("/models/health", h.HandleGetModelHealth)
		r.Put("/models/health", h.HandleSaveModelHealth)

		// Monitoring: the operator system-status summary (names + numbers
		// only, 5s snapshot).
		r.Get("/monitoring", h.HandleGetMonitoring)

		// Background job registry (issue #2708): the registered periodic jobs
		// and each one's last run. Registered in SetupDashboardRoutes too —
		// this table is mounted by tests only; a route added here alone 404s
		// on the real server.
		r.Get("/jobs", h.HandleGetJobs)

		// Model intelligence (issue #2678): sync status/trigger/clear and
		// the operator override CRUD. Registered in SetupDashboardRoutes
		// too — this table is mounted by tests only; a route added here
		// alone 404s on the real server.
		r.Get("/intelligence/sync", h.HandleGetIntelligenceSync)
		r.Post("/intelligence/sync", h.HandlePostIntelligenceSync)
		r.Delete("/intelligence/sync", h.HandleDeleteIntelligenceSync)
		r.Get("/intelligence/overrides", h.HandleListIntelligenceOverrides)
		r.Post("/intelligence/overrides", h.HandleSetIntelligenceOverride)
		r.Delete("/intelligence/overrides", h.HandleDeleteIntelligenceOverride)

		// Agent-session usage aggregation (issue #2710): the per-session
		// usage listing behind the usage dashboard's drill-down. Registered
		// in SetupDashboardRoutes too — this table is mounted by tests only;
		// a route added here alone 404s on the real server.
		r.Get("/agent-sessions", h.HandleGetAgentSessions)

		// Connection assessment engine (issue #2683): POST runs one
		// probe/categorize/self-heal sweep, GET reads the stored verdicts.
		// Registered in SetupDashboardRoutes too — this table is mounted by
		// tests only; a route added here alone 404s on the real server.
		r.Post("/assess", h.HandleAssess)
		r.Get("/assess", h.HandleGetAssessments)

		// Settings
		r.Get("/settings", h.HandleGetSettings)
		r.Put("/settings", h.HandleUpdateSettings)
		r.Get("/settings/webhook-events", h.HandleGetWebhookEvents)
		r.Post("/settings/webhook-events", h.HandleUpdateWebhookEvents)
		r.Get("/settings/database", h.HandleExportDatabase)
		r.Post("/settings/database", h.HandleImportDatabase)
		r.Get("/settings/database/stats", h.HandleGetDatabaseStats)
		r.Post("/settings/database/prune", h.HandlePruneDatabase)
		r.Post("/settings/database/prune-usage", h.HandlePruneUsageHistory)
		r.Post("/settings/database/vacuum", h.HandleVacuumDatabase)
		// Process control. Registered here and in SetupDashboardRoutes: this
		// table is mounted by tests only, so a route added here alone 404s on
		// the real server.
		r.Post("/system/restart", h.HandleRestartGateway)
		r.Post("/settings/proxy-test", h.HandleProxyTest)
		// White-label logo upload: the file lands under DATA_DIR/uploads and
		// appLogoUrl is rewritten to the path this gateway serves it from.
		r.Post("/settings/logo", h.HandleUploadLogo)
		r.Post("/settings/currency/refresh", h.HandleRefreshCurrencyRates)

		// Token Saver Testing Benches
		r.Post("/tokensaver/rtk/test", h.HandleTestRTK)
		r.Post("/tokensaver/caveman/test", h.HandleTestCaveman)

		// Tunnel & Tailscale
		r.Get("/tunnel/status", h.HandleTunnelStatus)
		r.Post("/tunnel/enable", h.HandleTunnelEnable)
		r.Post("/tunnel/disable", h.HandleTunnelDisable)
		// Rewrites the tunnel's ingress rule to point at this gateway's own
		// origin. Separate from enable: an operator who moved the gateway to a
		// new port needs the rule fixed without tearing the tunnel down.
		r.Post("/tunnel/repair-origin", h.HandleTunnelRepairOrigin)
		r.Get("/tunnel/tailscale-check", h.HandleTailscaleCheck)
		r.Post("/tunnel/tailscale-enable", h.HandleTailscaleEnable)
		r.Post("/tunnel/tailscale-disable", h.HandleTailscaleDisable)
		// Qoder daily-credit check-in state (read-only).
		r.Get("/qoder/checkins", h.HandleGetQoderCheckins)
		r.Get("/minimax/checkins", h.HandleGetMiniMaxCheckins)
		r.Post("/minimax/checkins/{connectionId}", h.HandleMiniMaxCheckinNow)
		r.Get("/autoclaw/checkins", h.HandleGetAutoClawCheckins)
		r.Post("/autoclaw/checkins/{connectionId}", h.HandleAutoClawCheckinNow)
		// Usage & Quotas
		r.Get("/usage/providers", h.HandleGetUsageProviders)
		// Usage per client API key. Registered before the {connectionId}
		// route: chi matches in order, so a route added after it would be
		// read as a connection id.
		r.Get("/usage/api-keys", h.HandleGetUsageByAPIKey)
		// AutoClaw credits. A static segment registered before the
		// {connectionId} route for the same reason as api-keys above.
		r.Get("/usage/autoclaw-credits", h.HandleGetAutoClawCredits)
		// Per-run cost rows (#2712): the exact per-call cost rows a client
		// run tag spent. Registered in SetupDashboardRoutes too — this table
		// is mounted by tests only; a route added here alone 404s on the
		// real server.
		r.Get("/usage/by-run", h.HandleUsageByRun)
		r.Get("/usage/{connectionId}", h.HandleGetConnectionUsage)
		// Codex reset credits. These sit one segment deeper than the
		// per-connection usage route, so chi matches them without the static
		// before-parameter ordering that /usage/providers needs.
		r.Get("/usage/{connectionId}/reset-credits", h.HandleListCodexResetCredits)
		r.Post("/usage/{connectionId}/reset-credits/consume", h.HandleConsumeCodexResetCredit)

		// GLM Reset Cards (Z.ai international). Only for provider == "glm".
		r.Get("/usage/{connectionId}/glm-reset-cards", h.HandleGetGLMResetCards)
		r.Post("/usage/{connectionId}/glm-reset-cards", h.HandleRedeemGLMResetCard)
		r.Get("/usage/{connectionId}/zcode-claim", h.HandleGetZcodeClaimable)
		r.Post("/usage/{connectionId}/zcode-claim", h.HandleClaimZcodePlan)

		// Claude reset credits (cedar_ember grants).
		r.Get("/usage/{connectionId}/claude-reset-credits", h.HandleListClaudeResetCredits)
		r.Post("/usage/{connectionId}/claude-reset-credits/consume", h.HandleConsumeClaudeResetCredit)

		// Cache Analytics & Management
		r.Get("/resilience", h.HandleGetResilience)
		r.Post("/resilience/reset", h.HandleResetResilience)

		// Routing decision explain (#2709) — mirrors the real server's
		// /api/routing/decisions/{requestId} registration.
		r.Get("/routing/decisions/{requestId}", h.HandleRouteDecision)

		// Per-model circuit breaker (one provider/model pair, distinct from the
		// provider breaker above). Static before the parameterised reset so a
		// request to reset everything is not read as a reset of the model named
		// "reset".
		r.Get("/model-breakers", h.HandleGetModelBreakers)
		r.Post("/model-breakers/reset", h.HandleResetAllModelBreakers)
		r.Post("/model-breakers/{provider}/{model}/reset", h.HandleResetModelBreaker)
		r.Get("/cache", h.HandleGetCache)
		r.Delete("/cache", h.HandleDeleteCache)
		r.Get("/cache/entries", h.HandleGetCacheEntries)
		r.Delete("/cache/entries", h.HandleDeleteCacheEntry)
		r.Post("/cache/semantic/invalidate", h.HandleInvalidateSemanticCache)

		// Compression Analytics
		r.Get("/analytics/compression", h.HandleGetCompressionAnalytics)
	})
	// Operator-supplied dashboard assets (the white-label logo). Registered
	// here as well as in SetupServerRouter because that table is mounted by
	// tests only: a route added there alone is reachable in a unit test and
	// 404s on the real server, which is how the upload half was nearly
	// shipped. The page gate that guards it in production is applied by
	// SetupServerRouter, not here — the test router has no session to present.
	r.Get("/uploads/*", h.HandleServeUploads)
}
