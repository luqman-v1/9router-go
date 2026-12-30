package oauth

import (
	"encoding/base64"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// ChatGPT (SIWC) authorize: the redirect URI is the registered loopback, the
// resource rides along, and the registration hint only appears while the
// placeholder client id is in play (upstream decolua/9router 91c02d64,
// src/lib/oauth/providers/chatgpt.js buildAuthUrl).
func TestHandlePKCEAuthorize_chatgpt(t *testing.T) {
	handler := NewOAuthHandler(nil)
	req := httptest.NewRequest("GET", "/api/oauth/pkce/authorize?provider=chatgpt", nil)
	rec := httptest.NewRecorder()
	handler.HandlePKCEAuthorize(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		"auth.openai.com/api/accounts/authorize",
		"redirect_uri=http%3A%2F%2F127.0.0.1%3A1456%2Fauth%2Fcallback",
		"resource=https%3A%2F%2Fapi.openai.com%2Fv1",
		"agent_name_hint=ChatGPT",
		"code_challenge_method=S256",
		"dynamic_agent_client",
		"nonce=",
		"chatgpt.tokens.use.direct",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("authorize response missing %q: %s", want, body)
		}
	}
}

// A retained issued client id replaces the placeholder and drops the hint:
// the account already knows this registration.
func TestChatGptAuthorizeURL_issuedClientID(t *testing.T) {
	urlWithPlaceholder := chatgptAuthorizeURL(chatgptIssuer+"/api/accounts/authorize", "",
		chatgptRedirectURI, "state-1", "challenge-1", "nonce-1",
		"openid "+chatgptPlanScope, "https://api.openai.com/v1")
	if !strings.Contains(urlWithPlaceholder, "agent_name_hint=ChatGPT") {
		t.Errorf("fresh registration must carry the hint: %s", urlWithPlaceholder)
	}
	if !strings.Contains(urlWithPlaceholder, "client_id=dynamic_agent_client") {
		t.Errorf("fresh registration must use the placeholder: %s", urlWithPlaceholder)
	}

	withIssued := chatgptAuthorizeURL(chatgptIssuer+"/api/accounts/authorize", "oaiapp_abc123",
		chatgptRedirectURI, "state-1", "challenge-1", "nonce-1",
		"openid "+chatgptPlanScope, "https://api.openai.com/v1")
	if !strings.Contains(withIssued, "client_id=oaiapp_abc123") {
		t.Errorf("retained registration must use the issued id: %s", withIssued)
	}
	if strings.Contains(withIssued, "agent_name_hint") {
		t.Errorf("retained registration must drop the hint: %s", withIssued)
	}
}

func TestChatGptIssuedClientID_validation(t *testing.T) {
	valid := []string{"oaiapp_abc123", "oaiapp_A-b_C9"}
	for _, v := range valid {
		if got := chatgptIssuedClientID(v); got != v {
			t.Errorf("chatgptIssuedClientID(%q) = %q, want it kept", v, got)
		}
	}
	invalid := []string{"", "app_EMoamEEZ73f0CkXaXp7hrann", "oaiapp_", "oaiapp_bad$char", "eyJhbGciOi"}
	for _, v := range invalid {
		if got := chatgptIssuedClientID(v); got != "" {
			t.Errorf("chatgptIssuedClientID(%q) = %q, want rejected", v, got)
		}
	}
}

// The exchange refuses a payload with no issued client id before any
// network call: the code is one-time and a placeholder cannot spend it.
func TestResolvePKCEExchange_chatgptRequiresIssuedClientID(t *testing.T) {
	_, fail := resolvePKCEExchange(pkceExchangeBody{
		Provider:     "chatgpt",
		Code:         "code-1",
		CodeVerifier: "verifier-1",
		RedirectURI:  chatgptRedirectURI,
	}, httptest.NewRequest("POST", "/api/oauth/pkce/exchange", nil))
	if fail == nil {
		t.Fatal("exchange without an issued client id must fail")
	}
	if !strings.Contains(fail.message, "issued client id") {
		t.Errorf("unexpected failure: %s", fail.message)
	}

	ex, fail := resolvePKCEExchange(pkceExchangeBody{
		Provider:     "chatgpt",
		Code:         "code-1",
		CodeVerifier: "verifier-1",
		RedirectURI:  chatgptRedirectURI,
		ClientID:     "oaiapp_abc123",
		Nonce:        "nonce-1",
	}, httptest.NewRequest("POST", "/api/oauth/pkce/exchange", nil))
	if fail != nil {
		t.Fatalf("resolvePKCEExchange: %s", fail.message)
	}
	if ex.clientID != "oaiapp_abc123" {
		t.Errorf("clientID = %q, want oaiapp_abc123", ex.clientID)
	}
	if ex.nonce != "nonce-1" {
		t.Errorf("nonce = %q, want nonce-1", ex.nonce)
	}
}

// The id_token's issuer, audience, expiry and nonce are checked; the
// signature is not (the token arrives over TLS from the provider's own
// token endpoint, the same trust boundary codex_account.go documents).
func TestChatGptVerifyIdentity(t *testing.T) {
	makeToken := func(claims map[string]any) string {
		payload, err := json.Marshal(claims)
		if err != nil {
			t.Fatalf("marshal claims: %v", err)
		}
		head := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`))
		return head + "." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
	}
	base := map[string]any{
		"iss":   chatgptIssuer,
		"aud":   "oaiapp_abc123",
		"sub":   "user-1",
		"email": "dev@example.com",
		"exp":   4102444800,
		"nonce": "nonce-1",
	}
	subject, email, err := chatgptVerifyIdentity(makeToken(base), "oaiapp_abc123", "nonce-1")
	if err != nil {
		t.Fatalf("verifyIdentity: %v", err)
	}
	if subject != "user-1" || email != "dev@example.com" {
		t.Errorf("identity = (%q, %q), want (user-1, dev@example.com)", subject, email)
	}

	wrongNonce := copyTestClaims(base)
	wrongNonce["nonce"] = "other"
	if _, _, err := chatgptVerifyIdentity(makeToken(wrongNonce), "oaiapp_abc123", "nonce-1"); err == nil {
		t.Error("a mismatched nonce must fail validation")
	}
	wrongIssuer := copyTestClaims(base)
	wrongIssuer["iss"] = "https://evil.example"
	if _, _, err := chatgptVerifyIdentity(makeToken(wrongIssuer), "oaiapp_abc123", "nonce-1"); err == nil {
		t.Error("a foreign issuer must fail validation")
	}
	wrongAudience := copyTestClaims(base)
	wrongAudience["aud"] = "someone-else"
	if _, _, err := chatgptVerifyIdentity(makeToken(wrongAudience), "oaiapp_abc123", "nonce-1"); err == nil {
		t.Error("a foreign audience must fail validation")
	}
	expired := copyTestClaims(base)
	expired["exp"] = 1000
	if _, _, err := chatgptVerifyIdentity(makeToken(expired), "oaiapp_abc123", "nonce-1"); err == nil {
		t.Error("an expired identity token must fail validation")
	}
	if _, _, err := chatgptVerifyIdentity("not-a-jwt", "oaiapp_abc123", "nonce-1"); err == nil {
		t.Error("a missing identity token must fail validation")
	}
}

func copyTestClaims(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
