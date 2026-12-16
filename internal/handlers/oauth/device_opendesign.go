package oauth

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"9router/proxy/internal/proxy"
)

// OpenDesign Go device sign-in (upstream decolua/9router@d64241e6,
// src/lib/oauth/providers/opendesign.js).
//
// One device-code flow returns BOTH credentials: the runtime key (`sk-amr-…`)
// for the model gateway and the control key (`vela_ctrl_…`) for quota reads.
// The vendor web console only ever shows the runtime key, so this flow is the
// only way to obtain the control key in-product (luqman-v1/9router-go#2625).
// The keys do not expire and the vendor issues no refresh token, so the poll
// persists them without an expiry.

// openDesignAPIBase is a var, not a const, so tests can point the flow at an
// httptest server instead of the vendor host.
var openDesignAPIBase = "https://amr-api.open-design.ai/api/v1"

// The control plane sits behind a CDN that rejects some default user agents,
// so every request carries the vendor CLI's own.
const openDesignUserAgent = "open-design-cli/1.0.0"

const (
	// openDesignAttempts is upstream's in-place retry budget: a device
	// authorization is one-shot, so a transient failure must be retried
	// rather than ending the sign-in.
	openDesignAttempts = 3
	// openDesignRetryDelay is upstream's 500ms × attempt backoff.
	openDesignRetryDelay = 500 * time.Millisecond
	// openDesignPollIntervalSeconds is the fallback poll interval when the
	// start response reports none.
	openDesignPollIntervalSeconds = 2
	// openDesignExpiresInSeconds bounds a grant whose expiresAt is missing
	// or unparseable (upstream's 600s default).
	openDesignExpiresInSeconds = 600
	// openDesignRequestTimeout is the per-attempt timeout the vendor CLI
	// uses; the shared deviceClient's 15s is tuned for the other providers.
	openDesignRequestTimeout = 20 * time.Second
)

// openDesignTransientStatus are the bursts the control plane answers under
// load; they are retried in place instead of failing the sign-in.
var openDesignTransientStatus = map[int]bool{
	502: true, 503: true, 504: true,
	520: true, 521: true, 522: true, 523: true, 524: true,
}

// openDesignDeniedStatus are the body states that end the flow; the vendor
// spells "canceled" both ways.
var openDesignDeniedStatus = map[string]bool{
	"expired": true, "canceled": true, "cancelled": true,
	"denied": true, "rejected": true,
}

// openDesignClient carries the CDN-friendly user agent and the vendor CLI's
// per-attempt timeout, and reuses the environment transport wrapped in the
// fallback transport for the same reason deviceClient does (device.go).
var openDesignClient = &http.Client{
	Transport: proxy.NewFallbackTransport(http.DefaultTransport),
	Timeout:   openDesignRequestTimeout,
}

// openDesignBackoff waits attempt × openDesignRetryDelay, aborting early when
// the caller's context is done so a hanging login does not park the poll.
func openDesignBackoff(ctx context.Context, attempt int) error {
	timer := time.NewTimer(openDesignRetryDelay * time.Duration(attempt))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// openDesignRequestJSON issues one vendor request with the transient retry
// policy. A nil body is a GET without a content type (the workspace reads);
// a non-nil body is JSON POSTed.
func openDesignRequestJSON(ctx context.Context, method, url string, body any, headers map[string]string) (map[string]any, int, error) {
	var raw []byte
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		raw = encoded
	}
	var (
		data   map[string]any
		status int
		err    error
	)
	for attempt := 0; attempt < openDesignAttempts; attempt++ {
		if attempt > 0 {
			if berr := openDesignBackoff(ctx, attempt); berr != nil {
				return data, status, berr
			}
		}
		var reader io.Reader
		if raw != nil {
			reader = bytes.NewReader(raw)
		}
		req, rerr := http.NewRequestWithContext(ctx, method, url, reader)
		if rerr != nil {
			return nil, 0, rerr
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", openDesignUserAgent)
		if raw != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, derr := openDesignClient.Do(req)
		if derr != nil {
			err = derr
			if attempt+1 < openDesignAttempts {
				continue
			}
			return nil, 0, err
		}
		out, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		status = resp.StatusCode
		data = nil
		if len(out) > 0 {
			var parsed map[string]any
			if jerr := json.Unmarshal(out, &parsed); jerr == nil {
				data = parsed
			}
		}
		if !openDesignTransientStatus[status] || attempt+1 >= openDesignAttempts {
			return data, status, nil
		}
	}
	return data, status, err
}

// openDesignHost is the machine label the vendor CLI stamps on the
// authorization request; upstream falls back to a bare "9router".
func openDesignHost() string {
	if host, err := os.Hostname(); err == nil && strings.TrimSpace(host) != "" {
		return strings.TrimSpace(host)
	}
	return "9router"
}

// openDesignSecondsUntil parses an RFC3339 timestamp into the seconds left
// before it, clamped to at least one second.
func openDesignSecondsUntil(iso string) int {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(iso))
	if err != nil {
		return 0
	}
	if secs := int(time.Until(t).Seconds()); secs > 1 {
		return secs
	}
	return 1
}

// openDesignRuntimeKey reads the runtime key under every name the vendor's
// own clients use, so a rename cannot strand a completed sign-in.
func openDesignRuntimeKey(data map[string]any) string {
	return strVal(data, "runtimeKey", "apiKey", "api_key", "access_token", "accessToken")
}

// openDesignUserEmail reads the signed-in account's email when the token
// answer carries the user object.
func openDesignUserEmail(data map[string]any) string {
	user, _ := data["user"].(map[string]any)
	if user == nil {
		return ""
	}
	return strVal(user, "email")
}

// openDesignDetailText renders the vendor's error detail when present, so a
// failed start or a denied authorization says why.
func openDesignDetailText(data map[string]any, fallback string) string {
	if detail := strVal(data, "message"); detail != "" {
		return detail
	}
	if errObj, _ := data["error"].(map[string]any); errObj != nil {
		if detail := strVal(errObj, "message"); detail != "" {
			return detail
		}
	}
	return fallback
}

func openDesignStart(ctx context.Context) (map[string]any, error) {
	data, status, err := openDesignRequestJSON(ctx, http.MethodPost,
		openDesignAPIBase+"/cli/device-authorizations", map[string]any{
			"cliVersion": "9router",
			"host":       openDesignHost(),
			"profile":    "prod",
		}, nil)
	if err != nil {
		return nil, fmt.Errorf("OpenDesign sign-in failed: %w", err)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("OpenDesign sign-in failed (HTTP %d): %s",
			status, openDesignDetailText(data, "no detail"))
	}
	deviceID := strVal(data, "deviceId")
	deviceSecret := strVal(data, "deviceSecret")
	activationURL := strVal(data, "activationUrl")
	if deviceID == "" || deviceSecret == "" || activationURL == "" {
		return nil, errors.New("OpenDesign sign-in response is missing device credentials")
	}
	expiresIn := openDesignSecondsUntil(strVal(data, "expiresAt"))
	if expiresIn <= 0 {
		expiresIn = openDesignExpiresInSeconds
	}
	interval := openDesignPollIntervalSeconds
	if v, ok := data["pollIntervalSeconds"].(float64); ok && v > 0 {
		interval = int(v)
	}
	return map[string]any{
		"device_code": deviceID, "user_code": strVal(data, "userCode"),
		"verification_uri":          activationURL,
		"verification_uri_complete": activationURL,
		"expires_in":                expiresIn,
		"interval":                  interval,
		// Short-lived secret that only signs the poll; the account keys
		// never travel to the client.
		"session": map[string]any{"deviceSecret": deviceSecret},
	}, nil
}

// openDesignPoll trades the device code for both keys. The token endpoint is
// the only place approval surfaces, so anything short of a terminal answer
// stays pending: the frontend keeps polling until the user approves.
func openDesignPoll(ctx context.Context, session map[string]any, code string) (deviceTokens, error) {
	var t deviceTokens
	deviceSecret := strVal(session, "deviceSecret")
	if deviceSecret == "" {
		return t, fmt.Errorf("missing_device_secret: the OpenDesign sign-in session has no device secret; start the sign-in again")
	}
	data, status, err := openDesignRequestJSON(ctx, http.MethodPost,
		openDesignAPIBase+"/cli/device-authorizations/"+url.PathEscape(code)+"/token",
		map[string]any{"deviceSecret": deviceSecret}, nil)
	if err != nil {
		// A transient network failure must not end a sign-in the user may
		// already have approved; keep the caller polling.
		return t, fmt.Errorf("authorization_pending: %w", err)
	}
	state := strings.ToLower(strVal(data, "status"))
	controlKey := strVal(data, "controlKey")
	runtimeKey := openDesignRuntimeKey(data)
	if status == http.StatusOK && runtimeKey != "" {
		t.access = runtimeKey
		t.email = openDesignUserEmail(data)
		t.extra = map[string]any{"authMethod": "device"}
		if controlKey != "" {
			t.extra["controlKey"] = controlKey
		}
		// The control key rides no model request: pin the workspace so the
		// usage reader never has to guess (upstream postExchange).
		if workspaceID := openDesignResolveWorkspace(ctx, controlKey); workspaceID != "" {
			t.extra["opendesignWorkspaceId"] = workspaceID
		}
		return t, nil
	}
	// A control key without a runtime key would save a connection that
	// cannot serve a single request; surface it instead of polling until
	// timeout.
	if status == http.StatusOK && controlKey != "" {
		return t, errors.New("no_runtime_key: OpenDesign returned a control key but no runtime key; sign in again")
	}
	if status == http.StatusUnauthorized || status == http.StatusNotFound || status == http.StatusGone ||
		openDesignDeniedStatus[state] {
		// Map onto the names the OAuth modal already stops on.
		if state == "denied" || state == "rejected" {
			return t, fmt.Errorf("access_denied: %s", openDesignDetailText(data, "authorization denied"))
		}
		return t, fmt.Errorf("expired_token: %s", openDesignDetailText(data, "authorization expired"))
	}
	// Pending, a 5xx that outlived its retries, or an unrecognised shape:
	// keep waiting.
	return t, fmt.Errorf("authorization_pending")
}

// openDesignResolveWorkspace pins the workspace a control key may read:
// /workspaces/current first (undocumented), then the list route, and only a
// single discovered id is auto-pinned — a key that sees several workspaces is
// refused rather than guessed, the same rule the usage reader enforces.
func openDesignResolveWorkspace(ctx context.Context, controlKey string) string {
	if controlKey == "" {
		return ""
	}
	headers := map[string]string{"Authorization": "Bearer " + controlKey}
	if data, status, err := openDesignRequestJSON(ctx, http.MethodGet,
		openDesignAPIBase+"/workspaces/current", nil, headers); err == nil && status == http.StatusOK {
		if id := strVal(data, "activeWorkspaceId", "workspaceId"); id != "" {
			return id
		}
	}
	data, status, err := openDesignRequestJSON(ctx, http.MethodGet,
		openDesignAPIBase+"/workspaces", nil, headers)
	if err != nil || status != http.StatusOK {
		return ""
	}
	items, _ := data["items"].([]any)
	var ids []string
	for _, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if id := strVal(entry, "workspaceId"); id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 1 {
		return ids[0]
	}
	return ""
}
