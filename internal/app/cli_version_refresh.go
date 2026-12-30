package app

import (
	"context"
	"time"

	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
)

// cliVersionRefreshInterval is how often the refresher re-checks; each lookup
// is itself TTL-guarded (6h on success, 10m after a failure), so a tick is
// usually a no-op.
const cliVersionRefreshInterval = 10 * time.Minute

// startCLIVersionRefresh keeps the claude-cli, codex_cli_rs and Qoder CLI
// identity versions current from npm. One goroutine, bound to ctx; failures keep the
// bundled/last-known version.
func startCLIVersionRefresh(ctx context.Context) {
	refresh := func() {
		chat.RefreshClaudeCLIVersion(ctx)
		if err := providers.RefreshCodexCLIVersion(ctx); err != nil {
			log.Info("clients", "codex version lookup failed", "error", err.Error())
		}
		if err := providers.RefreshQoderCLIVersion(ctx); err != nil {
			log.Info("clients", "qoder version lookup failed", "error", err.Error())
		}
	}
	go func() {
		refresh()
		ticker := time.NewTicker(cliVersionRefreshInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				refresh()
			}
		}
	}()
}
