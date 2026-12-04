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
	"strings"
)

func kilocodePoll(ctx context.Context, code string) (deviceTokens, error) {
	var t deviceTokens
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.kilo.ai/api/device-auth/codes/"+code, nil)
	req.Header.Set("Accept", "application/json")
	resp, err := deviceClient.Do(req)
	if err != nil {
		return t, fmt.Errorf("poll_failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case 202:
		return t, fmt.Errorf("authorization_pending")
	case 403:
		return t, fmt.Errorf("access_denied: authorization denied by user")
	case 410:
		return t, fmt.Errorf("expired_token: authorization code expired")
	}
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return t, fmt.Errorf("poll_failed: %d", resp.StatusCode)
	}
	var data map[string]any
	if json.Unmarshal(out, &data) != nil {
		return t, fmt.Errorf("poll_failed: invalid JSON")
	}
	if strVal(data, "status") != "approved" || strVal(data, "token") == "" {
		return t, fmt.Errorf("authorization_pending")
	}
	t.access = strVal(data, "token")
	t.email = strVal(data, "userEmail")
	if ui, _, _ := getJSON(ctx, "https://api.kilo.ai/api/profile",
		map[string]string{"Authorization": "Bearer " + t.access}); ui != nil {
		if orgs, ok := ui["organizations"].([]any); ok && len(orgs) > 0 {
			if m, ok := orgs[0].(map[string]any); ok {
				t.extra = map[string]any{"orgId": strVal(m, "id")}
			}
		}
	}
	return t, nil
}

func grokcliPoll(ctx context.Context, code string) (deviceTokens, error) {
	var t deviceTokens
	form := url.Values{
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
		"device_code": {code}, "client_id": {"b1a00492-073a-47ea-816f-4c329264a828"},
	}
	data, _, err := postForm(ctx, "https://auth.x.ai/oauth2/token", form, map[string]string{"User-Agent": grokcliUA})
	if err != nil {
		return t, fmt.Errorf("poll_failed: %w", err)
	}
	if e := strVal(data, "error"); e == "authorization_pending" || e == "slow_down" {
		if inv, ok := data["interval"].(float64); ok && inv > 0 {
			t.interval = int(inv)
		}
		return t, errors.New(e)
	}
	t.access = strVal(data, "access_token")
	t.refresh = strVal(data, "refresh_token")
	if t.access == "" {
		if e := strVal(data, "error"); e != "" {
			return t, fmt.Errorf("%s: %s", e, strVal(data, "error_description"))
		}
		return t, fmt.Errorf("authorization_pending")
	}
	if ui, _, _ := getJSON(ctx, "https://cli-chat-proxy.grok.com/v1/user",
		map[string]string{"Authorization": "Bearer " + t.access}); ui != nil {
		t.email = strVal(ui, "email")
		t.name = strVal(ui, "name", "username")
	}
	return t, nil
}

func githubPoll(ctx context.Context, code string) (deviceTokens, error) {
	var t deviceTokens
	form := url.Values{
		"client_id": {"Iv1.b507a08c87ecfe98"}, "device_code": {code},
		"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"},
	}
	data, _, err := postForm(ctx, "https://github.com/login/oauth/access_token", form, nil)
	if err != nil {
		return t, fmt.Errorf("poll_failed: %w", err)
	}
	if e := strVal(data, "error"); e == "authorization_pending" || e == "slow_down" {
		if inv, ok := data["interval"].(float64); ok && inv > 0 {
			t.interval = int(inv)
		}
		return t, errors.New(e)
	}
	t.access = strVal(data, "access_token")
	t.refresh = strVal(data, "refresh_token")
	if t.access == "" {
		if e := strVal(data, "error"); e != "" {
			return t, fmt.Errorf("%s: %s", e, strVal(data, "error_description"))
		}
		return t, fmt.Errorf("authorization_pending")
	}
	ghH := map[string]string{
		"Authorization": "Bearer " + t.access, "X-GitHub-Api-Version": "2022-11-28",
		"User-Agent": "GitHubCopilotChat/0.26.7",
	}
	var copilot, user map[string]any
	copilot, _, _ = getJSON(ctx, "https://api.github.com/copilot_internal/v2/token", ghH)
	user, _, _ = getJSON(ctx, "https://api.github.com/user", ghH)
	t.email = strVal(user, "email")
	t.name = strVal(user, "name", "login")
	t.extra = map[string]any{
		"copilotToken":          strVal(copilot, "token"),
		"copilotTokenExpiresAt": strVal(copilot, "expires_at"),
		"githubUserId":          user["id"], "githubLogin": strVal(user, "login"),
		"githubName": strVal(user, "name"), "githubEmail": strVal(user, "email"),
	}
	return t, nil
}

func kiroPoll(ctx context.Context, session map[string]any, code string) (deviceTokens, error) {
	var t deviceTokens
	region, _ := session["region"].(string)
	if region == "" {
		region = "us-east-1"
	}
	if !awsRegionPattern.MatchString(region) {
		return t, fmt.Errorf("invalid region")
	}
	data, _, err := postJSON(ctx, "https://oidc."+region+".amazonaws.com/token", map[string]any{
		"clientId": strVal(session, "clientId"), "clientSecret": strVal(session, "clientSecret"),
		"deviceCode": code, "grantType": "urn:ietf:params:oauth:grant-type:device_code",
	}, nil)
	if err != nil {
		return t, fmt.Errorf("poll_failed: %w", err)
	}
	t.access = strVal(data, "accessToken", "access_token")
	t.refresh = strVal(data, "refreshToken", "refresh_token")
	if t.access == "" {
		if e := strVal(data, "error"); e != "" {
			return t, fmt.Errorf("%s: %s", e, strVal(data, "error_description", "message"))
		}
		return t, fmt.Errorf("authorization_pending")
	}
	t.email = extractEmailFromJWT(t.access)
	t.extra = map[string]any{
		"clientId": strVal(session, "clientId"), "clientSecret": strVal(session, "clientSecret"),
		"region": region, "authMethod": strVal(session, "authMethod"), "startUrl": strVal(session, "startUrl"),
	}
	if arn := kiroProfileArn(ctx, t.access); arn != "" {
		t.extra["profileArn"] = arn
	}
	return t, nil
}

func kiroProfileArn(ctx context.Context, accessToken string) string {
	body, _ := json.Marshal(map[string]any{"maxResults": 10})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://codewhisperer.us-east-1.amazonaws.com/ListAvailableProfiles", bytes.NewReader(body))
	if err != nil {
		return ""
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+accessToken)
	resp, err := deviceClient.Do(req)
	if err != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var data struct {
		Profiles []struct {
			Arn string `json:"arn"`
		} `json:"profiles"`
	}
	if json.Unmarshal(out, &data) != nil {
		return ""
	}
	for _, p := range data.Profiles {
		if strings.TrimSpace(p.Arn) != "" {
			return strings.TrimSpace(p.Arn)
		}
	}
	return ""
}

func kimiPoll(ctx context.Context, session map[string]any, code string) (deviceTokens, error) {
	var t deviceTokens
	deviceID, _ := session["deviceId"].(string)
	form := url.Values{
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
		"client_id":   {"17e5f671-d194-4dfb-9706-5516cb48c098"},
		"device_code": {code},
	}
	data, _, err := postForm(ctx, "https://auth.kimi.com/api/oauth/token", form, kimiHeaders(deviceID))
	if err != nil {
		return t, fmt.Errorf("poll_failed: %w", err)
	}
	if e := strVal(data, "error"); e == "authorization_pending" || e == "slow_down" {
		return t, errors.New(e)
	}
	t.access = strVal(data, "access_token")
	t.refresh = strVal(data, "refresh_token")
	if t.access == "" {
		if e := strVal(data, "error"); e != "" {
			return t, fmt.Errorf("%s: %s", e, strVal(data, "error_description"))
		}
		return t, fmt.Errorf("authorization_pending")
	}
	t.extra = map[string]any{"deviceId": deviceID}
	return t, nil
}

func codebuddyPoll(ctx context.Context, provider, state string) (deviceTokens, error) {
	var t deviceTokens
	base, ua, domain := "https://copilot.tencent.com", "CLI/2.63.2 CodeBuddy/2.63.2", "copilot.tencent.com"
	if provider == "codebuddy-intl" {
		base, ua, domain = "https://www.codebuddy.ai", "IDE/2.63.2 CodeBuddy/2.63.2", "www.codebuddy.ai"
	}
	headers := map[string]string{
		"Accept": "application/json", "User-Agent": ua, "X-Requested-With": "XMLHttpRequest",
		"X-Domain": domain, "X-No-Authorization": "true", "X-No-User-Id": "true",
		"X-No-Enterprise-Id": "true", "X-No-Department-Info": "true", "X-Product": "SaaS",
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v2/plugin/auth/token?state="+url.QueryEscape(state), nil)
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
		return t, nil
	}
	if code == 11217 {
		return t, fmt.Errorf("authorization_pending")
	}
	return t, fmt.Errorf("%s", strVal(data, "msg", "error"))
}
