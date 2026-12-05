package oauth

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"9router/proxy/internal/providers"
)

func postJSON(ctx context.Context, url string, body any, headers map[string]string) (map[string]any, int, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := deviceClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	var data map[string]any
	if err := json.Unmarshal(out, &data); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("invalid JSON: %s", firstLine(string(out), 200))
	}
	return data, resp.StatusCode, nil
}

func postForm(ctx context.Context, url string, form url.Values, headers map[string]string) (map[string]any, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := deviceClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	var data map[string]any
	if err := json.Unmarshal(out, &data); err != nil {
		return map[string]any{"_raw": string(out)}, resp.StatusCode, nil
	}
	return data, resp.StatusCode, nil
}

func getJSON(ctx context.Context, url string, headers map[string]string) (map[string]any, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := deviceClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	var data map[string]any
	if err := json.Unmarshal(out, &data); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("invalid JSON")
	}
	return data, resp.StatusCode, nil
}

// --- qoder: local PKCE + nonce, poll openapi.qoder.sh ---

// qoderLoginURL is the account-selection page for the provider's own
// deployment; Qoder CN and Qoder Teams sign in on qoder.com.cn.
func qoderLoginURL(provider string) string {
	if provider == "qoder-cn" || provider == "qoder-team" {
		return "https://qoder.com.cn/device/selectAccounts"
	}
	return "https://qoder.com/device/selectAccounts"
}

func qoderStart(ctx context.Context, provider string) (map[string]any, error) {
	verifier := pkceVerifier()
	challenge := sha256Base64(verifier)
	nonce, machineID := randomUUID(), randomUUID()
	loginURL := qoderLoginURL(provider)
	p := url.Values{
		"challenge": {challenge}, "challenge_method": {"S256"},
		"machine_id": {machineID}, "nonce": {nonce},
	}
	return map[string]any{
		"device_code": nonce, "user_code": strings.ToUpper(firstN(nonce, 8)),
		"verification_uri":          loginURL,
		"verification_uri_complete": loginURL + "?" + p.Encode(),
		"expires_in":                300, "interval": 2,
		"session": map[string]any{"nonce": nonce, "verifier": verifier, "machineId": machineID},
	}, nil
}

func firstN(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// --- kilocode: POST initiate, GET poll ---

func kilocodeStart(ctx context.Context) (map[string]any, error) {
	data, status, err := postJSON(ctx, "https://api.kilo.ai/api/device-auth/codes", map[string]string{}, nil)
	if err != nil {
		return nil, fmt.Errorf("device auth initiation failed: %w", err)
	}
	if status == http.StatusTooManyRequests {
		return nil, fmt.Errorf("too many pending authorization requests, try again later")
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("device auth initiation failed: status %d", status)
	}
	return map[string]any{
		"device_code": strVal(data, "code"), "user_code": strVal(data, "code"),
		"verification_uri":          strVal(data, "verificationUrl"),
		"verification_uri_complete": strVal(data, "verificationUrl"),
		"expires_in":                300, "interval": 3,
		"session": map[string]any{},
	}, nil
}

// --- grok-cli: standard device flow, referrer=grok-build ---

var grokcliUA = providers.GrokCLIPagerUserAgent

func grokcliStart(ctx context.Context) (map[string]any, error) {
	form := url.Values{
		"client_id": {"b1a00492-073a-47ea-816f-4c329264a828"},
		"scope":     {"openid profile email offline_access grok-cli:access api:access conversations:read conversations:write"},
		"referrer":  {"grok-build"},
	}
	data, status, err := postForm(ctx, "https://auth.x.ai/oauth2/device/code", form, map[string]string{"User-Agent": grokcliUA})
	if err != nil {
		return nil, fmt.Errorf("grok CLI device code request failed: %w", err)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("grok CLI device code request failed: status %d", status)
	}
	data["session"] = map[string]any{}
	return data, nil
}

// --- github: standard device flow ---

func githubStart(ctx context.Context) (map[string]any, error) {
	form := url.Values{"client_id": {"Iv1.b507a08c87ecfe98"}, "scope": {"read:user"}}
	data, status, err := postForm(ctx, "https://github.com/login/device/code", form, nil)
	if err != nil {
		return nil, fmt.Errorf("device code request failed: %w", err)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("device code request failed: status %d", status)
	}
	data["session"] = map[string]any{}
	return data, nil
}

// --- kiro: AWS SSO OIDC register + device ---

func kiroStart(ctx context.Context, region, startURL, authMethod string) (map[string]any, error) {
	if strings.TrimSpace(region) == "" {
		region = "us-east-1"
	}
	if !awsRegionPattern.MatchString(region) {
		return nil, fmt.Errorf("invalid region")
	}
	if strings.TrimSpace(startURL) == "" {
		startURL = "https://view.awsapps.com/start"
	}
	if authMethod != "idc" {
		authMethod = "builder-id"
	}
	reg, status, err := postJSON(ctx, "https://oidc."+region+".amazonaws.com/client/register", map[string]any{
		"clientName": "kiro-oauth-client", "clientType": "public",
		"scopes":     []string{"codewhisperer:completions", "codewhisperer:analysis", "codewhisperer:conversations"},
		"grantTypes": []string{"urn:ietf:params:oauth:grant-type:device_code", "refresh_token"},
		"issuerUrl":  "https://identitycenter.amazonaws.com/ssoins-722374e8c3c8e6c6",
	}, nil)
	if err != nil {
		return nil, fmt.Errorf("client registration failed: %w", err)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("client registration failed: status %d", status)
	}
	dev, status, err := postJSON(ctx, "https://oidc."+region+".amazonaws.com/device_authorization", map[string]any{
		"clientId": strVal(reg, "clientId"), "clientSecret": strVal(reg, "clientSecret"), "startUrl": startURL,
	}, nil)
	if err != nil {
		return nil, fmt.Errorf("device authorization failed: %w", err)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("device authorization failed: status %d", status)
	}
	interval := 5
	if v, ok := dev["interval"].(float64); ok && v > 0 {
		interval = int(v)
	}
	return map[string]any{
		"device_code": strVal(dev, "deviceCode"), "user_code": strVal(dev, "userCode"),
		"verification_uri":          strVal(dev, "verificationUri"),
		"verification_uri_complete": strVal(dev, "verificationUriComplete"),
		"expires_in":                dev["expiresIn"],
		"interval":                  interval,
		"session": map[string]any{
			"clientId": strVal(reg, "clientId"), "clientSecret": strVal(reg, "clientSecret"),
			"region": region, "authMethod": authMethod, "startUrl": startURL,
		},
	}, nil
}

// --- kimi: device flow with X-Msh headers ---

func kimiHeaders(deviceID string) map[string]string {
	if strings.TrimSpace(deviceID) == "" {
		deviceID = randomUUID()
	}
	return map[string]string{
		"X-Msh-Platform": "9router", "X-Msh-Version": "1.0",
		"X-Msh-Device-Name": "unknown", "X-Msh-Device-Model": "server",
		"X-Msh-Device-Id": strings.TrimSpace(deviceID),
	}
}

func kimiStart(ctx context.Context) (map[string]any, error) {
	deviceID := randomUUID()
	form := url.Values{"client_id": {"17e5f671-d194-4dfb-9706-5516cb48c098"}}
	data, status, err := postForm(ctx, "https://auth.kimi.com/api/oauth/device_authorization", form, kimiHeaders(deviceID))
	if err != nil {
		return nil, fmt.Errorf("device code request failed: %w", err)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("device code request failed: status %d", status)
	}
	data["session"] = map[string]any{"deviceId": deviceID}
	return data, nil
}

// --- codebuddy: state + authUrl, GET poll by state ---

func codebuddyVariant(provider string) (base, ua, domain, platform string) {
	if provider == "codebuddy-intl" {
		return "https://www.codebuddy.ai", "IDE/2.63.2 CodeBuddy/2.63.2", "www.codebuddy.ai", "ide"
	}
	return "https://copilot.tencent.com", "CLI/2.63.2 CodeBuddy/2.63.2", "copilot.tencent.com", "CLI"
}

func codebuddyStart(ctx context.Context, provider string) (map[string]any, error) {
	base, ua, domain, platform := codebuddyVariant(provider)
	headers := map[string]string{
		"User-Agent": ua, "X-Requested-With": "XMLHttpRequest",
		"X-Domain": domain, "X-No-Authorization": "true", "X-No-User-Id": "true", "X-Product": "SaaS",
	}
	data, status, err := postJSON(ctx, base+"/v2/plugin/auth/state?platform="+platform, map[string]string{}, headers)
	if err != nil {
		return nil, fmt.Errorf("CodeBuddy state request failed: %w", err)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("CodeBuddy state request failed: status %d", status)
	}
	var code float64
	if c, ok := data["code"].(float64); ok {
		code = c
	}
	inner, _ := data["data"].(map[string]any)
	state, authURL := strVal(inner, "state"), strVal(inner, "authUrl")
	if code != 0 || state == "" || authURL == "" {
		return nil, fmt.Errorf("CodeBuddy state error: %v", strVal(data, "msg"))
	}
	return map[string]any{
		"device_code": state, "user_code": "",
		"verification_uri": authURL, "verification_uri_complete": authURL,
		"interval": 5, "session": map[string]any{},
	}, nil
}
