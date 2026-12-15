package oauth

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"

	json "encoding/json/v2"

	"9router/proxy/internal/providers"
)

// WorkBuddy (Tencent) plugin-auth device flow. Mirrors upstream
// decolua/9router 91c02d64 (src/lib/oauth/providers/workbuddy.js):
//
//	POST stateUrl?platform=CLI                  → { data: { state, authUrl } }
//	GET  tokenUrl?state=<state>                 → code 11217 while pending,
//	                                              code 0 + data.accessToken when done
//
// WorkBuddy is a separate product from CodeBuddy CN/Intl — own host, own
// account — so it keeps its own variant helpers (§3 provider isolation)
// even though the wire shape matches codebuddyVariant's.

func workbuddyStart(ctx context.Context) (map[string]any, error) {
	headers := providers.WorkBuddyClientHeaders()
	headers["Content-Type"] = "application/json"
	headers["Accept"] = "application/json"
	platform := url.QueryEscape(workbuddyPlatformParam)
	data, status, err := postJSON(ctx, workbuddyStateURLEndpoint+"?platform="+platform,
		map[string]string{"platform": workbuddyPlatformParam}, headers)
	if err != nil {
		return nil, fmt.Errorf("WorkBuddy state request failed: %w", err)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("WorkBuddy state request failed: status %d", status)
	}
	var code float64
	if c, ok := data["code"].(float64); ok {
		code = c
	}
	inner, _ := data["data"].(map[string]any)
	state, authURL := strVal(inner, "state"), strVal(inner, "authUrl", "url")
	if code != 0 || state == "" || authURL == "" {
		return nil, fmt.Errorf("WorkBuddy state error: %v", strVal(data, "msg"))
	}
	return map[string]any{
		"device_code": state, "user_code": "",
		"verification_uri": authURL, "verification_uri_complete": authURL,
		"interval": 5, "session": map[string]any{},
	}, nil
}

func workbuddyPoll(ctx context.Context, state string) (deviceTokens, error) {
	var t deviceTokens
	headers := providers.WorkBuddyClientHeaders()
	headers["Accept"] = "application/json"
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet,
		workbuddyTokenURLEndpoint+"?state="+url.QueryEscape(state), nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := deviceClient.Do(req)
	if err != nil {
		return t, fmt.Errorf("poll_failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return t, fmt.Errorf("request_failed")
	}
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var data map[string]any
	if json.Unmarshal(out, &data) != nil {
		return t, fmt.Errorf("request_failed")
	}
	var code float64
	if c, ok := data["code"].(float64); ok {
		code = c
	}
	inner, _ := data["data"].(map[string]any)
	if code == 0 && strVal(inner, "accessToken") != "" {
		t.access = strVal(inner, "accessToken")
		t.refresh = strVal(inner, "refreshToken")
		// The gateway token is long-lived; a short default expiry would
		// force an unneeded refresh loop when the endpoint omits one.
		if exp, ok := inner["expiresIn"].(float64); ok && exp > 0 {
			t.expiresIn = int(exp)
		} else {
			t.expiresIn = workbuddyDefaultExpiresIn
		}
		return t, nil
	}
	if code == 11217 {
		return t, fmt.Errorf("authorization_pending")
	}
	return t, fmt.Errorf("%s", strVal(data, "msg", "error"))
}

// workbuddyPlatformParam and workbuddyDefaultExpiresIn mirror upstream
// WORKBUDDY_PLATFORM and the token mapper's expiresIn fallback (31_104_000s).
const (
	workbuddyPlatformParam    = "CLI"
	workbuddyDefaultExpiresIn = 31_104_000
)

// workbuddyStateURLEndpoint and workbuddyTokenURLEndpoint are the device-flow
// endpoints. Package vars so tests can point the flow at a fake upstream.
var (
	workbuddyStateURLEndpoint = providers.WorkBuddyStateURL()
	workbuddyTokenURLEndpoint = providers.WorkBuddyTokenURL()
)
