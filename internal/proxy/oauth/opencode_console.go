package oauth

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"

	"9router/proxy/internal/providers"
)

func init() {
	// Go and Zen share one Console device grant and one token pair, so both
	// lanes refresh through the same Console endpoint (upstream decolua/9router
	// 3fd1242, open-sse/services/tokenRefresh.js REFRESH_HANDLERS).
	Register("opencode-go", refreshOpencodeConsole)
	Register("opencode-zen", refreshOpencodeConsole)
}

// opencodeConsoleTokenURL is the Console device-token endpoint, which answers
// both the device-code grant and the refresh grant. A var so tests can point
// the refresher at a fake upstream.
var opencodeConsoleTokenURL = "https://opencode.ai/console/auth/device/token"

const (
	// opencodeConsoleClientID is the public device-flow client id the
	// official CLI and desktop app share.
	opencodeConsoleClientID = "opencode-cli"
	// opencodeConsoleUserAgent is the CLI's own agent string; the Console
	// rejects the default Go agent on the device endpoints.
	opencodeConsoleUserAgent = "opencode/1.18.31"
	// opencodeConsoleDefaultExpiresIn covers an answer that omits
	// expires_in. Storing zero would stamp expiresAt=now and re-select the
	// connection on every background tick.
	opencodeConsoleDefaultExpiresIn = 3600
)

// refreshOpencodeConsole ports upstream refreshOpencodeToken: the request and
// the answer are JSON rather than form-encoded, the refresh token is posted
// beside the client id, and the Console rotates both tokens — a refreshed Go
// connection is a refreshed Zen connection. A 400 whose body names
// invalid_grant is the one answer that means the sign-in is gone; the shared
// OAuthRefreshError carries it so IsRefreshGrantDead stops re-spending the
// grant, and every other failure (5xx, transport, parse) stays transient.
func refreshOpencodeConsole(ctx context.Context, p *Params) (*TokenResult, error) {
	if p.RefreshToken == "" {
		return nil, fmt.Errorf("opencode console refresh has no refresh token")
	}
	payload, err := json.Marshal(map[string]any{
		"grant_type":    "refresh_token",
		"refresh_token": p.RefreshToken,
		"client_id":     opencodeConsoleClientID,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, opencodeConsoleTokenURL, strings.NewReader(string(payload)))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", opencodeConsoleUserAgent)

	resp, err := refreshHTTPClient(p.Client).Do(req)
	if err != nil {
		return nil, fmt.Errorf("POST: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRefreshBodyBytes))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}

	var wire struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
		OrgID        string `json:"org_id"`
		Error        string `json:"error"`
	}
	// The body is read before the status is judged so a rejected grant's
	// error field reaches the classification even when the document is not
	// the token shape (a WAF page, an HTML error).
	parseErr := json.Unmarshal(body, &wire)
	if resp.StatusCode != http.StatusOK || wire.Error != "" {
		status := resp.StatusCode
		if wire.Error == "invalid_grant" {
			status = http.StatusBadRequest
		} else if status == http.StatusOK {
			status = http.StatusBadGateway
		}
		return nil, &providers.OAuthRefreshError{Status: status, Body: truncateBody(body)}
	}
	if parseErr != nil {
		return nil, fmt.Errorf("parse response: %w", parseErr)
	}
	if wire.AccessToken == "" {
		return nil, fmt.Errorf("empty access token")
	}

	out := &TokenResult{
		AccessToken:  wire.AccessToken,
		RefreshToken: wire.RefreshToken,
		ExpiresIn:    wire.ExpiresIn,
	}
	if out.RefreshToken == "" {
		// The Console may rotate the refresh token; keep the stored one when
		// the answer omits it, the way the other refreshers do.
		out.RefreshToken = p.RefreshToken
	}
	if out.ExpiresIn <= 0 {
		out.ExpiresIn = opencodeConsoleDefaultExpiresIn
	}
	if wire.OrgID != "" {
		out.ProviderSpecificData = map[string]any{"orgId": wire.OrgID}
	}
	return out, nil
}
