package oauth

import (
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"encoding/base64"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
	proxyoauth "9router/proxy/internal/proxy/oauth"
)

// Google AI Ultra plan sign-in — authorization code + PKCE with a DPoP-bound
// refresh token (upstream decolua/9router a8dada61,
// src/lib/oauth/providers/google-ai-plan.js, hardened by 39dbe3ac).
//
// Three things make this flow different from the other Google logins:
//   - the refresh token is bound to a per-sign-in P-256 key, so the exchange
//     mints one and the grant is only valid with a DPoP proof signed by it;
//   - the token endpoint answers an ID token whose nonce this flow derives
//     from the PKCE challenge, so the identity is verified against the code
//     that was spent;
//   - a fresh consent is the only way Google issues a refresh token, so the
//     authorize step always asks for one.
//
// Every check runs before the connection row is written: a failed sign-in
// leaves no half-written connection behind.

const (
	// googleAiPlanAuthorizeURL is Google's consent endpoint.
	googleAiPlanAuthorizeURL = "https://accounts.google.com/o/oauth2/v2/auth"
	// googleAiPlanIDTokenSkewS is the accepted clock skew on an ID token's exp.
	googleAiPlanIDTokenSkewS = 60
	// googleAiPlanQuotaScope is the plan's own grant: a sign-in without it has
	// no per-user-quota lane to serve (GOOGLE_AI_PLAN_QUOTA_SCOPE upstream).
	googleAiPlanQuotaScope = "https://www.googleapis.com/auth/generative-language.peruserquota"
	// googleAiPlanExchangeTimeout bounds the two token-endpoint calls (the
	// exchange itself and the verification refresh).
	googleAiPlanExchangeTimeout = 30 * time.Second
)

// googleAiPlanExchangeClient carries the refresh-token exchange timeout.
var googleAiPlanExchangeClient = &http.Client{Timeout: googleAiPlanExchangeTimeout}

// googleAiPlanClient credentials come from providers.KnownOAuthConfigs, with
// the same env override read per call the way getAntigravityOAuthConfig does:
// that map is built at package init, so an env-only credential would otherwise
// need a restart to take effect.
func googleAiPlanClient() (clientID, clientSecret string) {
	if v := strings.TrimSpace(os.Getenv("GOOGLE_AI_PLAN_OAUTH_CLIENT_ID")); v != "" {
		clientID = v
	} else {
		clientID = providers.KnownOAuthConfigs["google-ai-plan"].ClientID
	}
	if v := strings.TrimSpace(os.Getenv("GOOGLE_AI_PLAN_OAUTH_CLIENT_SECRET")); v != "" {
		clientSecret = v
	} else {
		clientSecret = providers.KnownOAuthConfigs["google-ai-plan"].ClientSecret
	}
	return clientID, clientSecret
}

// googleAiPlanRequireClient refuses a sign-in whose public client is not
// configured. Without it the consent URL is built with an empty client_id and
// Google answers invalid_client, which reads as a broken sign-in instead of a
// missing setting.
func googleAiPlanRequireClient(w http.ResponseWriter) bool {
	clientID, _ := googleAiPlanClient()
	if strings.TrimSpace(clientID) == "" {
		log.Warn("oauth", "google-ai-plan sign-in without a configured client id")
		handlerutil.WriteJSONError(w, http.StatusInternalServerError,
			"google-ai-plan has no OAuth client configured: set GOOGLE_AI_PLAN_OAUTH_CLIENT_ID (and GOOGLE_AI_PLAN_OAUTH_CLIENT_SECRET) from the upstream provider registry")
		return false
	}
	return true
}

// googleAiPlanScopes are the scopes the sign-in asks for: the OIDC trio plus
// the plan's own per-user-quota grant (GOOGLE_AI_PLAN_QUOTA_SCOPE upstream).
var googleAiPlanScopes = []string{
	"openid", "email", "profile",
	"https://www.googleapis.com/auth/generative-language.peruserquota",
}

// googleAiPlanIDTokenIssuers are the issuers Google's ID tokens name (OIDC
// Core 3.1.3.7 accepts both spellings).
var googleAiPlanIDTokenIssuers = map[string]bool{
	"https://accounts.google.com": true,
	"accounts.google.com":         true,
}

// googleAiPlanNonce derives the OIDC nonce from this attempt's PKCE challenge.
// It is recomputable at exchange time from the verifier the client returns, so
// a process restart between authorize and exchange cannot strand a sign-in.
func googleAiPlanNonce(codeChallenge string) string {
	return sha256Base64("nonce:" + codeChallenge)
}

// HandleGoogleAiPlanAuthorize builds the consent URL for the plan sign-in.
// GET /api/oauth/google-ai-plan/authorize?redirect_uri=...&state=...
func (h *OAuthHandler) HandleGoogleAiPlanAuthorize(w http.ResponseWriter, r *http.Request) {
	if !googleAiPlanRequireClient(w) {
		return
	}
	clientID, _ := googleAiPlanClient()
	redirectURI := strings.TrimSpace(r.URL.Query().Get("redirect_uri"))
	if !validRedirectURI(redirectURI) {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing or invalid redirectUri")
		return
	}
	state := r.URL.Query().Get("state")
	if state == "" {
		state = randomString(32)
	}
	verifier := pkceVerifier()
	challenge := sha256Base64(verifier)
	nonce := googleAiPlanNonce(challenge)

	params := url.Values{
		"client_id":     {clientID},
		"redirect_uri":  {redirectURI},
		"response_type": {"code"},
		"scope":         {strings.Join(googleAiPlanScopes, " ")},
		"access_type":   {"offline"},
		// Google sends a refresh token only with fresh consent.
		"prompt":                {"consent"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"state":                 {state},
		"nonce":                 {nonce},
	}
	authURL := googleAiPlanAuthorizeURL + "?" + params.Encode()

	if r.URL.Query().Get("redirect") == "true" {
		http.Redirect(w, r, authURL, http.StatusFound)
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"url":           authURL,
		"authUrl":       authURL,
		"redirectUrl":   authURL,
		"state":         state,
		"codeVerifier":  verifier,
		"codeChallenge": challenge,
		"nonce":         nonce,
		"redirectUri":   redirectURI,
		"flowType":      "authorization_code_pkce",
		"provider":      "google-ai-plan",
	})
}

// googleAiPlanTokenRequest is the /api/oauth/google-ai-plan/exchange body.
type googleAiPlanTokenRequest struct {
	Code         string `json:"code"`
	CodeVerifier string `json:"codeVerifier"`
	RedirectURI  string `json:"redirectUri"`
	RedirectUri  string `json:"redirect_uri"`
	Nonce        string `json:"nonce"`
	Name         string `json:"name"`
}

// HandleGoogleAiPlanExchange spends an authorization code, proves the ID
// token's identity, verifies the DPoP binding with one refresh, and stores
// the connection.
// POST /api/oauth/google-ai-plan/exchange
func (h *OAuthHandler) HandleGoogleAiPlanExchange(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read request body")
		return
	}
	var body googleAiPlanTokenRequest
	if err := json.Unmarshal(raw, &body); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	code := cleanAuthCode(body.Code)
	redirectURI := strings.TrimSpace(body.RedirectURI)
	if redirectURI == "" {
		redirectURI = strings.TrimSpace(body.RedirectUri)
	}
	if code == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing code parameter")
		return
	}
	if body.CodeVerifier == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing codeVerifier parameter")
		return
	}
	if !validRedirectURI(redirectURI) {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing or invalid redirectUri")
		return
	}
	if !googleAiPlanRequireClient(w) {
		return
	}

	// One device key per sign-in: Google binds the refresh token to it.
	key, err := proxyoauth.GenerateDPoPKey()
	if err != nil {
		log.Error("oauth", "google-ai-plan generate dpop key failed", "error", err)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to prepare the sign-in")
		return
	}
	tokens, ok := h.requestGoogleAiPlanTokens(w, r, code, body.CodeVerifier, redirectURI, key)
	if !ok {
		return
	}
	identity, ok := googleAiPlanVerifyIdentity(w, tokens, body)
	if !ok {
		return
	}
	// Refresh once right away so a bad key or a refused proof fails now
	// instead of an hour into the first request.
	verified, err := proxyoauth.Refresh(r.Context(), &proxyoauth.Params{
		Client:               googleAiPlanExchangeClient,
		Provider:             "google-ai-plan",
		RefreshToken:         tokens.RefreshToken,
		ProviderSpecificData: map[string]string{"dpopJwk": key.PSDFields()["dpopJwk"]},
	})
	if err != nil || verified == nil || verified.AccessToken == "" {
		log.Warn("oauth", "google-ai-plan sign-in verification refresh failed", "error", err)
		handlerutil.WriteJSONError(w, http.StatusBadGateway,
			"Google sign-in check failed (token refresh). Sign in again.")
		return
	}

	connID := "gaip-" + shortHash(identity.sub)
	if identity.sub == "" {
		connID = "gaip-" + shortHash(tokens.RefreshToken)
	}
	connName := connectionDisplayName("google-ai-plan", body.Name, identity.email, "Google AI Ultra")

	dataMap := map[string]any{
		"apiKey":      verified.AccessToken,
		"accessToken": verified.AccessToken,
		"tokenType":   "Bearer",
		"scope":       tokens.Scope,
		// The grant Google may rotate on the verification refresh is the one
		// stored, so the next redeem spends a token that still works.
		"refreshToken": verified.RefreshToken,
		"providerSpecificData": map[string]any{
			"sub":     identity.sub,
			"dpopJwk": key.PSDFields()["dpopJwk"],
		},
	}
	if verified.ProviderSpecificData != nil {
		if nonce, ok := verified.ProviderSpecificData["dpopNonce"].(string); ok && nonce != "" {
			dataMap["providerSpecificData"].(map[string]any)["dpopNonce"] = nonce
		}
	}
	if identity.email != "" {
		dataMap["email"] = identity.email
	}
	if tokens.ExpiresIn > 0 {
		dataMap["expiresAt"] = time.Now().
			Add(time.Duration(tokens.ExpiresIn) * time.Second).
			UTC().Format(time.RFC3339)
	}
	dataBytes, err := json.Marshal(dataMap)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to marshal connection data")
		return
	}
	if err := h.upsertSealedConnection(r.Context(), connID, "google-ai-plan", "oauth", connName, dataBytes); err != nil {
		log.Error("oauth", "google-ai-plan save connection failed", "error", err)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to save connection")
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"connection": map[string]any{"id": connID, "provider": "google-ai-plan"},
		"email":      identity.email,
	})
}

// googleAiPlanTokens is the token endpoint's answer, normalized.
type googleAiPlanTokens struct {
	AccessToken  string
	RefreshToken string
	ExpiresIn    int
	Scope        string
	IDToken      string
}

// requestGoogleAiPlanTokens spends the authorization code. Every request to
// the token endpoint carries a DPoP proof; on the code exchange the proof's
// jti is the code's SHA-256, because a random jti burns the single-use code.
func (h *OAuthHandler) requestGoogleAiPlanTokens(
	w http.ResponseWriter, r *http.Request,
	code, codeVerifier, redirectURI string, key *proxyoauth.DPoPKey,
) (*googleAiPlanTokens, bool) {
	clientID, clientSecret := googleAiPlanClient()
	tokenURL := proxyoauth.GoogleAiPlanTokenEndpoint()

	proof, err := key.Proof(tokenURL, sha256Base64(code), time.Now().Unix(), "")
	if err != nil {
		log.Error("oauth", "google-ai-plan dpop proof failed", "error", err)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to sign the token request")
		return nil, false
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {codeVerifier},
		"redirect_uri":  {redirectURI},
		"client_id":     {clientID},
	}
	if clientSecret != "" {
		form.Set("client_secret", clientSecret)
	}
	tokenReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to create token request")
		return nil, false
	}
	tokenReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tokenReq.Header.Set("Accept", "application/json")
	tokenReq.Header.Set("DPoP", proof)

	resp, err := googleAiPlanExchangeClient.Do(tokenReq)
	if err != nil {
		log.Error("oauth", "google-ai-plan token exchange failed", "error", err)
		handlerutil.WriteJSONError(w, http.StatusBadGateway, "google-ai-plan token exchange failed")
		return nil, false
	}
	defer func() { _ = resp.Body.Close() }()
	// Cap the read so a token endpoint echoing the request cannot flood the
	// handler; the body is never logged verbatim.
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, pkceTokenErrorBodyCap))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadGateway, "failed to read token response")
		return nil, false
	}
	if resp.StatusCode != http.StatusOK {
		log.Warn("oauth", "google-ai-plan token exchange non-200", "status", resp.StatusCode, "bytes", len(respBody))
		handlerutil.WriteJSONError(w, http.StatusBadGateway, fmt.Sprintf(
			"token exchange returned status %d: %s", resp.StatusCode, pkceTokenErrorMessage(tokenURL, respBody)))
		return nil, false
	}
	var wire struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
		Scope        string `json:"scope"`
		IDToken      string `json:"id_token"`
	}
	if err := json.Unmarshal(respBody, &wire); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadGateway, "failed to decode token response")
		return nil, false
	}
	if wire.AccessToken == "" || wire.RefreshToken == "" {
		// Google issues a refresh token only with fresh consent; a sign-in
		// without one cannot be renewed, so it is not a connection.
		handlerutil.WriteJSONError(w, http.StatusBadGateway,
			"Google didn't return a refresh token. Sign in again and approve access.")
		return nil, false
	}
	if !strings.Contains(wire.Scope, googleAiPlanQuotaScope) {
		handlerutil.WriteJSONError(w, http.StatusBadGateway,
			"Google didn't grant access to your Google AI plan. Sign in again and approve access.")
		return nil, false
	}
	return &googleAiPlanTokens{
		AccessToken: wire.AccessToken, RefreshToken: wire.RefreshToken,
		ExpiresIn: wire.ExpiresIn, Scope: wire.Scope, IDToken: wire.IDToken,
	}, true
}

// googleAiPlanIdentity is the verified ID token identity.
type googleAiPlanIdentity struct {
	sub   string
	email string
}

// googleAiPlanVerifyIdentity checks the ID token's claims (OIDC Core
// 3.1.3.7): issuer, audience, expiry with skew, nonce and subject. The token
// arrives over TLS straight from Google's token endpoint, so the claims are
// the whole check — a signature that already passed at Google.
func googleAiPlanVerifyIdentity(
	w http.ResponseWriter, tokens *googleAiPlanTokens, body googleAiPlanTokenRequest,
) (googleAiPlanIdentity, bool) {
	var identity googleAiPlanIdentity
	clientID, _ := googleAiPlanClient()
	if tokens.IDToken == "" {
		handlerutil.WriteJSONError(w, http.StatusBadGateway,
			"Google didn't return the expected tokens. Sign in again.")
		return identity, false
	}
	nonce := strings.TrimSpace(body.Nonce)
	if nonce == "" {
		nonce = googleAiPlanNonce(sha256Base64(body.CodeVerifier))
	}
	claims, ok := decodeGoogleIDToken(tokens.IDToken)
	if !ok {
		handlerutil.WriteJSONError(w, http.StatusBadGateway,
			"Google returned an unexpected identity. Sign in again.")
		return identity, false
	}
	iss, _ := claims["iss"].(string)
	aud, _ := claims["aud"].(string)
	claimNonce, _ := claims["nonce"].(string)
	sub, _ := claims["sub"].(string)
	exp, _ := claims["exp"].(float64)
	if !googleAiPlanIDTokenIssuers[iss] || aud != clientID ||
		claimNonce != nonce || sub == "" ||
		exp == 0 || int64(exp)+googleAiPlanIDTokenSkewS < time.Now().Unix() {
		handlerutil.WriteJSONError(w, http.StatusBadGateway,
			"Google returned an unexpected identity. Sign in again.")
		return identity, false
	}
	email, _ := claims["email"].(string)
	return googleAiPlanIdentity{sub: sub, email: email}, true
}

// decodeGoogleIDToken parses an ID token's payload. A malformed token is an
// identity failure, never a panic.
func decodeGoogleIDToken(idToken string) (map[string]any, bool) {
	parts := strings.Split(idToken, ".")
	if len(parts) != 3 {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return nil, false
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		return nil, false
	}
	return claims, claims != nil
}
