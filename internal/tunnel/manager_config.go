package tunnel

import (
	"fmt"
	"os"
	"path/filepath"
)

// writeQuickTunnelConfig creates the placeholder config cloudflared expects.
//
// The temp directory is deliberate: cloudflared reads ~/.cloudflared/config.yml
// by default, and a named-tunnel config sitting there would silently turn a
// quick tunnel into something else.
func writeQuickTunnelConfig() (string, func(), error) {
	dir, err := os.MkdirTemp("", "9router-quick-tunnel-")
	if err != nil {
		return "", nil, fmt.Errorf("tunnel.writeQuickTunnelConfig: %w", err)
	}
	path := filepath.Join(dir, "config.yml")
	content := "# quick-tunnel placeholder — do not add ingress rules here\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, fmt.Errorf("tunnel.writeQuickTunnelConfig: write: %w", err)
	}
	return path, func() { _ = os.RemoveAll(dir) }, nil
}
