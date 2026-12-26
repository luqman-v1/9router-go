package oauth

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/config"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/outboundproxy"
	"9router/proxy/internal/providers"
)

var (
	googleOAuthAuthURL  = "https://accounts.google.com/o/oauth2/v2/auth"
	googleOAuthTokenURL = "https://oauth2.googleapis.com/token"
)

const defaultAntigravityProjectID = "aicode-consumers"

var defaultAntigravityScopes = []string{
	"https://www.googleapis.com/auth/cloud-platform",
	"https://www.googleapis.com/auth/userinfo.email",
	"https://www.googleapis.com/auth/userinfo.profile",
	"https://www.googleapis.com/auth/cclog",
	"https://www.googleapis.com/auth/experimentsandconfigs",
}

// pendingGoogleLogin is one in-flight Google consumer-OAuth sign-in: the
// PKCE verifier and redirect_uri issued together with its state. The
// exchange is only honored for a state that was issued here and has not
// expired (upstream decolua/9router 131e4476b pendingLogins parity).
type pendingGoogleLogin struct {
	verifier    string
	redirectURI string
	expiresAt   time.Time
}

const (
	googlePendingTTL = 5 * time.Minute
	googlePendingCap = 256
)

var (
	googlePendingMu sync.Mutex
	googlePending   = map[string]pendingGoogleLogin{}
)

func savePendingGoogleLogin(state, verifier, redirectURI string) {
	googlePendingMu.Lock()
	defer googlePendingMu.Unlock()
	now := time.Now()
	for id, entry := range googlePending {
		if now.After(entry.expiresAt) {
			delete(googlePending, id)
		}
	}
	if _, exists := googlePending[state]; !exists && len(googlePending) >= googlePendingCap {
		oldestID, oldestAt := "", time.Time{}
		for id, entry := range googlePending {
			if oldestID == "" || entry.expiresAt.Before(oldestAt) {
				oldestID, oldestAt = id, entry.expiresAt
			}
		}
		delete(googlePending, oldestID)
	}
	googlePending[state] = pendingGoogleLogin{
		verifier:    verifier,
		redirectURI: redirectURI,
		expiresAt:   now.Add(googlePendingTTL),
	}
}

// takePendingGoogleLogin consumes the entry for state: unknown, expired and
// already-used states all read as absent, so a state works exactly once.
func takePendingGoogleLogin(state string) (pendingGoogleLogin, bool) {
	googlePendingMu.Lock()
	defer googlePendingMu.Unlock()
	entry, ok := googlePending[state]
	delete(googlePending, state)
	if !ok || time.Now().After(entry.expiresAt) {
		return pendingGoogleLogin{}, false
	}
	return entry, true
}

func getAntigravityOAuthConfig() (clientID, clientSecret, tokenURL string) {
	clientID = "1071006060591-tmhssin2h21lcre235vtolojh4g403ep.apps.googleusercontent.com"
	clientSecret = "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"
	tokenURL = googleOAuthTokenURL

	if cfg, ok := providers.KnownOAuthConfigs["antigravity"]; ok {
		if cfg.ClientID != "" {
			clientID = cfg.ClientID
		}
		if cfg.ClientSecret != "" {
			clientSecret = cfg.ClientSecret
		}
		if cfg.TokenURL != "" && googleOAuthTokenURL == "https://oauth2.googleapis.com/token" {
			tokenURL = cfg.TokenURL
		}
	}
	if v := os.Getenv("ANTIGRAVITY_OAUTH_CLIENT_ID"); v != "" {
		clientID = v
	}
	if v := os.Getenv("ANTIGRAVITY_OAUTH_CLIENT_SECRET"); v != "" {
		clientSecret = v
	}
	return
}

func getAntigravityRedirectURI(r *http.Request) string {
	// A dashboard served through a reverse proxy loses its listener port, so
	// the browser would derive http://localhost:80/443/callback and the
	// callback page would never reach this gateway. In that mode the server
	// pins the loopback redirect to the actual listener port; the gateway's
	// /callback page records the code server-side and the dashboard picks it
	// up through /api/oauth/callback-result (cross-origin safe).
	if r.URL.Query().Get("proxy") == "1" {
		return fmt.Sprintf("http://localhost:%d/callback", config.LoadConfig().Port)
	}
	redirectURI := strings.TrimSpace(r.URL.Query().Get("redirect_uri"))
	if validRedirectURI(redirectURI) {
		return redirectURI
	}
	return "http://localhost:8080/callback"
}

func (h *OAuthHandler) HandleAntigravityAuthorize(w http.ResponseWriter, r *http.Request) {
	writeGoogleAuthorize(w, r)
}

func writeGoogleAuthorize(w http.ResponseWriter, r *http.Request) {
	clientID, _, _ := getAntigravityOAuthConfig()
	redirectURI := getAntigravityRedirectURI(r)

	scopes := defaultAntigravityScopes
	if customScope := r.URL.Query().Get("scope"); customScope != "" {
		scopes = strings.Split(customScope, " ")
	}

	state := r.URL.Query().Get("state")
	if state == "" {
		state = randomString(32)
	}

	verifier := pkceVerifier()
	savePendingGoogleLogin(state, verifier, redirectURI)

	params := url.Values{
		"client_id":     {clientID},
		"redirect_uri":  {redirectURI},
		"response_type": {"code"},
		"scope":         {strings.Join(scopes, " ")},
		"access_type":   {"offline"},
		"prompt":        {"consent"},
		"state":         {state},

		"code_challenge":        {sha256Base64(verifier)},
		"code_challenge_method": {"S256"},
	}

	authURL := googleOAuthAuthURL + "?" + params.Encode()

	if r.URL.Query().Get("redirect") == "true" {
		http.Redirect(w, r, authURL, http.StatusFound)
		return
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"url":         authURL,
		"redirectUrl": authURL,
		"authUrl":     authURL,
		"state":       state,
		"redirectUri": redirectURI,
	})
}

func (h *OAuthHandler) HandleAntigravityExchange(w http.ResponseWriter, r *http.Request) {
	h.exchangeGoogleCode(w, r, googleLoginTarget{
		provider:   "antigravity",
		idPrefix:   "ag-",
		namePrefix: "Antigravity",
		projectID:  defaultAntigravityProjectID,
	})
}

type googleLoginTarget struct {
	provider   string
	idPrefix   string
	namePrefix string
	projectID  string
}

type googleTokenData struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	TokenType    string `json:"token_type"`
	Scope        string `json:"scope"`
	IDToken      string `json:"id_token"`
}

func (h *OAuthHandler) exchangeGoogleCode(w http.ResponseWriter, r *http.Request, target googleLoginTarget) {
	if r.Method != http.MethodPost {
		handlerutil.WriteJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var body struct {
		Code        string `json:"code"`
		RedirectURI string `json:"redirectUri"`
		State       string `json:"state"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read request body")
		return
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	code := cleanAuthCode(body.Code)
	redirectURI := strings.TrimSpace(body.RedirectURI)
	if code == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing code parameter")
		return
	}
	if !validRedirectURI(redirectURI) {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing or invalid redirectUri")
		return
	}

	// The exchange must complete the sign-in this server issued: an unknown,
	// expired or replayed state has no verifier, and a redirect_uri that
	// differs from the issued one would let the code be cashed elsewhere.
	pending, ok := takePendingGoogleLogin(body.State)
	if !ok {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "unknown or expired login state; start the sign-in again")
		return
	}
	if pending.redirectURI != redirectURI {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "redirectUri does not match the issued login state")
		return
	}

	tokenData, ok := requestGoogleTokens(w, r, code, redirectURI, pending.verifier, target.provider)
	if !ok {
		return
	}
	h.storeGoogleConnection(r.Context(), w, tokenData, target)
}

// requestGoogleTokens performs the authorization-code exchange against the
// Google token endpoint. It writes the error response itself and returns
// ok=false on any failure.
func requestGoogleTokens(w http.ResponseWriter, r *http.Request, code, redirectURI, codeVerifier, provider string) (*googleTokenData, bool) {
	clientID, clientSecret, tokenURL := getAntigravityOAuthConfig()

	form := url.Values{
		"code":          {code},
		"client_id":     {clientID},
		"client_secret": {clientSecret},
		"redirect_uri":  {redirectURI},
		"grant_type":    {"authorization_code"},
		"code_verifier": {codeVerifier},
	}

	tokenReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to create token request")
		return nil, false
	}
	tokenReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	// No custom UA: the handler runs server-side against Google token
	// endpoints, and any router brand here is pure self-identification.
	// Go's default UA ("Go-http-client/2.0") is unbranded and sufficient.

	client := outboundproxy.HTTPClient(15 * time.Second)
	tokenResp, err := client.Do(tokenReq)
	if err != nil {
		log.Error("oauth", provider+" token exchange failed", "error", err)
		handlerutil.WriteJSONError(w, http.StatusBadGateway, provider+" token exchange failed")
		return nil, false
	}
	defer tokenResp.Body.Close()

	respBody, err := io.ReadAll(tokenResp.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadGateway, "failed to read token response")
		return nil, false
	}
	if tokenResp.StatusCode != http.StatusOK {
		// Never log the raw body: token responses carry access/refresh tokens.
		log.Warn("oauth", provider+" token exchange non-200", "status", tokenResp.StatusCode, "bytes", len(respBody))
		handlerutil.WriteJSONError(w, http.StatusBadGateway, fmt.Sprintf("token exchange returned status %d", tokenResp.StatusCode))
		return nil, false
	}

	var tokenData googleTokenData
	if err := json.Unmarshal(respBody, &tokenData); err != nil {
		log.Error("oauth", provider+" decode token response failed", "error", err)
		handlerutil.WriteJSONError(w, http.StatusBadGateway, "failed to decode token response")
		return nil, false
	}
	if tokenData.AccessToken == "" {
		handlerutil.WriteJSONError(w, http.StatusBadGateway, "missing access_token in token response")
		return nil, false
	}
	return &tokenData, true
}

func (h *OAuthHandler) storeGoogleConnection(ctx context.Context, w http.ResponseWriter, tokenData *googleTokenData, target googleLoginTarget) {
	email := ""
	if tokenData.IDToken != "" {
		email = extractEmailFromJWT(tokenData.IDToken)
	}

	connID := ""
	if email != "" {
		connID = target.idPrefix + shortHash(email)
	} else if tokenData.RefreshToken != "" {
		connID = target.idPrefix + shortHash(tokenData.RefreshToken)
	} else {
		connID = target.idPrefix + randomString(12)
	}

	connName := connectionDisplayName(target.provider, "", email, target.namePrefix)

	dataMap := map[string]any{
		"apiKey":      tokenData.AccessToken,
		"accessToken": tokenData.AccessToken,
		"tokenType":   tokenData.TokenType,
		"projectId":   target.projectID,
	}
	if tokenData.RefreshToken != "" {
		dataMap["refreshToken"] = tokenData.RefreshToken
	}
	if email != "" {
		dataMap["email"] = email
	}
	if tokenData.IDToken != "" {
		dataMap["idToken"] = tokenData.IDToken
	}
	if tokenData.Scope != "" {
		dataMap["scope"] = tokenData.Scope
	}
	if tokenData.ExpiresIn > 0 {
		dataMap["expiresAt"] = time.Now().Add(time.Duration(tokenData.ExpiresIn) * time.Second).UTC().Format(time.RFC3339)
	}

	dataBytes, err := json.Marshal(dataMap)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to marshal connection data")
		return
	}

	if h.Repo != nil {
		existing, _ := h.Repo.GetProviderConnectionByID(connID)
		if existing != nil {
			var existingData map[string]any
			if jerr := json.Unmarshal([]byte(existing.Data), &existingData); jerr == nil {
				if tokenData.RefreshToken == "" {
					if rt, ok := existingData["refreshToken"].(string); ok && rt != "" {
						dataMap["refreshToken"] = rt
					}
				}
				if pid, ok := existingData["projectId"].(string); ok && strings.TrimSpace(pid) != "" {
					dataMap["projectId"] = strings.TrimSpace(pid)
				} else if psd, ok := existingData["providerSpecificData"].(map[string]any); ok {
					if pid, ok := psd["projectId"].(string); ok && strings.TrimSpace(pid) != "" {
						dataMap["projectId"] = strings.TrimSpace(pid)
					}
				}
			}
			dataBytes, _ = json.Marshal(dataMap)
			err = h.Repo.ReplaceProviderConnectionPayload(ctx, connID, connName, string(dataBytes))
		} else {
			priority := h.Repo.ResolveDefaultPriority(ctx, target.provider)
			err = h.Repo.CreateProviderConnectionFull(ctx, connID, target.provider, "oauth", connName, &priority, string(dataBytes))
		}
		if err != nil {
			log.Error("oauth", "save "+target.provider+" connection failed", "conn", connID, "error", err)
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to save connection")
			return
		}
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"connection": map[string]any{
			"id":          connID,
			"provider":    target.provider,
			"email":       email,
			"displayName": connName,
		},
	})
}

func cleanAuthCode(code string) string {
	code = strings.TrimSpace(code)
	if code == "" {
		return ""
	}
	// If the user pasted a full URL or query string like "https://...?code=..." or "code=..."
	if strings.Contains(code, "code=") {
		if u, err := url.Parse(code); err == nil && u.Query().Get("code") != "" {
			code = u.Query().Get("code")
		} else {
			parts := strings.Split(code, "code=")
			if len(parts) > 1 {
				sub := strings.Split(parts[1], "&")
				code = sub[0]
			}
		}
	}
	// Decode percent encoding until fully unescaped so that "4%2F..." or "4%252F..." becomes "4/..."
	for strings.Contains(code, "%") {
		unescaped, err := url.QueryUnescape(code)
		if err != nil || unescaped == code {
			break
		}
		code = unescaped
	}
	return strings.TrimSpace(code)
}
