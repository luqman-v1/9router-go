package app

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"go.uber.org/fx"

	"9router/proxy/internal/acp/agy"
	"9router/proxy/internal/config"
	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlers/dashboard"
	"9router/proxy/internal/headroom"
	"9router/proxy/internal/healthz"
	"9router/proxy/internal/minimaxcheckin"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy/executor"
	"9router/proxy/internal/proxy/oauth"
	"9router/proxy/internal/qodercheckin"
	"9router/proxy/internal/schedule"
	"9router/proxy/internal/shutdown"
	"9router/proxy/internal/updater"
	"9router/proxy/internal/uptime"
	"9router/proxy/internal/webhook"
)

// ServerModule provides *http.Server and manages its lifecycle and background tasks.
var ServerModule = fx.Module("server",
	fx.Provide(
		ProvideServer,
	),
	fx.Invoke(
		func(*http.Server) {},
	),
)

// ServerParams defines inputs for constructing the HTTP server and lifecycle hooks.
type ServerParams struct {
	fx.In

	Lifecycle fx.Lifecycle
	Config    *config.Config
	Repo      *db.Repo
	Handler   http.Handler
	CLIParams CLIParams
	// ChatHandler is the engine's chat handler. The auto-ping scheduler sends
	// its pings through it, so a ping uses the same credential resolution and
	// the same provider executors as real traffic. It is optional: a server
	// built without one (the tests) simply runs no ping loop.
	//
	// It is the SAME instance the routes are mounted on — the one
	// handlers.SetupServerRouter returns — not a second one built here. A second
	// chat handler is a second PersistentStore over the same SQLite file with
	// its own in-memory LRU, so the dashboard would report zero entries while
	// the engine served hits.
	ChatHandler *chat.ChatHandler `optional:"true"`
}

// Server timeouts are fixed rather than configurable on purpose: the values
// below bound how long one client can hold one connection, so making them
// tunable would put a Slowloris knob in reach of anyone who edits .env.
const (
	// serverReadHeaderTimeout caps how long a client may take to finish
	// sending request headers. Same value as the OAuth callback listener in
	// internal/proxy/oauth/codex_proxy.go.
	serverReadHeaderTimeout = 10 * time.Second
	// serverIdleTimeout closes keep-alive connections with no request in
	// flight. It does not apply while a request is being served, so SSE and
	// WebSocket streams run to their natural end.
	serverIdleTimeout = 120 * time.Second
	// serverMaxHeaderBytes states the header limit the gateway intends.
	// It does not close a hole: net/http falls back to
	// http.DefaultMaxHeaderBytes (1 MiB) when this is zero, so the enforced
	// value is the same either way. Pinning it keeps the limit a decision
	// here rather than a stdlib default this repo never reviewed.
	serverMaxHeaderBytes = 1 << 20
)

// ProvideServer creates *http.Server and registers lifecycle hooks.
func ProvideServer(p ServerParams) *http.Server {
	var addr string
	if p.Config.Host != "" {
		addr = net.JoinHostPort(p.Config.Host, strconv.Itoa(p.Config.Port))
	} else {
		addr = fmt.Sprintf(":%d", p.Config.Port)
	}
	server := &http.Server{
		Addr:    addr,
		Handler: p.Handler,
		// WriteTimeout stays unset on purpose: internal/proxy/stall.go lets an
		// SSE stream idle for DefaultStallTimeout (6 minutes), and a write
		// deadline would sever those streams mid-response.
		ReadHeaderTimeout: serverReadHeaderTimeout,
		IdleTimeout:       serverIdleTimeout,
		MaxHeaderBytes:    serverMaxHeaderBytes,
	}
	// stopAudit is set in OnStart (the audit trail starts only once the
	// database is up) and called in OnStop, after the HTTP server has
	// stopped, so the requests that were just served still drain into the
	// log.
	var stopAudit func()

	p.Lifecycle.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			autoUpdate := p.CLIParams.AutoUpdate
			if !autoUpdate && p.Repo != nil {
				if settings, sErr := p.Repo.GetSettings(); sErr == nil && settings != nil {
					autoUpdate = settings.AutoUpdate
				}
			}
			updater.StartBackgroundCheck(shutdown.Context(), autoUpdate)
			log.Printf("[config] auto-update enabled=%v", autoUpdate)

			catalogPath := filepath.Join(filepath.Dir(p.Config.DatabasePath), "model-catalog.json")
			providers.StartBackgroundCatalogSync(shutdown.Context(), nil, catalogPath)
			// Per-model capability overrides: the same install pattern as the
			// synced catalog, because internal/providers must stay DB-free.
			// Until this runs, capability resolution is detection alone.
			installModelCapsOverrideLoader(p.Repo)
			// The preset library's auto-sync: one pass shortly after boot, then
			// hourly, over the GitHub collections the operator follows. It is
			// one worker per process, shared by the endpoints and this loop, so
			// a "Sync now" press and the periodic pass cannot overlap.
			dashboard.StartJailbreakSync(p.Repo, shutdown.Context())
			oauth.StartBackgroundRefresh(shutdown.Context(), p.Repo)
			// Claim Qoder daily credits on boot and every 30 minutes.
			startQoderCheckin(shutdown.Context(), p.Repo, config.ResolveDataDir())
			// Claim MiniMax Code daily check-in credits on the same cadence.
			startMiniMaxCheckin(shutdown.Context(), p.Repo, config.ResolveDataDir())
			// AutoClaw has no background loop by design: its daily claim is
			// operator-triggered from the Quota Tracker (POST
			// /api/autoclaw/checkins/{connectionId}), so no client polling
			// pattern a WAF could flag as bot traffic accumulates here.
			db.StartRetentionLoop(shutdown.Context(), p.Repo, db.DefaultRequestDetailRetention)
			// Daily live-catalog refresh: /v1/models never fetches, so this is
			// what keeps the persisted catalogs current (dashboard sync button
			// is the other, on-demand entry point).
			chat.StartBackgroundLiveCatalogRefresh(shutdown.Context(), p.Repo)
			// The Gemini Web session cookie is renewed by the site every few
			// minutes, and the renewed value is what keeps a signed-in
			// account reaching the models it pays for. Without this loop the
			// credential has to be pasted again every few minutes.
			executor.StartGeminiWebRotation(shutdown.Context(), p.Repo)
			startAutoPingScheduler(shutdown.Context(), p.Repo, p.ChatHandler)
			startModelHealthScheduler(shutdown.Context(), p.Repo, p.ChatHandler)
			// Keep /v1/models warm before the first client and every 4 minutes
			// after; a cold live feed on a slow upstream used to put 3-24s on
			// that first request.
			startLiveCatalogPrewarm(shutdown.Context(), p.Repo, p.ChatHandler)
			startCLIVersionRefresh(shutdown.Context())
			startUptimeHeartbeat(shutdown.Context(), p.Repo)
			// Outbound webhook notifications (issues #2665, #2684) resolve
			// their config through this source under the package's own 30 s
			// cache, so a settings save takes effect without a restart.
			webhook.SetSource(func() *db.SettingsData {
				s, err := p.Repo.GetSettings()
				if err != nil {
					return nil
				}
				return s
			})
			startHeadroomOnBoot(p.Repo, config.ResolveDataDir())
			// The local health surface: a stall recorder that keeps /health
			// honest, and a sweep over this machine's own provider nodes.
			healthz.StartStallRecorder(shutdown.Context())
			healthz.StartNodeSweep(shutdown.Context(), p.Repo)
			// The expose tunnels are supervised for the life of the process:
			// an enabled tunnel resumes on boot and recovers after sleep, a
			// network change, or cloudflared exiting. The gates read the
			// settings row per tick, so a dashboard toggle needs no call here.
			startTunnelWatchdog(shutdown.Context(), p.Repo)
			// free-pi's ad creatives are fetched in the background so the
			// banner is already there when a connection page is opened. This
			// warms the cache only — the impression is still fired by the
			// render event, never by this loop.
			dashboard.StartFreePiAdPrefetch(shutdown.Context(), p.Repo)
			// The tamper-evident audit trail: one writer goroutine, a bounded
			// queue, and the retention sweeper when a window is configured.
			// It is started here rather than in a provider because it must run
			// before the server accepts traffic but after the database is up.
			stopAudit = startAuditTrail(p.Repo)
			// One full database snapshot per calendar day while the operator
			// leaves auto-backup on (it is on by default). Runs as the first
			// background job registry entry (issue #2708): the registry's
			// immediate boot tick keeps the boot-pass behavior, and every run is
			// visible under GET /api/jobs with its last-run status.
			dashboard.StartJobRegistry(shutdown.Context(), p.Repo)

			log.Printf("9router-go Proxy (%s) starting on port %d", updater.CurrentVersion, p.Config.Port)

			go func() {
				if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
					log.Fatalf("Server failed: %v", err)
				}
			}()

			fmt.Fprintf(os.Stdout, "\n  🚀 9router-go Proxy (%s) on %s\n\n", updater.CurrentVersion, addr)
			log.Printf("Server is ready to handle requests at %s", addr)
			return nil
		},
		OnStop: func(ctx context.Context) error {
			fmt.Fprintln(os.Stdout, "\n  Shutting down...")

			// Signal in-flight SSE streams to end promptly: the stall reader closes each
			// upstream body, handlers emit a final [DONE], and Shutdown completes well
			// within its deadline instead of waiting out the full timeout.
			shutdown.Cancel()

			// Refuse NEW keep-alive reuse immediately: idle browser/dashboard
			// connections otherwise hold Shutdown for the full deadline even
			// when zero requests are in flight (the "shutdown takes forever"
			// complaint). In-flight requests still drain gracefully below.
			server.SetKeepAlivesEnabled(false)

			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := server.Shutdown(shutdownCtx); err != nil {
				log.Printf("Server shutdown did not complete in time: %v", err)
			} else {
				log.Println("Server stopped gracefully")
			}
			// Close the agy-acp warm pool after requests have drained: this
			// kills idle worker processes and clears their on-disk credential
			// files. The child process would be reaped by the OS on exit, but
			// the token files would otherwise be left on disk.
			agy.DefaultPool().Close()
			// Responses are all done by now, so every usage write they enqueued
			// is in the queue: drain it so the last turns are not billed into
			// nothing by the exit.
			if !chat.FlushUsageWrites(3 * time.Second) {
				log.Printf("Usage write queue did not fully drain before exit")
			}
			// The audit trail drains after the server has stopped, so the
			// requests that were just served are the last thing written into
			// the hash chain. Nil when OnStart never ran (a test server).
			if stopAudit != nil {
				stopAudit()
			}
			return nil
		},
	})

	return server
}

// startAutoPingScheduler starts the quota auto-ping loop.
//
// The loop ticks once a minute and pings the connections whose anchored slot
// has come due, so a provider's 5h window starts on time instead of at the
// first real request. Upstream runs the same loop
// (src/shared/services/quotaAutoPing.js:318-322, started from
// initializeApp.js:112).
//
// The configuration is read from the settings row on EVERY tick, never
// cached, so a schedule saved in the dashboard takes effect on the next tick
// without a restart.
//
// The loop is a no-op without a chat handler or a repository: there is
// nothing to ping without a connection to ping. It is bound to the shutdown
// context, so it stops with the other background loops.
func startAutoPingScheduler(ctx context.Context, repo *db.Repo, chatH *chat.ChatHandler) {
	if repo == nil || chatH == nil {
		return
	}
	sched := schedule.NewScheduler(
		schedule.ConfigSourceFromSettings(func() (map[string]any, error) {
			return repo.GetSettingsRaw()
		}),
		schedule.PingFuncFromChat(chatH),
	)
	// Opt-in reactive auto-ping ("On reset"): the scheduler decides when a
	// connection is due from the quota window it observes; the adapter reads
	// that window through the connection's own scoped client.
	sched.Reactive = dashboard.NewDashboardReactiveDeps(chatH)

	go sched.Run(ctx)
	log.Println("[autoping] scheduler started")
}

// startUptimeHeartbeat starts the Uptime Kuma push loop.
//
// The loop ticks on the operator's configured interval and pushes a heartbeat
// to the push URL saved in settings, so a monitor learns the gateway is down
// from the missing heartbeat rather than an operator learning it from a CLI
// tool that stopped answering.
//
// The configuration is read from the settings row on EVERY tick, never cached,
// so a URL saved in the dashboard takes effect on the next heartbeat without a
// restart. A tick with no configuration is a no-op rather than an error: an
// operator who never set a push URL must not produce a failure log a minute.
//
// The loop is bound to the shutdown context, so it stops with the other
// background loops. A failed push is logged and dropped — the monitor marks
// the gateway down when the next push does not arrive either, and retrying
// inside the tick would stall the loop on a monitor that is already gone.
func startUptimeHeartbeat(ctx context.Context, repo *db.Repo) {
	if repo == nil {
		return
	}
	loop := uptime.NewLoop(
		func() uptime.Config {
			s, err := repo.GetSettings()
			if err != nil || s == nil {
				return uptime.Config{}
			}
			return uptime.Config{
				Enabled:         s.UptimeKumaEnabled,
				PushURL:         s.UptimeKumaPushURL,
				IntervalSeconds: s.UptimeKumaInterval,
			}
		},
		func() uptime.Pusher {
			s, err := repo.GetSettings()
			if err != nil || s == nil {
				return nil
			}
			return &uptime.HTTPPusher{URL: s.UptimeKumaPushURL}
		},
	)
	go loop.Run(ctx)
	log.Println("[uptime] heartbeat loop started")
}

// startQoderCheckin claims Qoder's daily credits on a 30-minute loop. The
// setting is read on every tick, so toggling qoderCheckin in the dashboard
// takes effect without a restart. Credentials come from the stored Qoder
// connections and never leave this process except to that site's openapi host.
func startQoderCheckin(ctx context.Context, repo *db.Repo, dataDir string) {
	if repo == nil {
		return
	}
	ledger := filepath.Join(dataDir, "qoder-checkin.json")
	checker, err := qodercheckin.NewChecker(ledger, nil)
	if err != nil {
		log.Printf("[qoder-checkin] init failed: %v", err)
		return
	}
	loop := qodercheckin.NewLoop(checker, qodercheckin.ConfigFromRepo(repo), qodercheckin.RepoAccounts(repo))
	go loop.Run(ctx)
}

// startMiniMaxCheckin claims MiniMax Code's daily check-in credits on a
// 30-minute loop. The setting is read on every tick, so toggling minimaxCheckin
// in the dashboard takes effect without a restart. The signed account call and
// credential refresh live in the dashboard handler; this wires its checker into
// the background loop. Credentials come from the stored MiniMax Code OAuth
// connections and never leave this process except to that site's account host.
func startMiniMaxCheckin(ctx context.Context, repo *db.Repo, dataDir string) {
	if repo == nil {
		return
	}
	ledger, err := minimaxcheckin.NewLedger(filepath.Join(dataDir, "minimax-checkin.json"))
	if err != nil {
		log.Printf("[minimax-checkin] init failed: %v", err)
		return
	}
	checker := &dashboard.DashboardHandler{Repo: repo}
	loop := minimaxcheckin.NewLoop(checker, minimaxcheckin.ConfigFromRepo(repo), minimaxcheckin.RepoAccounts(repo), ledger)
	go loop.Run(ctx)
}

// startHeadroomOnBoot launches the local Headroom proxy sidecar if enabled in settings.
// The proxy is spawned detached (proc.Detached, tracked via PID file) so it persists
// across server restarts independently and is deliberately not cancelled by server shutdown.
func startHeadroomOnBoot(repo *db.Repo, dataDir string) {
	if repo == nil {
		return
	}
	settings, err := repo.GetSettings()
	if err != nil || settings == nil {
		return
	}
	if !settings.HeadroomAutostart {
		return
	}
	hurl := settings.HeadroomUrl
	if hurl == "" {
		hurl = "http://localhost:8787"
	}
	if !headroom.IsLoopbackHeadroomUrl(hurl) {
		return
	}
	port := headroom.ParsePortFromURL(hurl)
	if port == 0 {
		port = headroom.DefaultPort
	}
	codeAware := settings.HeadroomCodeAware
	kompress := settings.HeadroomKompress
	go func() {
		res, err := headroom.StartHeadroomProxy(dataDir, port, codeAware, kompress)
		if err != nil {
			log.Printf("[headroom] autostart failed: %v", err)
			return
		}
		if res.AlreadyRunning {
			log.Printf("[headroom] autostart: proxy already running on port %d (pid %d)", port, res.PID)
		} else {
			log.Printf("[headroom] autostart: started proxy on port %d (pid %d)", port, res.PID)
		}
	}()
}
