package chat

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	json "9router/proxy/internal/fastjson"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
)

// vars (not consts) so tests can point them at a local server.
// Discovery/onboarding RPCs stay on PROD: the daily host rejects these calls
// (parity with the Next.js reference — see registry/antigravity.js usage config).
var loadCodeAssistURL = "https://cloudcode-pa.googleapis.com/v1internal:loadCodeAssist"
var onboardUserURL = "https://cloudcode-pa.googleapis.com/v1internal:onboardUser"

// antigravityProjectUserAgent returns the User-Agent the Antigravity onboarding
// RPCs must be sent as.
//
// The value is load-bearing, not cosmetic. Google answers the generic
// `google-api-nodejs-client` identity with a 200 that OMITS
// `cloudaicompanionProject` even for a fully provisioned account, so a caller
// sending it concludes "no project" and every chat then returns 502 for a
// healthy login. Verified live on one token: the generic UA yields no project,
// while the Antigravity identity returns the real project id.
//
// The profile comes from the connection, so an account signed in as the CLI is
// discovered as the CLI rather than as the IDE. A caller with no connection
// data (the media lanes, which only carry a token) falls back to the CLI shape,
// which is the identity that keeps working for the Gemini 4 Argon tiers.
func antigravityProjectUserAgent(connData *shared.ConnectionData) string {
	profile := providers.AntigravityProfileCLI
	if connData != nil && connData.ProviderSpecificData != nil {
		// Only an explicitly recognised value changes the profile. The
		// normaliser defaults unknown values to "ide", which is the wrong
		// fallback here: an unrecognised or absent setting must keep sending
		// the CLI identity, because that is the shape the Argon lanes answer.
		if providers.IsAntigravityClientProfile(connData.ProviderSpecificData["clientProfile"]) {
			profile = providers.NormalizeAntigravityClientProfile(connData.ProviderSpecificData["clientProfile"])
		}
	}
	return providers.AntigravityUserAgentFor(profile)
}

var lcaMetadata = map[string]any{
	"ideType":    9, // ANTIGRAVITY
	"platform":   GetAntigravityPlatformEnum(runtime.GOOS, runtime.GOARCH),
	"pluginType": 2, // GEMINI
}

// GetAntigravityPlatformEnum maps the host (GOOS, GOARCH) to the Google Cloud
// Code client platform enum sent in loadCodeAssist/onboardUser metadata.
//
//	darwin/arm64 -> 2 (PLATFORM_DARWIN_ARM64)
//	darwin/amd64 -> 1 (PLATFORM_DARWIN_AMD64)
//	linux/amd64  -> 3 (PLATFORM_LINUX_AMD64)
//	linux/arm64  -> 4 (PLATFORM_LINUX_ARM64)
//	windows/amd64 -> 5 (PLATFORM_WINDOWS_AMD64)
//	otherwise    -> 0 (PLATFORM_UNSPECIFIED)
func GetAntigravityPlatformEnum(goos, goarch string) int {
	switch goos {
	case "darwin":
		switch goarch {
		case "arm64":
			return 2 // PLATFORM_DARWIN_ARM64
		case "amd64":
			return 1 // PLATFORM_DARWIN_AMD64
		}
	case "linux":
		switch goarch {
		case "amd64":
			return 3 // PLATFORM_LINUX_AMD64
		case "arm64":
			return 4 // PLATFORM_LINUX_ARM64
		}
	case "windows":
		if goarch == "amd64" {
			return 5 // PLATFORM_WINDOWS_AMD64
		}
	}
	return 0 // PLATFORM_UNSPECIFIED
}

// projectNoCache short-circuits re-probing the onboarding RPCs for a token whose
// project Google has already confirmed missing (unprovisioned Antigravity/GCP
// account). Without it, every retried request re-hits loadCodeAssist+onboardUser,
// ramming the rate limit — the source of the repeated 429s.
var projectNoCache sync.Map // connID -> unix expiry

const projectNoCacheTTL = 10 * time.Minute

// antigravityProbeDelay is the base backoff between onboarding retries (a var
// so tests can shorten it). The actual delay doubles per attempt (2s, 4s, ...)
// so we do not hammer Google's RPCs during a 429 burst.
var antigravityProbeDelay = 2 * time.Second

func getOnboardMaxAttempts() int {
	if s := os.Getenv("ONBOARD_MAX_ATTEMPTS"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n > 0 {
			return n
		}
	}
	return 5 // upstream shared timing (1b08e9ad): onboardUser is polled, not retried hard
}

func getOnboardRetryDelay() time.Duration {
	if antigravityProbeDelay != 2*time.Second {
		return antigravityProbeDelay
	}
	if s := os.Getenv("ONBOARD_RETRY_DELAY_MS"); s != "" {
		if ms, err := strconv.Atoi(s); err == nil && ms > 0 {
			return time.Duration(ms) * time.Millisecond
		}
	}
	return 2 * time.Second // upstream shared poll interval (1b08e9ad)
}

// getOnboardAttemptTimeout bounds ONE onboardUser attempt. onboardUser is a
// long-running operation: Google answers {"done": false} until the project
// exists and expects the same request again, so a stalled operation must be
// abandoned inside the attempt budget instead of holding the request open.
func getOnboardAttemptTimeout() time.Duration {
	if s := os.Getenv("ONBOARD_TIMEOUT_MS"); s != "" {
		if ms, err := strconv.Atoi(s); err == nil && ms > 0 {
			return time.Duration(ms) * time.Millisecond
		}
	}
	return 15 * time.Second // upstream default (1b08e9ad)
}

// probeBackoffWait sleeps the shared poll interval between onboarding attempts
// and returns false if ctx was cancelled mid-wait so callers can bail out
// promptly instead of sleeping blind. A timed-out attempt still waits here:
// retrying at once would spend the whole budget on back-to-back timeouts
// (upstream 1b08e9ad).
func probeBackoffWait(ctx context.Context, attempt int) bool {
	if attempt <= 0 {
		return true
	}
	timer := time.NewTimer(getOnboardRetryDelay())
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func projectProbeCached(connID string) bool {
	if connID == "" {
		return false
	}
	v, ok := projectNoCache.Load(connID)
	if !ok {
		return false
	}
	exp, ok := v.(int64)
	return ok && time.Now().Unix() < exp
}

func cacheProjectMissing(connID string) {
	if connID == "" {
		return
	}
	if _, ok := projectNoCache.Load(connID); ok {
		return // already known — don't repeat the guidance on every request
	}
	projectNoCache.Store(connID, time.Now().Add(projectNoCacheTTL).Unix())
	log.Warn("antigravity", "no Antigravity project for this connection — onboard the account once via Antigravity IDE/CLI (antigravity.google), then re-login this connection", "conn", connID)
}

// fetchAntigravityProjectID probes Google's onboarding RPCs for a projectID.
//
// Returns:
//   - pid:         the project ID when one exists
//   - authFailed:  true only when upstream rejected the token (401/403) — a
//     refresh *can* fix this. Anything else (429, 5xx, empty project, network)
//     must NOT trigger redundant refreshes.
//   - noProject:   Google definitively said "no project for this token" (200
//     with nothing mapped). Safe to cache so we stop hammering the RPCs.
//
// FetchAntigravityProjectID probes Google's onboarding RPCs for a projectID.
func FetchAntigravityProjectID(ctx context.Context, client *http.Client, accessToken string, connData *shared.ConnectionData) (pid string, authFailed, noProject bool) {
	return fetchAntigravityProjectID(ctx, client, accessToken, connData)
}

func fetchAntigravityProjectID(ctx context.Context, client *http.Client, accessToken string, connData *shared.ConnectionData) (pid string, authFailed, noProject bool) {
	userAgent := antigravityProjectUserAgent(connData)
	payload, err := json.Marshal(map[string]any{"metadata": lcaMetadata})
	if err != nil {
		log.Error("antigravity", "loadCodeAssist marshal failed", "error", err)
		return "", false, false
	}
	req, err := http.NewRequestWithContext(ctx, "POST", loadCodeAssistURL, bytes.NewReader(payload))
	if err != nil {
		log.Error("antigravity", "loadCodeAssist request failed", "error", err)
		return "", false, false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("User-Agent", userAgent)

	resp, err := client.Do(req)
	if err != nil {
		// A refused/blocked loadCodeAssist is exactly the un-onboarded
		// account's shape: onboarding is what assigns the project, so still
		// try it (upstream 1b08e9ad).
		log.Warn("antigravity", "loadCodeAssist HTTP error — trying onboarding", "error", err)
		return onboardAntigravityUser(ctx, client, accessToken, "legacy-tier", userAgent)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		log.Warn("antigravity", "loadCodeAssist read failed — trying onboarding", "error", err)
		return onboardAntigravityUser(ctx, client, accessToken, "legacy-tier", userAgent)
	}
	if resp.StatusCode != http.StatusOK {
		// Any non-200 — 403 PERMISSION_DENIED on an un-onboarded account
		// included — falls through to onboarding. A dead token still reports
		// authFailed from onboardUser's own 401/403, so the refresh path
		// keeps its typed signal.
		log.Warn("antigravity", "loadCodeAssist returned — trying onboarding", "status", resp.StatusCode)
		return onboardAntigravityUser(ctx, client, accessToken, "legacy-tier", userAgent)
	}

	var data map[string]any
	if err := json.Unmarshal(body, &data); err != nil {
		log.Warn("antigravity", "unmarshal error — trying onboarding", "error", err)
		return onboardAntigravityUser(ctx, client, accessToken, "legacy-tier", userAgent)
	}

	pid = extractProjectID(data["cloudaicompanionProject"])
	if pid != "" {
		return pid, false, false
	}

	// No project from loadCodeAssist — default tier exists, so this token has
	// none mapped yet (provisioning issue, not transient).
	noProject = true

	// Try onboard user
	tierID := "legacy-tier"
	if allowed, ok := data["allowedTiers"].([]any); ok {
		for _, t := range allowed {
			if tm, ok := t.(map[string]any); ok {
				if isDef, _ := tm["isDefault"].(bool); isDef {
					if id, _ := tm["id"].(string); id != "" {
						tierID = strings.TrimSpace(id)
						break
					}
				}
			}
		}
	}

	pid, authFailed, onboardNoProject := onboardAntigravityUser(ctx, client, accessToken, tierID, userAgent)
	if pid != "" {
		// Onboarding settled with a project: the account is provisioned now.
		return pid, false, false
	}
	return "", authFailed, noProject || onboardNoProject
}

func onboardAntigravityUser(ctx context.Context, client *http.Client, accessToken, tierID, userAgent string) (pid string, authFailed, noProject bool) {
	maxAttempts := getOnboardMaxAttempts()
	for attempt := 0; attempt < maxAttempts; attempt++ {
		// Per-attempt budget: onboardUser is a long-running operation, so a
		// stalled one must be abandoned inside the timeout instead of holding
		// the request open (upstream 1b08e9ad).
		attemptCtx, cancelAttempt := context.WithTimeout(ctx, getOnboardAttemptTimeout())

		payload, err := json.Marshal(map[string]any{
			"tier_id":  tierID,
			"metadata": lcaMetadata,
		})
		if err != nil {
			cancelAttempt()
			log.Error("antigravity", "onboardUser marshal failed", "error", err)
			if !probeBackoffWait(ctx, attempt) {
				return "", false, false
			}
			continue
		}
		req, err := http.NewRequestWithContext(attemptCtx, "POST", onboardUserURL, bytes.NewReader(payload))
		if err != nil {
			cancelAttempt()
			log.Error("antigravity", "onboardUser request failed", "error", err)
			if !probeBackoffWait(ctx, attempt) {
				return "", false, false
			}
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+accessToken)
		req.Header.Set("User-Agent", userAgent)

		resp, err := client.Do(req)
		if err != nil {
			cancelAttempt()
			// The caller going away outranks any retry.
			if ctx.Err() != nil {
				return "", false, false
			}
			log.Warn("antigravity", "onboardUser attempt failed", "attempt", attempt, "error", err)
			if !probeBackoffWait(ctx, attempt) {
				return "", false, false
			}
			continue
		}

		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		cancelAttempt()
		if err != nil {
			log.Error("antigravity", "onboardUser read failed", "error", err)
			if !probeBackoffWait(ctx, attempt) {
				return "", false, false
			}
			continue
		}

		if resp.StatusCode != http.StatusOK {
			log.Warn("antigravity", "onboardUser returned", "status", resp.StatusCode)
			switch {
			case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
				return "", true, false
			case resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode < 500:
				// A refusal (e.g. Google requiring a user-supplied GCP
				// project) will not change on a retry: settle it as the
				// definitive no-project verdict (upstream 1b08e9ad).
				return "", false, true
			}
			if !probeBackoffWait(ctx, attempt) {
				return "", false, false
			}
			continue
		}

		var data map[string]any
		if err := json.Unmarshal(body, &data); err != nil {
			log.Error("antigravity", "onboardUser unmarshal failed", "error", err)
			if !probeBackoffWait(ctx, attempt) {
				return "", false, false
			}
			continue
		}

		if done, _ := data["done"].(bool); done {
			if respMap, ok := data["response"].(map[string]any); ok {
				pid = extractProjectID(respMap["cloudaicompanionProject"])
				if pid != "" {
					return pid, false, false
				}
			}
			return "", false, true
		}
		if !probeBackoffWait(ctx, attempt) {
			return "", false, false
		}
	}
	return "", false, false
}

func extractProjectID(val any) string {
	if val == nil {
		return ""
	}
	if s, ok := val.(string); ok {
		return strings.TrimSpace(s)
	}
	if m, ok := val.(map[string]any); ok {
		if id, _ := m["id"].(string); id != "" {
			return strings.TrimSpace(id)
		}
		if pid, _ := m["projectId"].(string); pid != "" {
			return strings.TrimSpace(pid)
		}
		if pid, _ := m["project_id"].(string); pid != "" {
			return strings.TrimSpace(pid)
		}
	}
	return ""
}
