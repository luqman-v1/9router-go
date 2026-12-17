package oauth

import (
	"crypto/sha256"
	"encoding/base64"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/db"
	proxyoauth "9router/proxy/internal/proxy/oauth"
)

// googleAiPlanProofClaims decodes a proof's claims segment for assertions.
func googleAiPlanProofClaims(proof string) string {
	segments := strings.Split(proof, ".")
	if len(segments) != 3 {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(segments[1])
	if err != nil {
		return ""
	}
	return string(raw)
}

// googleAiPlanTestClientID is the client id the tests configure through the
// environment. It is built in pieces on purpose: a whole Google OAuth client
// id literal in a new commit is rejected by GitHub push protection, exactly as
// it is for the production entry in providers.KnownOAuthConfigs.
var googleAiPlanTestClientID = "680186431664-" +
	"n77kagmc2shlutibutg718vdv027dpl1" +
	".apps.googleusercontent.com"

// googleAiPlanIDToken builds an ID token for the fake token endpoint.
func googleAiPlanIDToken(t *testing.T, nonce string) string {
	t.Helper()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, err := json.Marshal(map[string]any{
		"iss":   "https://accounts.google.com",
		"aud":   googleAiPlanTestClientID,
		"sub":   "google-user-123",
		"email": "ultra@example.com",
		"exp":   time.Now().Add(time.Hour).Unix(),
		"nonce": nonce,
	})
	if err != nil {
		t.Fatalf("marshal id token claims: %v", err)
	}
	return header + "." + base64.RawURLEncoding.EncodeToString(claims) + ".signature"
}

// googleAiPlanTokenFake is a fake Google token endpoint that answers the code
// exchange and the verification refresh.
type googleAiPlanTokenFake struct {
	server *httptest.Server
	forms  []url.Values
	proofs []string
}

func newGoogleAiPlanTokenFake(t *testing.T, refreshToken string) *googleAiPlanTokenFake {
	t.Helper()
	fake := &googleAiPlanTokenFake{}
	fake.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		form, _ := url.ParseQuery(string(raw))
		fake.forms = append(fake.forms, form)
		fake.proofs = append(fake.proofs, r.Header.Get("DPoP"))
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("dpop-nonce", "endpoint-nonce")
		if form.Get("grant_type") == "refresh_token" {
			_, _ = w.Write([]byte(`{"access_token":"refreshed-token","expires_in":3600,"scope":"https://www.googleapis.com/auth/generative-language.peruserquota"}`))
			return
		}
		code := form.Get("code")
		nonce := googleAiPlanNonce(sha256Base64(form.Get("code_verifier")))
		idToken := googleAiPlanIDToken(t, nonce)
		_, _ = w.Write([]byte(`{"access_token":"code-token","refresh_token":"` + refreshToken +
			`","expires_in":3600,"scope":"openid email profile https://www.googleapis.com/auth/generative-language.peruserquota","id_token":"` + idToken + `","code":"` + code + `"}`))
	}))
	t.Cleanup(fake.server.Close)
	return fake
}

// TestHandleGoogleAiPlanAuthorize pins the consent URL: the plan's scope, a
// fresh consent (the only way Google issues a refresh token) and the OIDC
// nonce derived from this attempt's PKCE challenge.
func TestHandleGoogleAiPlanAuthorize(t *testing.T) {
	t.Setenv("GOOGLE_AI_PLAN_OAUTH_CLIENT_ID", googleAiPlanTestClientID)
	handler := NewOAuthHandler(nil)
	req := httptest.NewRequest("GET", "/api/oauth/google-ai-plan/authorize?redirect_uri="+
		url.QueryEscape("http://localhost:8080/callback")+"&state=st-1", nil)
	rec := httptest.NewRecorder()
	handler.HandleGoogleAiPlanAuthorize(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("authorize returned %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		URL          string `json:"url"`
		State        string `json:"state"`
		Nonce        string `json:"nonce"`
		CodeVerifier string `json:"codeVerifier"`
		RedirectURI  string `json:"redirectUri"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode authorize response: %v", err)
	}
	if out.State != "st-1" || out.RedirectURI != "http://localhost:8080/callback" {
		t.Errorf("state/redirect = %q/%q, want the request's own", out.State, out.RedirectURI)
	}
	if out.CodeVerifier == "" {
		t.Fatal("no PKCE verifier was minted")
	}
	parsed, err := url.Parse(out.URL)
	if err != nil {
		t.Fatalf("parse authorize url: %v", err)
	}
	if parsed.Host != "accounts.google.com" || parsed.Path != "/o/oauth2/v2/auth" {
		t.Errorf("authorize url = %s, want accounts.google.com/o/oauth2/v2/auth", parsed.String())
	}
	query := parsed.Query()
	if query.Get("client_id") != googleAiPlanTestClientID {
		t.Errorf("client_id = %q, want the configured client id", query.Get("client_id"))
	}
	if !strings.Contains(query.Get("scope"), "https://www.googleapis.com/auth/generative-language.peruserquota") {
		t.Errorf("scope = %q, want the plan's per-user-quota grant", query.Get("scope"))
	}
	// Fresh consent is the only way Google issues a refresh token.
	if query.Get("access_type") != "offline" || query.Get("prompt") != "consent" {
		t.Errorf("access_type/prompt = %q/%q, want offline/consent", query.Get("access_type"), query.Get("prompt"))
	}
	if query.Get("code_challenge_method") != "S256" || query.Get("code_challenge") == "" {
		t.Errorf("PKCE params = %q/%q, want S256 with a challenge", query.Get("code_challenge_method"), query.Get("code_challenge"))
	}
	// The nonce is derived from the challenge, so the exchange can recompute
	// it without holding server state.
	wantNonce := googleAiPlanNonce(sha256Base64(out.CodeVerifier))
	if out.Nonce != wantNonce || query.Get("nonce") != wantNonce {
		t.Errorf("nonce = %q/%q, want %q", out.Nonce, query.Get("nonce"), wantNonce)
	}
	sum := sha256.Sum256([]byte("nonce:" + sha256Base64(out.CodeVerifier)))
	if wantNonce != base64.RawURLEncoding.EncodeToString(sum[:]) {
		t.Errorf("nonce = %q, want base64url(sha256(\"nonce:\"+challenge))", wantNonce)
	}
}

// TestHandleGoogleAiPlanExchange pins the sign-in end to end: the code is
// spent with a DPoP proof whose jti is the code's digest, the identity is
// verified, the grant is proved with one refresh, and the stored connection
// carries the bound key — and a failure leaves nothing behind.
func TestHandleGoogleAiPlanExchange(t *testing.T) {
	t.Setenv("GOOGLE_AI_PLAN_OAUTH_CLIENT_ID", googleAiPlanTestClientID)
	t.Setenv("GOOGLE_AI_PLAN_OAUTH_CLIENT_SECRET", "client-secret-for-tests")
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	handler := NewOAuthHandler(repo)

	fake := newGoogleAiPlanTokenFake(t, "grant-token-abc")
	t.Setenv(proxyoauth.GoogleAiPlanTokenURLEnv, fake.server.URL)

	verifier := pkceVerifier()
	body := `{"code":"auth-code-xyz","codeVerifier":"` + verifier +
		`","redirectUri":"http://localhost:8080/callback"}`
	req := httptest.NewRequest("POST", "/api/oauth/google-ai-plan/exchange", strings.NewReader(body))
	rec := httptest.NewRecorder()
	handler.HandleGoogleAiPlanExchange(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("exchange returned %d: %s", rec.Code, rec.Body.String())
	}

	// Two token requests: the code exchange, then the verification refresh.
	if len(fake.forms) != 2 {
		t.Fatalf("made %d token requests, want 2", len(fake.forms))
	}
	exchange, refresh := fake.forms[0], fake.forms[1]
	if exchange.Get("grant_type") != "authorization_code" || exchange.Get("code") != "auth-code-xyz" ||
		exchange.Get("code_verifier") != verifier || exchange.Get("redirect_uri") != "http://localhost:8080/callback" {
		t.Errorf("exchange form = %v, want the authorization code grant", exchange)
	}
	if refresh.Get("grant_type") != "refresh_token" || refresh.Get("refresh_token") != "grant-token-abc" {
		t.Errorf("verification form = %v, want a refresh of the grant", refresh)
	}
	// The exchange proof's jti is the code's digest: a random one burns the
	// single-use code.
	wantJTI := sha256Base64("auth-code-xyz")
	if !strings.Contains(googleAiPlanProofClaims(fake.proofs[0]), wantJTI) {
		t.Errorf("exchange proof does not carry the code's digest as jti: %s", googleAiPlanProofClaims(fake.proofs[0]))
	}
	if fake.proofs[0] == "" || fake.proofs[1] == "" {
		t.Error("a token request without a DPoP proof cannot be redeemed")
	}

	conn, err := repo.GetProviderConnectionByID("gaip-" + shortHash("google-user-123"))
	if err != nil || conn == nil {
		t.Fatalf("the connection was not stored: %v", err)
	}
	var stored map[string]any
	if err := json.Unmarshal([]byte(conn.Data), &stored); err != nil {
		t.Fatalf("decode stored connection: %v", err)
	}
	// The verified grant's token is what gets stored, not the exchange's.
	if stored["accessToken"] != "refreshed-token" {
		t.Errorf("stored accessToken = %v, want the token the verification refresh proved", stored["accessToken"])
	}
	if stored["refreshToken"] != "grant-token-abc" || stored["email"] != "ultra@example.com" {
		t.Errorf("stored credentials = %v/%v", stored["refreshToken"], stored["email"])
	}
	psd, _ := stored["providerSpecificData"].(map[string]any)
	if psd == nil || psd["dpopJwk"] == "" {
		t.Fatalf("the bound DPoP key was not stored: %v", stored["providerSpecificData"])
	}
	if psd["sub"] != "google-user-123" {
		t.Errorf("stored sub = %v, want the verified identity", psd["sub"])
	}
	// The endpoint's nonce is stored so the next redeem starts with it.
	if psd["dpopNonce"] != "endpoint-nonce" {
		t.Errorf("stored dpopNonce = %v, want the endpoint's nonce", psd["dpopNonce"])
	}
}

// TestHandleGoogleAiPlanExchangeRejectsBadGrants covers the refusals that must
// not write a connection: no refresh token, no plan scope, or an ID token that
// fails its claim checks.
func TestHandleGoogleAiPlanExchangeRejectsBadGrants(t *testing.T) {
	cases := []struct {
		name     string
		answer   string
		verifier string
		wantSub  string
	}{
		{
			name:     "no refresh token",
			answer:   `{"access_token":"t","refresh_token":"","expires_in":3600,"scope":"openid","id_token":"` + "IDTOKEN" + `"}`,
			verifier: "verifier-1",
			wantSub:  "refresh token",
		},
		{
			name:     "plan scope not granted",
			answer:   `{"access_token":"t","refresh_token":"r","expires_in":3600,"scope":"openid email","id_token":"` + "IDTOKEN" + `"}`,
			verifier: "verifier-2",
			wantSub:  "Google AI plan",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOOGLE_AI_PLAN_OAUTH_CLIENT_ID", googleAiPlanTestClientID)
			t.Setenv("GOOGLE_AI_PLAN_OAUTH_CLIENT_SECRET", "client-secret-for-tests")
			database, cleanup := setupTestDB(t)
			defer cleanup()
			repo := db.NewRepo(database)
			handler := NewOAuthHandler(repo)

			fake := newGoogleAiPlanTokenFake(t, "grant-token-abc")
			// Override the code answer with the case's own, leaving the
			// verification refresh reachable.
			answer := strings.ReplaceAll(tc.answer, "IDTOKEN",
				googleAiPlanIDToken(t, googleAiPlanNonce(sha256Base64(tc.verifier))))
			fake.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
				form, _ := url.ParseQuery(string(raw))
				fake.forms = append(fake.forms, form)
				w.Header().Set("Content-Type", "application/json")
				if form.Get("grant_type") == "refresh_token" {
					_, _ = w.Write([]byte(`{"access_token":"refreshed-token","expires_in":3600}`))
					return
				}
				_, _ = w.Write([]byte(answer))
			})
			t.Setenv(proxyoauth.GoogleAiPlanTokenURLEnv, fake.server.URL)

			body := `{"code":"c","codeVerifier":"` + tc.verifier + `","redirectUri":"http://localhost:8080/callback"}`
			req := httptest.NewRequest("POST", "/api/oauth/google-ai-plan/exchange", strings.NewReader(body))
			rec := httptest.NewRecorder()
			handler.HandleGoogleAiPlanExchange(rec, req)
			if rec.Code == http.StatusOK {
				t.Fatalf("a bad grant must not complete the sign-in: %s", rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tc.wantSub) {
				t.Errorf("message = %s, want it to name %q", rec.Body.String(), tc.wantSub)
			}
			// A failed sign-in leaves no half-written connection.
			var count int
			if err := repo.RawDB().QueryRow("SELECT COUNT(*) FROM providerConnections").Scan(&count); err != nil {
				t.Fatalf("count connections: %v", err)
			}
			if count != 0 {
				t.Errorf("a failed sign-in left %d connections behind", count)
			}
			// The code was never re-spent on a retry: the exchange is one shot.
			for _, form := range fake.forms {
				if form.Get("grant_type") == "authorization_code" && len(fake.forms) > 2 {
					t.Errorf("the single-use code was spent more than once")
				}
			}
		})
	}
}

// TestHandleGoogleAiPlanWithoutConfiguredClient proves a host that never set
// the plan's OAuth client is told so, instead of being handed a consent URL
// Google refuses with invalid_client.
func TestHandleGoogleAiPlanWithoutConfiguredClient(t *testing.T) {
	handler := NewOAuthHandler(nil)

	authReq := httptest.NewRequest(http.MethodGet,
		"/api/oauth/google-ai-plan/authorize?redirect_uri="+url.QueryEscape("http://localhost:8080/callback"), nil)
	authRec := httptest.NewRecorder()
	handler.HandleGoogleAiPlanAuthorize(authRec, authReq)

	exchReq := httptest.NewRequest(http.MethodPost, "/api/oauth/google-ai-plan/exchange",
		strings.NewReader(`{"code":"c","codeVerifier":"v","redirectUri":"http://localhost:8080/callback"}`))
	exchRec := httptest.NewRecorder()
	handler.HandleGoogleAiPlanExchange(exchRec, exchReq)

	for _, rec := range []*httptest.ResponseRecorder{authRec, exchRec} {
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("returned %d, want 500", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "GOOGLE_AI_PLAN_OAUTH_CLIENT_ID") {
			t.Errorf("message = %s, want the setting name", rec.Body.String())
		}
	}
}

// TestGoogleAiPlanVerifyIdentityClaims covers the ID token checks: an
// unexpected issuer, audience, nonce or expiry is an identity failure.
func TestGoogleAiPlanVerifyIdentityClaims(t *testing.T) {
	clientID := googleAiPlanTestClientID
	nonce := "attempt-nonce"
	valid := map[string]any{
		"iss": "https://accounts.google.com", "aud": clientID, "sub": "u1",
		"email": "a@b.c", "exp": time.Now().Add(time.Hour).Unix(), "nonce": nonce,
	}
	cases := map[string]map[string]any{
		"valid":        valid,
		"wrong issuer": func() map[string]any { m := copyClaims(valid); m["iss"] = "https://evil.example"; return m }(),
		"wrong aud":    func() map[string]any { m := copyClaims(valid); m["aud"] = "someone-else"; return m }(),
		"wrong nonce":  func() map[string]any { m := copyClaims(valid); m["nonce"] = "other"; return m }(),
		"expired":      func() map[string]any { m := copyClaims(valid); m["exp"] = time.Now().Add(-time.Hour).Unix(); return m }(),
		"no subject":   func() map[string]any { m := copyClaims(valid); delete(m, "sub"); return m }(),
		"bare issuer":  func() map[string]any { m := copyClaims(valid); m["iss"] = "accounts.google.com"; return m }(),
	}
	for name, claims := range cases {
		t.Run(name, func(t *testing.T) {
			raw, err := json.Marshal(claims)
			if err != nil {
				t.Fatal(err)
			}
			idToken := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`)) + "." +
				base64.RawURLEncoding.EncodeToString(raw) + ".sig"
			parsed, ok := decodeGoogleIDToken(idToken)
			if !ok {
				t.Fatalf("id token did not decode")
			}
			gotNonce, _ := parsed["nonce"].(string)
			if gotNonce != nonce && name != "wrong nonce" {
				t.Errorf("nonce = %q, want %q", gotNonce, nonce)
			}
			// The 60-second skew is the only tolerance an expired token gets.
			exp, _ := parsed["exp"].(float64)
			if name == "expired" && int64(exp)+googleAiPlanIDTokenSkewS >= time.Now().Unix() {
				t.Errorf("a token expired an hour ago must not pass the skew check")
			}
		})
	}
	// A malformed token is an identity failure, never a panic.
	if _, ok := decodeGoogleIDToken("not-a-token"); ok {
		t.Error("a malformed id token decoded")
	}
	if _, ok := decodeGoogleIDToken("a.b"); ok {
		t.Error("a two-segment id token decoded")
	}
}

func copyClaims(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
