package handlers

import (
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
	"9router/proxy/internal/healthz"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/shutdown"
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

func SetupConsoleLogRoutes(r chi.Router, repo *db.Repo) {
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireConsoleLogAuth(repo))
		r.Get("/api/translator/console-logs", HandleConsoleLogsGet)
		r.Delete("/api/translator/console-logs", HandleConsoleLogsDelete)
		r.Get("/api/translator/console-logs/stream", HandleConsoleLogsStream)
		r.Get("/api/translator/console-logs/level", HandleConsoleLogsLevelGet)
		r.Put("/api/translator/console-logs/level", HandleConsoleLogsLevelPut)
		r.Get("/api/translator/console-logs/export", HandleConsoleLogsExport)
		r.Get("/api/translator/console-logs/tail", HandleConsoleLogsTail)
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
	// ChatGPT (SIWC) runs the same fixed-port loopback pattern on 1456: the
	// authorize redirect is validated by OpenAI and the token exchange needs
	// the client id the callback carries. See internal/handlers/oauth/chatgpt_proxy.go.
	r.Get("/api/oauth/chatgpt/start-proxy", oauthH.HandleChatGptStartProxy)
	r.Get("/api/oauth/chatgpt/poll-status", oauthH.HandleChatGptPollStatus)
	r.Get("/api/oauth/chatgpt/stop-proxy", oauthH.HandleChatGptStopProxy)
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
	r.Get("/api/oauth/commandcode-go/authorize", oauthH.HandleCommandCodeGoAuthorize)
	r.Post("/api/oauth/commandcode-go/exchange", oauthH.HandleCommandCodeGoExchange)
	// Google AI Ultra plan: authorization code + PKCE with a DPoP-bound
	// refresh token (see internal/handlers/oauth/google_ai_plan.go).
	r.Get("/api/oauth/google-ai-plan/authorize", oauthH.HandleGoogleAiPlanAuthorize)
	r.Post("/api/oauth/google-ai-plan/exchange", oauthH.HandleGoogleAiPlanExchange)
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
		// Once the drain begins the listener is on its way out, so 200 here is
		// a lie a readiness prober acts on: OmniRoute's gracefulShutdown.ts
		// marks the server stopping before it drains, and its /healthz answers
		// 503 for the whole drain. shutdown.Fired() is the same mark on the Go
		// side — RequestStop, the updater's restart hook and main's
		// SIGINT/SIGTERM path all reach it before in-flight work is asked to
		// finish, so the 503 leads the drain rather than trailing it.
		if shutdown.Fired() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":"draining"}`))
			return
		}
		_, _ = w.Write(healthz.HealthBody())
		// The stall peak is sampled here, at the probe that would otherwise
		// never learn it: a 200 served while the process is starving is the
		// lie OmniRoute's healthzLag warning exists to name.
		healthz.ObserveSlowLag(time.Now())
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
	// Video modality bridge broker (issue #2711, OmniRoute
	// src/app/api/modality-bridge/video/extract/route.ts). Public here, but
	// the handler itself admits only a loopback peer carrying the process
	// broker token — an engine key would be the wrong gate for a broker the
	// gateway's own media lane calls, and a session cookie one a local
	// pipeline calls.
	r.Post(media.VideoBridgeExtractPath, media.NewVideoBridgeHandler().HandleVideoExtract)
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
		chatH.StartCacheJanitor()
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
		// Idempotency sits behind auth so the store key can carry the caller's
		// key id (#2835), and behind the rate limiter and guardrails so a
		// refused write is never captured as a response to replay. It stays
		// inside the outer Recoverer, so a panicking write is released and the
		// next attempt runs fresh instead of inheriting the crash.
		r.Use(middleware.Idempotency(func() time.Duration {
			s, err := repo.GetSettings()
			if err != nil || s == nil || s.IdempotencyWindowMs <= 0 {
				return middleware.DefaultIdempotencyWindow
			}
			return time.Duration(s.IdempotencyWindowMs) * time.Millisecond
		}))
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
