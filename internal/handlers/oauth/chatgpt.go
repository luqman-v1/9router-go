package oauth

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	json "encoding/json/v2"
)

// ChatGPT "Sign in with ChatGPT" (SIWC) plan-usage OAuth (upstream
// decolua/9router 91c02d64, src/lib/oauth/providers/chatgpt.js +
// open-sse/config/chatgpt.js).
//
// The client is registered dynamically: authorize with the placeholder
// dynamic_agent_client and OpenAI issues this host's real client id
// (oaiapp_…) on the callback redirect. The token exchange must carry that
// issued id, and the refresh must too, so it is persisted in
// providerSpecificData.clientId and retained for the next sign-in.
//
// The redirect must be a loopback URI with a fixed port: OpenAI validates it
// at the authorize step, so the same fixed-port listener pattern codex uses
// applies (chatgpt_proxy.go).

const (
	chatgptIssuer          = "https://auth.openai.com"
	chatgptPlaceholderID   = "dynamic_agent_client"
	chatgptPlanScope       = "chatgpt.tokens.use.direct"
	chatgptIssuedIDPrefix  = "oaiapp_"
	chatgptFixedPort       = 1456
	chatgptRedirectURI     = "http://127.0.0.1:" + chatgptPortString + "/auth/callback"
	chatgptAgentNameHint   = "ChatGPT"
	chatgptExchangeTimeout = 30 * time.Second
)

const chatgptPortString = "1456"

// chatgptIssuedClientID returns the value when it is an OpenAI-issued SIWC
// client id, and "" otherwise. An unvalidated id must never reach the token
// endpoint: the exchange would burn the one-time code.
func chatgptIssuedClientID(v string) string {
	v = strings.TrimSpace(v)
	if !strings.HasPrefix(v, chatgptIssuedIDPrefix) {
		return ""
	}
	rest := v[len(chatgptIssuedIDPrefix):]
	if rest == "" {
		return ""
	}
	for _, r := range rest {
		if r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			continue
		}
		return ""
	}
	return v
}

// chatgptAuthorizeURL builds the authorize URL. The agent_name_hint only
// applies to a fresh registration: OpenAI ignores it once the account
// already knows this client.
func chatgptAuthorizeURL(authorizeURL, issuedClientID, redirectURI, state, challenge, nonce, scope, resource string) string {
	clientID := chatgptIssuedClientID(issuedClientID)
	if clientID == "" {
		clientID = chatgptPlaceholderID
	}
	params := url.Values{
		"client_id":             {clientID},
		"response_type":         {"code"},
		"redirect_uri":          {redirectURI},
		"scope":                 {scope},
		"resource":              {resource},
		"state":                 {state},
		"nonce":                 {nonce},
		"code_challenge_method": {"S256"},
		"code_challenge":        {challenge},
	}
	if clientID == chatgptPlaceholderID {
		params.Set("agent_name_hint", chatgptAgentNameHint)
	}
	return authorizeURL + "?" + params.Encode()
}

// retainedChatGptClientID reads the issued client id an existing chatgpt
// connection stored. A retained id lets a fresh sign-in reuse this host's
// registration instead of registering a new one on every login.
func retainedChatGptClientID(h *OAuthHandler) string {
	if h == nil || h.Repo == nil {
		return ""
	}
	conns, err := h.Repo.GetProviderConnections("chatgpt", false)
	if err != nil {
		return ""
	}
	for _, c := range conns {
		if c == nil {
			continue
		}
		var data map[string]any
		if err := json.Unmarshal([]byte(c.Data), &data); err != nil {
			continue
		}
		psd, _ := data["providerSpecificData"].(map[string]any)
		if id := chatgptIssuedClientID(strVal(psd, "clientId")); id != "" {
			return id
		}
	}
	return ""
}

// chatgptNonce mints the nonce that binds the returned id_token to this
// attempt. It is the one SIWC claim the gateway can verify without network
// access, because it minted the value itself.
func chatgptNonce() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return randomString(32)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// chatgptScopes splits a token response's scope string into the scope list
// stored on the connection.
func chatgptScopes(scope string) []string {
	if strings.TrimSpace(scope) == "" {
		return nil
	}
	return strings.Fields(scope)
}

func chatgptHasPlanScope(scopes []string) bool {
	for _, s := range scopes {
		if s == chatgptPlanScope {
			return true
		}
	}
	return false
}

// chatgptVerifyIdentity checks the id_token's issuer, audience, expiry and
// nonce, and returns the account identity the connection is filed under.
//
// The signature is deliberately not verified: the id_token arrives over TLS
// from the provider's own token endpoint, exactly the trust boundary the
// codex login already relies on (codex_account.go, decodeJWTClaims). What
// SIWC adds over codex is a nonce minted here, and that is checked.
func chatgptVerifyIdentity(idToken, clientID, nonce string) (subject, email string, err error) {
	claims, ok := decodeJWTClaims(idToken)
	if !ok {
		return "", "", fmt.Errorf("ChatGPT sign-in returned no identity token")
	}
	if iss := stringClaim(claims, "iss"); iss != "" && iss != chatgptIssuer {
		return "", "", fmt.Errorf("ChatGPT identity validation failed; start sign-in again")
	}
	if aud := stringClaim(claims, "aud"); aud != "" && aud != clientID {
		return "", "", fmt.Errorf("ChatGPT identity validation failed; start sign-in again")
	}
	if exp := numberClaim(claims, "exp"); exp > 0 && time.Now().Unix() > int64(exp) {
		return "", "", fmt.Errorf("ChatGPT identity token expired; start sign-in again")
	}
	if nonce != "" {
		if got, _ := claims["nonce"].(string); got != nonce {
			return "", "", fmt.Errorf("ChatGPT identity validation failed; start sign-in again")
		}
	}
	return stringClaim(claims, "sub"), stringClaim(claims, "email"), nil
}

// numberClaim reads a numeric JWT claim, tolerating both the JSON number
// and the string spelling some issuers use for exp/iat.
func numberClaim(claims map[string]any, key string) float64 {
	switch v := claims[key].(type) {
	case float64:
		return v
	case string:
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return 0
		}
		return f
	default:
		return 0
	}
}
