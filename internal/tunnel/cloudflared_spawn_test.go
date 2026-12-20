package tunnel

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestQuickTunnelSpawnFailsFastOnDeadConnector pins the fail-fast path: a
// cloudflared that exits before printing a URL must fail the spawn in seconds,
// not after the full 90s quick-tunnel budget.
//
// cmd.ProcessState is only set by Wait, and the reaper goroutine has to run
// concurrently with awaitQuickTunnelURL for the poll in there to ever see the
// exit — a reaper started after the await let every dead connector block the
// whole budget.
func TestQuickTunnelSpawnFailsFastOnDeadConnector(t *testing.T) {
	isolateDataDir(t)

	bin := filepath.Join(t.TempDir(), "fake-cloudflared")
	script := "#!/bin/sh\necho 'failed to connect to the cloudflare edge' >&2\nexit 1\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	_, err := spawnCloudflared(bin, SpawnOptions{
		QuickTunnel: true,
		Origin:      "http://127.0.0.1:1",
	})
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("spawnCloudflared succeeded for a connector that exited immediately")
	}
	if !strings.Contains(err.Error(), "exited before assigning a URL") {
		t.Fatalf("error = %v, want the exited-before-assigning-a-URL failure", err)
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("spawn failed after %v, want fail-fast well under the %v budget", elapsed, quickTunnelTimeout)
	}
	// The dead pid must not stay recorded: SavePID ran on spawn, ClearPID has
	// to run on the failure path.
	if pid := LoadPID(); pid != 0 {
		t.Errorf("LoadPID() = %d after the failed spawn, want 0 (ClearPID ran)", pid)
	}
}
