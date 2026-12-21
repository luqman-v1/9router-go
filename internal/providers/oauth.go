package providers

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"9router/proxy/internal/handlerutil"
)

// OAuthClientConfig holds OAuth app credentials for token refresh.
type OAuthClientConfig struct {
	ClientID     string
	ClientSecret string
	TokenURL     string
}

// OAuthConnectionData holds the persisted OAuth fields inside ConnectionData.
type OAuthConnectionData struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	ExpiresAt    string `json:"expiresAt"` // RFC3339 / ISO 8601
	ProjectID    string `json:"projectId"`
}

// OAuthTokenResponse is the JSON response from a token refresh endpoint.
type OAuthTokenResponse struct {
	AccessToken string `json:"access_token"`
	// Rotating providers (kimi-coding, qoder, codebuddy, cline) hand back a
	// new refresh grant on every refresh; dropping it strands the stored one.
	RefreshToken string `json:"refresh_token,omitempty"`
	ExpiresIn    int    `json:"expires_in"`
	Scope        string `json:"scope,omitempty"`
	TokenType    string `json:"token_type,omitempty"`
}

// KnownOAuthConfigs maps provider IDs to their OAuth client configuration for token refresh.
// Client secrets should be set via environment variables.
var KnownOAuthConfigs = map[string]OAuthClientConfig{
	"antigravity": {
		ClientID:     envOr("ANTIGRAVITY_OAUTH_CLIENT_ID", "1071006060591-tmhssin2h21lcre235vtolojh4g403ep.apps.googleusercontent.com"),
		ClientSecret: envOr("ANTIGRAVITY_OAUTH_CLIENT_SECRET", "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"),
		TokenURL:     "https://oauth2.googleapis.com/token",
	},
	// agy-acp signs in with the same Google OAuth client as antigravity: the
	// agy CLI accepts those consumer tokens. Its own entry keeps refresh
	// working for agy-acp connections without touching antigravity rows.
	"agy-acp": {
		ClientID:     envOr("ANTIGRAVITY_OAUTH_CLIENT_ID", "1071006060591-tmhssin2h21lcre235vtolojh4g403ep.apps.googleusercontent.com"),
		ClientSecret: envOr("ANTIGRAVITY_OAUTH_CLIENT_SECRET", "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"),
		TokenURL:     "https://oauth2.googleapis.com/token",
	},
	"xai": {
		ClientID:     envOr("XAI_OAUTH_CLIENT_ID", "b1a00492-073a-47ea-816f-4c329264a828"),
		ClientSecret: envOr("XAI_OAUTH_CLIENT_SECRET", ""),
		TokenURL:     "https://auth.x.ai/oauth2/token",
	},
	"codex": {
		ClientID:     envOr("CODEX_OAUTH_CLIENT_ID", "app_EMoamEEZ73f0CkXaXp7hrann"),
		ClientSecret: envOr("CODEX_OAUTH_CLIENT_SECRET", ""),
		TokenURL:     "https://auth.openai.com/oauth/token",
	},
	"github": {
		ClientID:     envOr("GITHUB_OAUTH_CLIENT_ID", "Iv1.b507a08c87ecfe98"),
		ClientSecret: envOr("GITHUB_OAUTH_CLIENT_SECRET", ""),
		TokenURL:     "https://github.com/login/oauth/access_token",
	},
	"iflow": {
		ClientID:     envOr("IFLOW_OAUTH_CLIENT_ID", "10009311001"),
		ClientSecret: envOr("IFLOW_OAUTH_CLIENT_SECRET", "4Z3YjXycVsQvyGF1etiNlIBB4RsqSDtW"),
		TokenURL:     "https://iflow.cn/oauth/token",
	},
	"gemini-cli": {
		ClientID:     envOr("GEMINI_CLI_OAUTH_CLIENT_ID", "681255809395-oo8ft2oprdrnp9e3aqf6av3hmdib135j.apps.googleusercontent.com"),
		ClientSecret: envOr("GEMINI_CLI_OAUTH_CLIENT_SECRET", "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"),
		TokenURL:     "https://oauth2.googleapis.com/token",
	},
	"kimi-coding": {
		ClientID:     envOr("KIMI_CODING_OAUTH_CLIENT_ID", ""),
		ClientSecret: envOr("KIMI_CODING_OAUTH_CLIENT_SECRET", ""),
		TokenURL:     "https://auth.kimi.com/api/oauth/token",
	},
	"qoder": {
		ClientID:     envOr("QODER_OAUTH_CLIENT_ID", ""),
		ClientSecret: envOr("QODER_OAUTH_CLIENT_SECRET", ""),
		TokenURL:     "https://center.qoder.sh/algo/api/v3/user/refresh_token",
	},
	"qoder-cn": {
		ClientID:     envOr("QODER_CN_OAUTH_CLIENT_ID", ""),
		ClientSecret: envOr("QODER_CN_OAUTH_CLIENT_SECRET", ""),
		TokenURL:     "https://gateway.qoder.com.cn/algo/api/v3/user/refresh_token",
	},
	"qoder-team": {
		ClientID:     envOr("QODER_TEAM_OAUTH_CLIENT_ID", ""),
		ClientSecret: envOr("QODER_TEAM_OAUTH_CLIENT_SECRET", ""),
		TokenURL:     "https://gateway.qoder.com.cn/algo/api/v3/user/refresh_token",
	},
	"codebuddy-cn": {
		ClientID:     envOr("CODEBUDDY_CN_OAUTH_CLIENT_ID", ""),
		ClientSecret: envOr("CODEBUDDY_CN_OAUTH_CLIENT_SECRET", ""),
		TokenURL:     "https://copilot.tencent.com/v2/plugin/auth/token/refresh",
	},
	"codebuddy-intl": {
		ClientID:     envOr("CODEBUDDY_INTL_OAUTH_CLIENT_ID", ""),
		ClientSecret: envOr("CODEBUDDY_INTL_OAUTH_CLIENT_SECRET", ""),
		TokenURL:     "https://copilot.tencent.com/v2/plugin/auth/token/refresh",
	},
	"cline": {
		ClientID:     envOr("CLINE_OAUTH_CLIENT_ID", ""),
		ClientSecret: envOr("CLINE_OAUTH_CLIENT_SECRET", ""),
		TokenURL:     "https://api.cline.bot/api/v1/auth/refresh",
	},
	// Google AI Ultra plan (per-user quota) — the client Google's own
	// plan-enabled clients register. The grant is DPoP-bound, so its
	// refresher lives in internal/proxy/oauth/google_ai_plan.go and is
	// registered there before RegisterAll walks this map.
	//
	// Both credentials default empty and come from the environment, the way
	// kimi-coding, qoder, codebuddy-* and cline do: GitHub push protection
	// rejects the public client id and the client secret as new literals
	// (upstream ships both in its JS registry file), so an operator sets
	// GOOGLE_AI_PLAN_OAUTH_CLIENT_ID / _SECRET from that file. The sign-in
	// handler names both when they are missing rather than building a
	// consent URL Google would refuse.
	"google-ai-plan": {
		ClientID:     envOr("GOOGLE_AI_PLAN_OAUTH_CLIENT_ID", ""),
		ClientSecret: envOr("GOOGLE_AI_PLAN_OAUTH_CLIENT_SECRET", ""),
		TokenURL:     "https://oauth2.googleapis.com/token",
	},
	"clinepass": {
		ClientID:     envOr("CLINE_OAUTH_CLIENT_ID", ""),
		ClientSecret: envOr("CLINE_OAUTH_CLIENT_SECRET", ""),
		TokenURL:     "https://api.cline.bot/api/v1/auth/refresh",
	},
}

// TokenRefreshLead mirrors upstream TOKEN_EXPIRY_BUFFER_MS
// (open-sse/services/tokenRefresh.js): the lead a provider with no explicit
// window falls back to.
const TokenRefreshLead = 5 * time.Minute

// RefreshLeadMs mirrors the registry's `oauth.refreshLeadMs` field: how long
// before an access token expires that provider is refreshed. Upstream derives
// the same table from PROVIDER_OAUTH (open-sse/config/appConstants.js), so
// these entries are comparable with the registry entry by entry.
var RefreshLeadMs = map[string]time.Duration{
	"antigravity": 5 * time.Minute,
	"claude":      4 * time.Hour,
	"codex":       10 * time.Minute,
	"grok-cli":    5 * time.Minute,
	"iflow":       24 * time.Hour,
	"kimi":        5 * time.Minute,
	// Legacy id after the kimi-coding → kimi merge; upstream's getRefreshLeadMs
	// maps it onto kimi's entry rather than dropping back to the default.
	"kimi-coding": 5 * time.Minute,
	// MiniMax Code access tokens live ~1h; upstream renews 10 minutes early
	// (registry `oauth.refreshLeadMs`, decolua/9router minimax-code.js).
	"minimax-code":        10 * time.Minute,
	"minimax-code-global": 10 * time.Minute,
}

// RefreshLead reports how long before expiresAt a connection is refreshed.
func RefreshLead(provider string) time.Duration {
	if lead, ok := RefreshLeadMs[ResolveAlias(provider)]; ok {
		return lead
	}
	return TokenRefreshLead
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

const maxOAuthRefreshBodyBytes = 1 << 20

var oauthRefreshClient = &http.Client{Timeout: 15 * time.Second}

// RefreshToken performs an OAuth token refresh for the given provider configuration.
// Returns the new access token and expires_in duration.
func RefreshToken(cfg OAuthClientConfig, refreshToken string) (*OAuthTokenResponse, error) {
	return RefreshTokenWithContext(context.Background(), cfg, refreshToken)
}

// RefreshTokenWithContext performs an OAuth token refresh bound to ctx.
// Returns the new access token and expires_in duration.
func RefreshTokenWithContext(ctx context.Context, cfg OAuthClientConfig, refreshToken string) (*OAuthTokenResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	values := url.Values{
		"client_id":     {cfg.ClientID},
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
	}
	// Omit an empty client_secret the way internal/proxy/oauth standard.go
	// does: public-client providers (kimi-coding, qoder, cline) are sent the
	// parameter only when a secret is actually configured.
	if cfg.ClientSecret != "" {
		values.Set("client_secret", cfg.ClientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.TokenURL, strings.NewReader(values.Encode()))
	if err != nil {
		return nil, fmt.Errorf("OAuth refresh request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := oauthRefreshClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("OAuth refresh POST: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxOAuthRefreshBodyBytes))
	if err != nil {
		return nil, fmt.Errorf("read OAuth response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		snippet := string(body)
		if len(snippet) > 200 {
			snippet = snippet[:200]
		}
		return nil, &OAuthRefreshError{Status: resp.StatusCode, Body: snippet}
	}

	return ParseRefreshResponse(body)
}

// ParseOAuthConnection extracts OAuth fields from a ConnectionData blob.
func ParseOAuthConnection(data map[string]any) *OAuthConnectionData {
	if data == nil {
		return nil
	}
	return &OAuthConnectionData{
		AccessToken:  handlerutil.GetString(data, "accessToken"),
		RefreshToken: handlerutil.GetString(data, "refreshToken"),
		ExpiresAt:    handlerutil.GetString(data, "expiresAt"),
		ProjectID:    handlerutil.GetString(data, "projectId"),
	}
}

// IsExpired checks if the OAuth token is expired or will expire within 60 seconds.
func (o *OAuthConnectionData) IsExpired() bool {
	if o.ExpiresAt == "" {
		return false
	}
	exp, err := time.Parse(time.RFC3339, o.ExpiresAt)
	if err != nil {
		return true
	}
	return time.Now().After(exp.Add(-60 * time.Second))
}

// BuildRefreshPayload builds the URL-encoded form body for a token refresh request.
func (c *OAuthClientConfig) BuildRefreshPayload(refreshToken string) string {
	return url.Values{
		"client_id":     {c.ClientID},
		"client_secret": {c.ClientSecret},
		"refresh_token": {refreshToken},
		"grant_type":    {"refresh_token"},
	}.Encode()
}

// ParseRefreshResponse parses the JSON response from a token refresh endpoint.
func ParseRefreshResponse(body []byte) (*OAuthTokenResponse, error) {
	var resp OAuthTokenResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("parse OAuth response: %w", err)
	}
	if resp.AccessToken == "" {
		return nil, fmt.Errorf("empty access token in OAuth response")
	}
	return &resp, nil
}

// BuildConnectionUpdate builds a partial ConnectionData map for DB update.
func (r *OAuthTokenResponse) BuildConnectionUpdate() map[string]any {
	update := map[string]any{
		"accessToken": r.AccessToken,
		"expiresAt":   time.Now().Add(time.Duration(r.ExpiresIn) * time.Second).Format(time.RFC3339),
	}
	// Only when rotated: omitting the key keeps the refresh token already
	// stored on the connection instead of overwriting it with nothing.
	if r.RefreshToken != "" {
		update["refreshToken"] = r.RefreshToken
	}
	return update
}
