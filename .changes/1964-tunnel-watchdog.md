### fix(app): supervise the expose tunnels on boot

`internal/tunnel` ships a complete `Watchdog` — startup resume, sleep/network
recovery, unexpected-exit recovery, Tailscale funnel port refresh — but nothing
ever constructed it outside its own tests. The only way a tunnel came up was
the dashboard's enable button: a gateway restarted with `tunnelEnabled` already
set stayed down until someone opened the page, and a cloudflared process that
died stayed dead. Upstream starts the same supervisor from `initializeApp`.

The gateway now starts it in `OnStart`, bound to the shutdown context:

- the Cloudflare gate reads `tunnelEnabled` from the settings row on every tick,
  so a dashboard toggle needs no wiring of its own;
- the Tailscale gate reads `tailscaleEnabled` and reuses the package's daemon,
  funnel and origin-alive seams;
- a failed settings read gates the action off instead of restarting against an
  unknown configuration.

Verification:

```
go test ./internal/app/ -run 'TunnelSettingFlag|TunnelWatchdog' -v   # 3 pass
go test ./internal/tunnel/ ./internal/app/                           # ok
DATA_DIR=$(mktemp -d) PORT=20499 ./9router-go                        # "INF [tunnel] watchdog started", clean shutdown
cd web && bun test e2e/sidebarVisibility.test.ts e2e/tunnelStartInProgress.test.ts  # 7 pass
```
