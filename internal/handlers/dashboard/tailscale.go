package dashboard

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/config"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
)

func findTailscaleBin() string {
	if p, err := exec.LookPath("tailscale"); err == nil {
		return p
	}
	for _, cand := range unixTailscaleCandidates {
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	if runtime.GOOS == "windows" {
		candidates := []string{
			`C:\Program Files\Tailscale\tailscale.exe`,
			`C:\Program Files (x86)\Tailscale\tailscale.exe`,
		}
		for _, cand := range candidates {
			if _, err := os.Stat(cand); err == nil {
				return cand
			}
		}
	}
	return ""
}

// hasBrew checks if Homebrew is available on macOS.
func hasBrew() bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	if _, err := exec.LookPath("brew"); err == nil {
		return true
	}
	for _, p := range []string{"/opt/homebrew/bin/brew", "/usr/local/bin/brew"} {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

// TailscaleStatusJSON represents the structure output by `tailscale status --json`.
type TailscaleStatusJSON struct {
	BackendState string `json:"BackendState"`
	AuthURL      string `json:"AuthURL"`
	Self         struct {
		DNSName string `json:"DNSName"`
		Online  bool   `json:"Online"`
	} `json:"Self"`
}

// probeTailscaleStatus executes `tailscale status --json` with a short timeout.
func probeTailscaleStatus(ctx context.Context, bin string) (*TailscaleStatusJSON, error) {
	if bin == "" {
		return nil, errors.New("tailscale binary not found")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := tailscaleExec(ctx, bin, "status", "--json")
	if err != nil {
		return nil, err
	}
	var st TailscaleStatusJSON
	if err := json.Unmarshal(out, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

// HandleTunnelStatus handles GET /api/tunnel/status.
// Returns current state of Cloudflare Tunnel and Tailscale Funnel.

func tailscaleLoginWithKey(ctx context.Context, bin, authKey string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	out, err := tailscaleExec(ctx, bin, "up", "--authkey="+authKey, "--accept-routes")
	if err != nil {
		return fmt.Errorf("tailscale up with auth key: %s", strings.TrimSpace(string(out)))
	}
	// A key that is expired, revoked, or already consumed makes `up` exit
	// non-zero with a message. Confirm the node actually came up rather than
	// trusting the exit code alone.
	st, statusErr := probeTailscaleStatus(ctx, bin)
	if statusErr != nil || st == nil || st.BackendState != "Running" {
		return fmt.Errorf("node did not come up after key authentication")
	}
	return nil
}

// HandleTailscaleCheck handles GET /api/tunnel/tailscale-check.
// Checks Tailscale installation, login state, and daemon status, matching upstream route.js.

func (h *DashboardHandler) HandleTailscaleCheck(w http.ResponseWriter, r *http.Request) {
	bin := tailscaleBinFn()
	if bin == "" {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"installed":     false,
			"loggedIn":      false,
			"platform":      runtime.GOOS,
			"brewAvailable": hasBrew(),
			"daemonRunning": false,
		})
		return
	}
	st, err := probeTailscaleStatus(r.Context(), bin)
	daemonRunning := err == nil && st != nil
	loggedIn := daemonRunning && st.BackendState == "Running"
	tunnelURL := ""
	if loggedIn && st.Self.DNSName != "" {
		tunnelURL = "https://" + strings.TrimSuffix(st.Self.DNSName, ".")
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"installed":     true,
		"loggedIn":      loggedIn,
		"platform":      runtime.GOOS,
		"brewAvailable": hasBrew(),
		"daemonRunning": daemonRunning,
		"tunnelUrl":     tunnelURL,
	})
}

// tailscaleEnableRequest is the optional body of POST /api/tunnel/tailscale-enable.
// An empty body keeps the interactive browser login, which is what an operator
// on a desktop expects.
type tailscaleEnableRequest struct {
	// AuthKey authenticates this machine without a browser. It is the only way
	// to bring a headless gateway up — a server, a container, or a Pi has
	// nowhere to open a login URL.
	AuthKey string `json:"authKey"`
}

// HandleTailscaleEnable handles POST /api/tunnel/tailscale-enable.
// Mirrors upstream enableTailscale: verifies login, triggers login flow if needed, and starts background Funnel.
//
// An auth key takes a different path from the interactive login: instead of
// returning a URL for the operator to visit, it authenticates the node
// directly and the enable continues straight to the funnel. That is what makes
// a headless gateway reachable at all.

func (h *DashboardHandler) HandleTailscaleEnable(w http.ResponseWriter, r *http.Request) {
	var req tailscaleEnableRequest
	if r.Body != nil {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 16<<10))
		_ = json.Unmarshal(body, &req)
	}
	authKey := strings.TrimSpace(req.AuthKey)

	// A key supplied now is persisted so the watchdog can re-authenticate a
	// node whose key expired. Without it a headless gateway that loses its
	// session stays down until someone can reach a browser — which is exactly
	// the situation the key was meant to avoid.
	if authKey != "" {
		if err := h.Repo.UpdateSettingsRaw(map[string]any{"tailscaleAuthKey": authKey}); err != nil {
			log.Warn("tunnel", "could not persist tailscale auth key; the watchdog will not be able to re-authenticate", "error", err)
		}
	} else {
		// Fall back to a stored key so a re-enable after a restart does not
		// demand a browser again.
		if raw, sErr := h.Repo.GetSettingsRaw(); sErr == nil && raw != nil {
			authKey, _ = raw["tailscaleAuthKey"].(string)
		}
	}

	bin := tailscaleBinFn()
	if bin == "" {
		writePlainError(w, http.StatusBadRequest, "Tailscale CLI is not installed or detected on your system path")
		return
	}

	if authKey != "" {
		if err := tailscaleLoginWithKey(r.Context(), bin, authKey); err != nil {
			// A rejected key is reported as such rather than falling through to
			// the browser flow: the operator asked for key auth, and silently
			// opening a login URL instead would leave them waiting on a browser
			// that never appears on a headless machine.
			writePlainError(w, http.StatusBadRequest, fmt.Sprintf("Tailscale auth key rejected: %s", strings.TrimSpace(err.Error())))
			return
		}
	} else {
		st, err := probeTailscaleStatus(r.Context(), bin)
		if err != nil || st == nil || st.BackendState != "Running" {
			authURL := ""
			if st != nil && st.AuthURL != "" {
				authURL = st.AuthURL
			} else {
				// Trigger login flow to obtain AuthURL
				upCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
				defer cancel()
				out, _ := tailscaleExec(upCtx, bin, "up", "--reset")
				re := regexp.MustCompile(`https://login\.tailscale\.com/[^\s]+`)
				if match := re.FindString(string(out)); match != "" {
					authURL = match
				}
			}
			if authURL != "" {
				handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
					"success":    false,
					"needsLogin": true,
					"authUrl":    authURL,
				})
				return
			}
			writePlainError(w, http.StatusBadRequest, "Tailscale daemon is not running or logged in. Run 'tailscale up' to log in.")
			return
		}
	}

	// Reset any existing funnel before starting a fresh one
	_, _ = tailscaleExec(context.Background(), bin, "funnel", "--bg", "reset")
	port := config.LoadConfig().Port
	if port <= 0 {
		port = 20130
	}
	funnelCtx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	out, err := tailscaleExec(funnelCtx, bin, "funnel", "--bg", strconv.Itoa(port))
	outStr := string(out)
	if strings.Contains(outStr, "Funnel is not enabled") {
		enableURL := "https://login.tailscale.com/admin/settings/features"
		re := regexp.MustCompile(`https://login\.tailscale\.com/[^\s]+`)
		if match := re.FindString(outStr); match != "" {
			enableURL = match
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"success":          false,
			"funnelNotEnabled": true,
			"enableUrl":        enableURL,
		})
		return
	}
	if err != nil && !strings.Contains(outStr, "available at") {
		writePlainError(w, http.StatusInternalServerError, fmt.Sprintf("Failed to start Tailscale funnel: %s", strings.TrimSpace(outStr)))
		return
	}
	// Retrieve actual public DNS name from status. A fresh probe is taken
	// rather than reusing an earlier one because the funnel start can change
	// what the node reports, and the auth-key path has no earlier probe at all.
	stFresh, err := probeTailscaleStatus(r.Context(), bin)
	if err != nil || stFresh == nil || stFresh.Self.DNSName == "" {
		writePlainError(w, http.StatusInternalServerError, "Tailscale funnel started but failed to retrieve DNS name")
		return
	}
	tunnelURL := "https://" + strings.TrimSuffix(stFresh.Self.DNSName, ".")
	_ = h.Repo.UpdateSettingsRaw(map[string]any{
		"tailscaleEnabled": true,
		"tailscaleUrl":     tunnelURL,
	})
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"success":   true,
		"tunnelUrl": tunnelURL,
	})
}

// HandleTunnelRepairOrigin handles POST /api/tunnel/repair-origin.
//
// It rewrites the tunnel's ingress rule so the origin points at this gateway's
// real port. The failure it fixes is invisible in the dashboard: the connector
// process is up, the hostname resolves, and the only symptom is a health-check
// timeout — because the ingress rule still names the port of whatever the
// operator ran before (upstream Node's 20128, typically).
//
// Only a remotely-managed tunnel can be repaired here, because only that kind
// stores its configuration on Cloudflare where the API can reach it. A
// locally-managed tunnel keeps its ingress in a YAML file on the origin, and
// the error says so rather than reporting a generic failure.

func (h *DashboardHandler) HandleTailscaleDisable(w http.ResponseWriter, r *http.Request) {
	bin := tailscaleBinFn()
	if bin != "" {
		_, _ = tailscaleExec(context.Background(), bin, "funnel", "--bg", "reset")
	}
	_ = h.Repo.UpdateSettingsRaw(map[string]any{
		"tailscaleEnabled": false,
		"tailscaleUrl":     "",
	})
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"success": true,
	})
}
