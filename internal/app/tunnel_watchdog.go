package app

import (
	"context"

	"9router/proxy/internal/db"
	"9router/proxy/internal/log"
	"9router/proxy/internal/tunnel"
)

// tunnelSettingFlag returns a gate that reads one boolean from the settings
// row every time it is asked, so toggling a tunnel in the dashboard takes
// effect on the watchdog's next tick without a gateway restart. A failed read
// reports false: a supervisor that acts on a settings read it could not make
// would restart tunnels against an unknown configuration.
func tunnelSettingFlag(repo *db.Repo, key string) func() bool {
	return func() bool {
		raw, err := repo.GetSettingsRaw()
		if err != nil {
			return false
		}
		enabled, _ := raw[key].(bool)
		return enabled
	}
}

// startTunnelWatchdog runs the tunnel supervisor for the lifetime of the
// gateway. It restores a tunnel that was enabled before the process started
// and, while it is enabled, recovers it after a network change, a laptop
// waking from sleep, or cloudflared exiting on its own.
//
// Without this the tunnel is only ever started by the dashboard's enable
// button: a gateway restarted with an enabled tunnel stayed down until someone
// opened the page, and a tunnel whose cloudflared died stayed dead. Upstream
// starts the same loop from initializeApp; the gates are read per tick rather
// than captured so a dashboard toggle needs no wiring of its own.
//
// The watchdog is bound to the shutdown context: its goroutine exits with the
// other background loops and never leaves a tick in flight against a closing
// database.
func startTunnelWatchdog(ctx context.Context, repo *db.Repo) {
	if repo == nil {
		return
	}
	watchdog := tunnel.NewWatchdog(tunnelSettingFlag(repo, "tunnelEnabled")).WithTailscale(
		tunnelSettingFlag(repo, "tailscaleEnabled"),
		tunnel.TailscaleDaemonUp,
		tunnel.TailscaleFunnelUp,
		tunnel.StartTailscaleFunnel,
		tunnel.LocalPortAlive,
	)
	watchdog.Start(ctx)
	log.Info("tunnel", "watchdog started")
}
