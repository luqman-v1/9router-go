package oauth

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

// OpenCode Console device sign-in (upstream decolua/9router@3fd1242,
// src/lib/oauth/providers/opencode-console.js). One Console device grant
// serves BOTH opencode-go and opencode-zen: the Console account is the
// billing identity behind the Go subscription and the Zen pay-as-you-go key,
// and refreshing either mints both. The device-code request and the token
// exchange are JSON (not form-encoded) and every request carries the CLI's
// own User-Agent, which the Console rejects the default Go agent without.

// opencodeConsoleAPIBase is a var, not a const, so tests can point the flow
// at an httptest server instead of the vendor host.
var opencodeConsoleAPIBase = "https://opencode.ai/console"

const (
	// opencodeConsoleClientID is the public device-flow client id the
	// official CLI and desktop app share.
	opencodeConsoleClientID = "opencode-cli"
	// opencodeConsoleUserAgent is the CLI's own agent string.
	opencodeConsoleUserAgent = "opencode/1.18.31"
	// opencodeConsoleDeviceGrant is the RFC 8628 grant the token exchange
	// carries.
	opencodeConsoleDeviceGrant = "urn:ietf:params:oauth:grant-type:device_code"
	// opencodeConsoleExpiresInSeconds bounds a grant whose expires_in is
	// missing (upstream's 600s default).
	opencodeConsoleExpiresInSeconds = 600
	// opencodeConsolePollIntervalSeconds is the fallback poll interval when
	// the start response reports none (upstream's 5s default).
	opencodeConsolePollIntervalSeconds = 5
)

// opencodeConsoleStart asks the Console for a device code. The request body
// carries supports_org_scope so an organization member signs in with the
// workspace scope the CLI requests.
func opencodeConsoleStart(ctx context.Context) (map[string]any, error) {
	data, status, err := opencodeConsolePostJSON(ctx, "/auth/device/code", map[string]any{
		"client_id":          opencodeConsoleClientID,
		"supports_org_scope": true,
	})
	if err != nil {
		return nil, fmt.Errorf("OpenCode Console device code request failed: %w", err)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("OpenCode Console device code request failed (HTTP %d): %s",
			status, openDesignDetailText(data, "no detail"))
	}
	deviceCode := strVal(data, "device_code")
	userCode := strVal(data, "user_code")
	verificationURI := opencodeConsoleAbsoluteURL(strVal(data, "verification_uri"))
	if deviceCode == "" || userCode == "" || verificationURI == "" {
		return nil, errors.New("OpenCode Console device code response is missing device credentials")
	}
	expiresIn := opencodeConsoleExpiresInSeconds
	if v, ok := data["expires_in"].(float64); ok && v > 0 {
		expiresIn = int(v)
	}
	interval := opencodeConsolePollIntervalSeconds
	if v, ok := data["interval"].(float64); ok && v > 0 {
		interval = int(v)
	}
	return map[string]any{
		"device_code": deviceCode, "user_code": userCode,
		// The Console answers a relative verification path; the modal
		// renders whatever comes back, so resolve it against the server
		// here (upstream absoluteUrl).
		"verification_uri":          verificationURI,
		"verification_uri_complete": opencodeConsoleAbsoluteURL(strVal(data, "verification_uri_complete", "verification_uri")),
		"expires_in":                expiresIn,
		"interval":                  interval,
		"session":                   map[string]any{},
	}, nil
}

// opencodeConsolePoll trades the device code for the Console token pair.
// authorization_pending / slow_down keep the modal polling; a rejected or
// expired grant surfaces under the names the modal already stops on.
func opencodeConsolePoll(ctx context.Context, code string) (deviceTokens, error) {
	var t deviceTokens
	data, status, err := opencodeConsolePostJSON(ctx, "/auth/device/token", map[string]any{
		"grant_type":  opencodeConsoleDeviceGrant,
		"device_code": code,
		"client_id":   opencodeConsoleClientID,
	})
	if err != nil {
		// A transport failure must not end a sign-in the user may already
		// have approved in the browser; keep the caller polling.
		return t, fmt.Errorf("authorization_pending: %w", err)
	}
	if e := strVal(data, "error"); e == "authorization_pending" || e == "slow_down" {
		if inv, ok := data["interval"].(float64); ok && inv > 0 {
			t.interval = int(inv)
		}
		return t, errors.New(e)
	}
	// A non-200 without an OAuth error document (a WAF block, an HTML error
	// page) must surface; reporting it as pending would make the frontend
	// poll forever.
	if status != http.StatusOK && strVal(data, "error") == "" {
		return t, fmt.Errorf("poll_failed: Console token endpoint returned status %d", status)
	}
	t.access = strVal(data, "access_token")
	if t.access == "" {
		if e := strVal(data, "error"); e != "" {
			// The grant states that end the sign-in: the modal stops on
			// these instead of polling until the code expires.
			switch e {
			case "expired_token", "access_denied", "invalid_grant":
				return t, fmt.Errorf("%s: %s", e, strVal(data, "error_description"))
			}
			return t, errors.New("authorization_pending")
		}
		return t, errors.New("authorization_pending")
	}
	t.refresh = strVal(data, "refresh_token")
	if v, ok := data["expires_in"].(float64); ok && v > 0 {
		t.expiresIn = int(v)
	}
	// Identity and workspace enrich the connection label and the org scope;
	// a failure here must not discard an otherwise valid sign-in (upstream
	// pollToken's comment).
	member, _, _ := opencodeConsoleGetJSON(ctx, "/api/user", t.access)
	t.email = strVal(member, "email")
	t.extra = map[string]any{
		"authMethod": "oauth",
		"server":     opencodeConsoleAPIBase,
	}
	if accountID := strVal(member, "id"); accountID != "" {
		t.extra["accountId"] = accountID
	}
	if orgID, orgName := opencodeConsoleOrg(ctx, t.access, strVal(data, "org_id")); orgID != "" {
		t.extra["orgId"] = orgID
		t.extra["orgName"] = orgName
	}
	return t, nil
}

// opencodeConsolePostJSON issues one JSON POST carrying the CLI agent; the
// shared helpers already set the JSON content and accept types.
func opencodeConsolePostJSON(ctx context.Context, path string, body any) (map[string]any, int, error) {
	return postJSON(ctx, opencodeConsoleAPIBase+path, body, map[string]string{
		"User-Agent": opencodeConsoleUserAgent,
	})
}

// opencodeConsoleGetJSON issues one authenticated member read.
func opencodeConsoleGetJSON(ctx context.Context, path, accessToken string) (map[string]any, int, error) {
	return getJSON(ctx, opencodeConsoleAPIBase+path, map[string]string{
		"Authorization": "Bearer " + accessToken,
		"User-Agent":    opencodeConsoleUserAgent,
	})
}

// opencodeConsoleAbsoluteURL resolves a Console verification path against the
// server when it arrives relative (upstream absoluteUrl).
func opencodeConsoleAbsoluteURL(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if u, err := url.Parse(value); err == nil && u.IsAbs() {
		return value
	}
	return strings.TrimSuffix(opencodeConsoleAPIBase, "/") + "/" + strings.TrimPrefix(value, "/")
}

// opencodeConsoleOrg resolves the workspace the sign-in runs against: the org
// the token answer named wins, otherwise the first org by name then id
// (upstream pollToken's sort). A member with no org gets none.
func opencodeConsoleOrg(ctx context.Context, accessToken, wantID string) (string, string) {
	orgs := opencodeConsoleOrgs(ctx, accessToken)
	if len(orgs) == 0 {
		return "", ""
	}
	for _, org := range orgs {
		if wantID != "" && strVal(org, "id") == wantID {
			return strVal(org, "id"), strVal(org, "name")
		}
	}
	sort.SliceStable(orgs, func(i, j int) bool {
		if ni, nj := strVal(orgs[i], "name"), strVal(orgs[j], "name"); ni != nj {
			return ni < nj
		}
		return strVal(orgs[i], "id") < strVal(orgs[j], "id")
	})
	return strVal(orgs[0], "id"), strVal(orgs[0], "name")
}

// opencodeConsoleOrgs reads the member's workspaces. The Console answers the
// orgs route as a bare array; an {"orgs":[…]} envelope is tolerated so a
// wrapper change cannot silently drop the workspace scope.
func opencodeConsoleOrgs(ctx context.Context, accessToken string) []map[string]any {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, opencodeConsoleAPIBase+"/api/orgs", nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("User-Agent", opencodeConsoleUserAgent)
	resp, err := deviceClient.Do(req)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil
	}
	var list []map[string]any
	if json.Unmarshal(body, &list) == nil {
		return list
	}
	var wrapper struct {
		Orgs []map[string]any `json:"orgs"`
	}
	if json.Unmarshal(body, &wrapper) == nil {
		return wrapper.Orgs
	}
	return nil
}
