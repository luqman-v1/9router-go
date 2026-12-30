package oauth

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"9router/proxy/internal/providers"
)

func init() {
	Register("workbuddy", refreshWorkBuddy)
}

// workbuddyRefreshURL is the gateway's refresh endpoint. A var so tests can
// point the refresher at a fake upstream.
var workbuddyRefreshURL = providers.WorkBuddyRefreshURL()

// WorkBuddy (Tencent) refresh (upstream decolua/9router 91c02d64,
// open-sse/services/tokenRefresh/providers.js refreshWorkbuddyToken): the
// refresh token rides the X-Refresh-Token header rather than the form body,
// and the envelope is the gateway's own {code, data} shape rather than an
// OAuth error document. A separate product from CodeBuddy CN/Intl, so it
// keeps its own refresher rather than sharing codebuddy's.

func refreshWorkBuddy(ctx context.Context, p *Params) (*TokenResult, error) {
	if p.RefreshToken == "" {
		return nil, fmt.Errorf("workbuddy refresh has no refresh token")
	}
	headers := providers.WorkBuddyClientHeaders()
	headers["Content-Type"] = "application/json"
	headers["Accept"] = "application/json"
	headers["X-Refresh-Token"] = p.RefreshToken

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, workbuddyRefreshURL, strings.NewReader("{}"))
	if err != nil {
		return nil, fmt.Errorf("workbuddy create request: %w", err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := refreshHTTPClient(p.Client).Do(req)
	if err != nil {
		return nil, fmt.Errorf("workbuddy POST: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRefreshBodyBytes))
	if err != nil {
		return nil, fmt.Errorf("workbuddy read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &providers.OAuthRefreshError{Status: resp.StatusCode, Body: truncateBody(body)}
	}

	var wire struct {
		Code int `json:"code"`
		Data struct {
			AccessToken  string `json:"accessToken"`
			RefreshToken string `json:"refreshToken"`
			ExpiresIn    int    `json:"expiresIn"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		return nil, fmt.Errorf("workbuddy parse: %w", err)
	}
	if wire.Code != 0 || wire.Data.AccessToken == "" {
		return nil, &providers.OAuthRefreshError{
			Status: http.StatusBadGateway,
			Body:   fmt.Sprintf("workbuddy refresh returned no token (code %d)", wire.Code),
		}
	}
	out := &TokenResult{
		AccessToken:  wire.Data.AccessToken,
		RefreshToken: wire.Data.RefreshToken,
		ExpiresIn:    wire.Data.ExpiresIn,
	}
	if out.RefreshToken == "" {
		// The gateway may rotate the refresh token; keep the stored one when
		// it does not, the way the other refreshers do.
		out.RefreshToken = p.RefreshToken
	}
	if out.ExpiresIn <= 0 {
		// Long-lived gateway token; a zero expiry would stamp expiresAt=now
		// and re-select this row on every background tick.
		out.ExpiresIn = int((365 * 24 * time.Hour).Seconds())
	}
	return out, nil
}
