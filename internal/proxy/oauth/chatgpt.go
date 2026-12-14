package oauth

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/providers"
)

func init() {
	Register("chatgpt", refreshChatGpt)
}

// ChatGPT (SIWC) plan-token refresh (upstream decolua/9router 91c02d64,
// open-sse/services/tokenRefresh/providers.js refreshChatgptToken).
//
// Two rules the generic form refresher cannot express:
//   - the client id is the one OpenAI issued for this host (oaiapp_…), not
//     a shared public client, so it is read from the connection's stored
//     providerSpecificData;
//   - OpenAI answers earliest_refresh_at, a not-before time for this grant:
//     refreshing earlier is refused, so before that time the current token is
//     passed through unchanged while it is still valid.
const (
	chatgptRefreshResource  = "https://api.openai.com/v1"
	chatgptRefreshIDPrefix  = "oaiapp_"
	chatgptPlanScopeRefresh = "chatgpt.tokens.use.direct"
)

// chatgptRefreshTokenURL is the SIWC token endpoint. A var so tests can
// point the refresher at a fake upstream, the way autoclawBaseURL works.
var chatgptRefreshTokenURL = "https://auth.openai.com/api/accounts/oauth/token"

// chatgptUnrecoverableRefreshCodes are the OAuth error codes a re-login is
// the only fix for; everything else is a temporary failure the tick retries.
var chatgptUnrecoverableRefreshCodes = map[string]bool{
	"invalid_grant":             true,
	"invalid_refresh_token":     true,
	"token_expired":             true,
	"refresh_token_expired":     true,
	"refresh_token_invalidated": true,
	"refresh_token_reused":      true,
	"invalid_client":            true,
}

func refreshChatGpt(ctx context.Context, p *Params) (*TokenResult, error) {
	psd := p.ProviderSpecificData
	clientID := strings.TrimSpace(psd["clientId"])
	if !strings.HasPrefix(clientID, chatgptRefreshIDPrefix) || p.RefreshToken == "" {
		// Without the issued client id the refresh can only be rejected, and
		// a rejected refresh token can be spent by the retry. Fail as
		// unrecoverable so the row parks and the operator re-logins.
		return nil, &providers.OAuthRefreshError{
			Status: http.StatusUnauthorized,
			Body:   "chatgpt refresh needs the issued client id; re-login required",
		}
	}

	// Before the grant's earliest_refresh_at OpenAI refuses the refresh, so
	// the current token is passed through while it still works; once it does
	// not, the refresh is reported as a temporary failure rather than
	// hammering the endpoint.
	if earliest, ok := chatgptEarliestRefreshAt(psd["earliestRefreshAt"]); ok && earliest.After(time.Now()) {
		if !p.ExpiresAt.IsZero() && time.Now().Before(p.ExpiresAt) {
			return &TokenResult{
				AccessToken:  p.AccessToken,
				RefreshToken: p.RefreshToken,
				ExpiresIn:    int(time.Until(p.ExpiresAt).Seconds()),
			}, nil
		}
		return nil, &providers.OAuthRefreshError{
			Status: http.StatusServiceUnavailable,
			Body:   "chatgpt refresh_not_ready: grant is not refreshable before earliest_refresh_at",
		}
	}

	form := url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {clientID},
		"refresh_token": {p.RefreshToken},
		"resource":      {chatgptRefreshResource},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, chatgptRefreshTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("chatgpt create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := refreshHTTPClient(p.Client).Do(req)
	if err != nil {
		return nil, fmt.Errorf("chatgpt POST: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRefreshBodyBytes))
	if err != nil {
		return nil, fmt.Errorf("chatgpt read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		// An echo of the request would carry the refresh token, so only the
		// OAuth error code travels with the failure.
		refreshErr := &providers.OAuthRefreshError{Status: resp.StatusCode, Body: truncateBody(body)}
		if code := chatgptRefreshErrorCode(body); chatgptUnrecoverableRefreshCodes[code] {
			refreshErr.Body = code
		}
		return nil, refreshErr
	}

	var wire struct {
		AccessToken     string  `json:"access_token"`
		RefreshToken    string  `json:"refresh_token"`
		ExpiresIn       int     `json:"expires_in"`
		Scope           string  `json:"scope"`
		EarliestRefresh float64 `json:"earliest_refresh_at"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		return nil, fmt.Errorf("chatgpt parse: %w", err)
	}
	if wire.AccessToken == "" || wire.ExpiresIn <= 0 {
		return nil, fmt.Errorf("chatgpt refresh returned no usable token")
	}
	result := &TokenResult{
		AccessToken:  wire.AccessToken,
		RefreshToken: wire.RefreshToken,
		ExpiresIn:    wire.ExpiresIn,
	}
	if wire.RefreshToken == "" {
		result.RefreshToken = p.RefreshToken
	}
	psdUpdate := map[string]any{}
	if wire.EarliestRefresh > 0 {
		psdUpdate["earliestRefreshAt"] = wire.EarliestRefresh
	} else {
		// The endpoint may answer null; keep the stored gate rather than
		// clearing it to an always-refreshable value.
		if _, ok := psd["earliestRefreshAt"]; ok {
			psdUpdate["earliestRefreshAt"] = psd["earliestRefreshAt"]
		}
	}
	if scopes := strings.Fields(wire.Scope); len(scopes) > 0 {
		psdUpdate["scopes"] = scopes
		psdUpdate["planScopeGranted"] = false
		for _, s := range scopes {
			if s == chatgptPlanScopeRefresh {
				psdUpdate["planScopeGranted"] = true
			}
		}
	}
	if len(psdUpdate) > 0 {
		result.ProviderSpecificData = psdUpdate
	}
	return result, nil
}

// chatgptEarliestRefreshAt reads the stored gate. It arrives as epoch
// seconds (number) or an RFC3339 string, so both spellings are accepted.
func chatgptEarliestRefreshAt(v string) (time.Time, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return time.Time{}, false
	}
	if secs, err := strconv.ParseFloat(v, 64); err == nil && secs > 0 {
		return time.Unix(int64(secs), 0), true
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t, true
	}
	return time.Time{}, false
}

// chatgptRefreshErrorCode pulls the OAuth error code out of a refused
// refresh body, tolerating both the flat ("error": "invalid_grant") and the
// nested ("error": {"code": ...}) spelling.
func chatgptRefreshErrorCode(body []byte) string {
	var wire struct {
		Error any `json:"error"`
	}
	if json.Unmarshal(body, &wire) != nil {
		return ""
	}
	switch v := wire.Error.(type) {
	case string:
		return v
	case map[string]any:
		if code, ok := v["code"].(string); ok {
			return code
		}
	}
	return ""
}
