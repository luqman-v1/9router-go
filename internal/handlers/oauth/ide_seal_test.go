package oauth

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	json "encoding/json/v2"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/vault"
)

func setupSealedOAuthHandler(t *testing.T) (*OAuthHandler, *db.Repo) {
	t.Helper()
	database, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)

	v, err := vault.New([]byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatalf("build vault: %v", err)
	}
	repo := db.NewRepo(database)
	repo.SetVault(v)
	return NewOAuthHandler(repo), repo
}

func TestHandleWindsurfExchange_SealsCredentialsAcrossRelogin(t *testing.T) {
	const apiKeySecret = "sk-ws-vault-secret"

	var mockURL string
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case windsurfRegisterPath:
			_, _ = w.Write([]byte(`{"apiKey":"` + apiKeySecret + `","apiServerUrl":"` + mockURL + `"}`))
		case windsurfOneTimePath:
			_, _ = w.Write([]byte(`{"authToken":"ws-one-time"}`))
		case windsurfCurrentUserPath:
			_, _ = w.Write([]byte(`{"user":{"email":"ws@example.com","name":"WS User"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer mock.Close()
	mockURL = mock.URL

	oldRegBase := windsurfRegisterBase
	windsurfRegisterBase = mock.URL
	t.Cleanup(func() { windsurfRegisterBase = oldRegBase })

	handler, repo := setupSealedOAuthHandler(t)

	req1 := httptest.NewRequest(http.MethodPost, "/api/oauth/windsurf/exchange",
		strings.NewReader(`{"code":"http://127.0.0.1:0/callback?access_token=ws-firebase-1","name":"Initial Windsurf"}`))
	req1.Header.Set("Content-Type", "application/json")
	rec1 := httptest.NewRecorder()
	handler.HandleWindsurfExchange(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("initial windsurf exchange status = %d: %s", rec1.Code, rec1.Body.String())
	}

	connID := "windsurf-" + shortHash(apiKeySecret)
	var raw string
	if err := repo.RawDB().QueryRow(`SELECT data FROM providerConnections WHERE id = ?`, connID).Scan(&raw); err != nil {
		t.Fatalf("read raw windsurf data after create: %v", err)
	}
	if strings.Contains(raw, apiKeySecret) {
		t.Fatalf("expected windsurf apiKey/accessToken to be redacted at rest after create (len=%d)", len(raw))
	}

	got, err := repo.GetProviderConnectionByID(connID)
	if err != nil {
		t.Fatalf("hydrate windsurf connection after create: %v", err)
	}
	if !strings.Contains(got.Data, apiKeySecret) {
		t.Fatalf("hydrated windsurf connection missing apiKey after create (len=%d)", len(got.Data))
	}
	if got.Priority == nil {
		t.Fatalf("expected default priority to be assigned on windsurf create")
	}

	req2 := httptest.NewRequest(http.MethodPost, "/api/oauth/windsurf/exchange",
		strings.NewReader(`{"code":"`+apiKeySecret+`","name":"Relogin Windsurf"}`))
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	handler.HandleWindsurfExchange(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("relogin windsurf exchange status = %d: %s", rec2.Code, rec2.Body.String())
	}

	var rawAfterUpdate string
	if err := repo.RawDB().QueryRow(`SELECT data FROM providerConnections WHERE id = ?`, connID).Scan(&rawAfterUpdate); err != nil {
		t.Fatalf("read raw windsurf data after relogin: %v", err)
	}
	if strings.Contains(rawAfterUpdate, apiKeySecret) {
		t.Fatalf("expected windsurf apiKey/accessToken to be redacted at rest after relogin (len=%d)", len(rawAfterUpdate))
	}

	gotAfterUpdate, err := repo.GetProviderConnectionByID(connID)
	if err != nil {
		t.Fatalf("hydrate windsurf connection after relogin: %v", err)
	}
	if !strings.Contains(gotAfterUpdate.Data, apiKeySecret) {
		t.Fatalf("hydrated windsurf connection missing apiKey after relogin (len=%d)", len(gotAfterUpdate.Data))
	}
	if gotAfterUpdate.Name == nil || *gotAfterUpdate.Name != "Relogin Windsurf" {
		t.Fatalf("expected updated name %q, got %v", "Relogin Windsurf", gotAfterUpdate.Name)
	}
}

func TestHandleTraeExchange_SealsTokensAndPreservesRefreshOnRelogin(t *testing.T) {
	const accessToken = "trae-at-secret"
	const refreshToken = "trae-rt-secret"

	userCalls := 0
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case traeExchangePath:
			_, _ = w.Write([]byte(`{"Result":{"AccessToken":"` + accessToken + `","RefreshToken":"` + refreshToken + `"}}`))
		case traeUserInfoPath:
			userCalls++
			if userCalls == 1 {
				_, _ = w.Write([]byte(`{"Result":{"Email":"trae@example.com","ScreenName":"Trae User"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"Result":{"Email":"trae-relogin@example.com","ScreenName":"Trae User"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer mock.Close()

	oldOrigins := traeAPIOrigins
	traeAPIOrigins = []string{mock.URL}
	t.Cleanup(func() { traeAPIOrigins = oldOrigins })

	handler, repo := setupSealedOAuthHandler(t)

	req1 := httptest.NewRequest(http.MethodPost, "/api/oauth/trae/exchange",
		strings.NewReader(`{"code":"http://127.0.0.1:0/callback?refreshToken=`+refreshToken+`&loginHost=trae.ai","name":"Initial Trae"}`))
	req1.Header.Set("Content-Type", "application/json")
	rec1 := httptest.NewRecorder()
	handler.HandleTraeExchange(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("initial trae exchange status = %d: %s", rec1.Code, rec1.Body.String())
	}

	connID := "trae-" + shortHash(accessToken)
	var raw string
	if err := repo.RawDB().QueryRow(`SELECT data FROM providerConnections WHERE id = ?`, connID).Scan(&raw); err != nil {
		t.Fatalf("read raw trae data after create: %v", err)
	}
	if strings.Contains(raw, accessToken) || strings.Contains(raw, refreshToken) {
		t.Fatalf("expected trae credentials to be redacted at rest after create (len=%d)", len(raw))
	}

	got, err := repo.GetProviderConnectionByID(connID)
	if err != nil {
		t.Fatalf("hydrate trae connection after create: %v", err)
	}
	if !strings.Contains(got.Data, accessToken) || !strings.Contains(got.Data, refreshToken) {
		t.Fatalf("hydrated trae connection missing tokens after create (len=%d)", len(got.Data))
	}

	// Relogin via paste-token mode where refreshToken is absent in the new request:
	// must keep the row sealed AND preserve the previously stored refreshToken.
	req2 := httptest.NewRequest(http.MethodPost, "/api/oauth/trae/exchange",
		strings.NewReader(`{"code":"`+accessToken+`","name":"Relogin Trae"}`))
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	handler.HandleTraeExchange(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("relogin trae exchange status = %d: %s", rec2.Code, rec2.Body.String())
	}

	var rawAfterUpdate string
	if err := repo.RawDB().QueryRow(`SELECT data FROM providerConnections WHERE id = ?`, connID).Scan(&rawAfterUpdate); err != nil {
		t.Fatalf("read raw trae data after relogin: %v", err)
	}
	if strings.Contains(rawAfterUpdate, accessToken) || strings.Contains(rawAfterUpdate, refreshToken) {
		t.Fatalf("expected trae credentials to be redacted at rest after relogin (len=%d)", len(rawAfterUpdate))
	}

	gotAfterUpdate, err := repo.GetProviderConnectionByID(connID)
	if err != nil {
		t.Fatalf("hydrate trae connection after relogin: %v", err)
	}
	if !strings.Contains(gotAfterUpdate.Data, refreshToken) {
		t.Fatalf("relogin dropped previously sealed trae refreshToken (len=%d)", len(gotAfterUpdate.Data))
	}
	if gotAfterUpdate.Name == nil || *gotAfterUpdate.Name != "trae-relogin@example.com" {
		gotName := "<nil>"
		if gotAfterUpdate.Name != nil {
			gotName = *gotAfterUpdate.Name
		}
		t.Fatalf("expected updated name %q, got %q", "trae-relogin@example.com", gotName)
	}
}

func TestHandleZedExchange_SealsCredentialsAcrossRelogin(t *testing.T) {
	const accessToken = "zed-at-secret"

	userCalls := 0
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == zedMePath {
			userCalls++
			if userCalls == 1 {
				_, _ = w.Write([]byte(`{"email":"zed@example.com","name":"Zed User","default_organization_id":"org-1"}`))
				return
			}
			_, _ = w.Write([]byte(`{"email":"zed-relogin@example.com","name":"Zed User","default_organization_id":"org-1"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer mock.Close()

	oldCloudBase := zedCloudBase
	zedCloudBase = mock.URL
	t.Cleanup(func() { zedCloudBase = oldCloudBase })

	handler, repo := setupSealedOAuthHandler(t)

	authReq := httptest.NewRequest(http.MethodGet, "/api/oauth/zed/authorize", nil)
	authRec := httptest.NewRecorder()
	handler.HandleZedAuthorize(authRec, authReq)
	if authRec.Code != http.StatusOK {
		t.Fatalf("zed authorize status = %d: %s", authRec.Code, authRec.Body.String())
	}
	var authPayload struct {
		CodeVerifier string `json:"codeVerifier"`
	}
	if err := json.Unmarshal(authRec.Body.Bytes(), &authPayload); err != nil {
		t.Fatalf("unmarshal zed authorize response: %v", err)
	}
	pemBytes, err := decodeZedVerifier(authPayload.CodeVerifier)
	if err != nil {
		t.Fatalf("decode zed verifier: %v", err)
	}
	block, _ := pem.Decode(pemBytes)
	priv, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		t.Fatalf("parse zed private key: %v", err)
	}
	cipher, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, &priv.PublicKey, []byte(accessToken), nil)
	if err != nil {
		t.Fatalf("encrypt zed token: %v", err)
	}
	cb := "http://127.0.0.1:58443/?user_id=u1&access_token=" + base64.RawURLEncoding.EncodeToString(cipher)

	req1 := httptest.NewRequest(http.MethodPost, "/api/oauth/zed/exchange",
		strings.NewReader(`{"code":"`+cb+`","codeVerifier":"`+authPayload.CodeVerifier+`","name":"Initial Zed"}`))
	req1.Header.Set("Content-Type", "application/json")
	rec1 := httptest.NewRecorder()
	handler.HandleZedExchange(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("initial zed exchange status = %d: %s", rec1.Code, rec1.Body.String())
	}

	connID := "zed-" + shortHash(accessToken)
	var raw string
	if err := repo.RawDB().QueryRow(`SELECT data FROM providerConnections WHERE id = ?`, connID).Scan(&raw); err != nil {
		t.Fatalf("read raw zed data after create: %v", err)
	}
	if strings.Contains(raw, accessToken) {
		t.Fatalf("expected zed accessToken to be redacted at rest after create (len=%d)", len(raw))
	}

	got, err := repo.GetProviderConnectionByID(connID)
	if err != nil {
		t.Fatalf("hydrate zed connection after create: %v", err)
	}
	if !strings.Contains(got.Data, accessToken) {
		t.Fatalf("hydrated zed connection missing accessToken after create (len=%d)", len(got.Data))
	}

	req2 := httptest.NewRequest(http.MethodPost, "/api/oauth/zed/exchange",
		strings.NewReader(`{"code":"`+cb+`","codeVerifier":"`+authPayload.CodeVerifier+`","name":"Relogin Zed"}`))
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	handler.HandleZedExchange(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("relogin zed exchange status = %d: %s", rec2.Code, rec2.Body.String())
	}

	var rawAfterUpdate string
	if err := repo.RawDB().QueryRow(`SELECT data FROM providerConnections WHERE id = ?`, connID).Scan(&rawAfterUpdate); err != nil {
		t.Fatalf("read raw zed data after relogin: %v", err)
	}
	if strings.Contains(rawAfterUpdate, accessToken) {
		t.Fatalf("expected zed accessToken to be redacted at rest after relogin (len=%d)", len(rawAfterUpdate))
	}

	gotAfterUpdate, err := repo.GetProviderConnectionByID(connID)
	if err != nil {
		t.Fatalf("hydrate zed connection after relogin: %v", err)
	}
	if !strings.Contains(gotAfterUpdate.Data, accessToken) {
		t.Fatalf("hydrated zed connection missing accessToken after relogin (len=%d)", len(gotAfterUpdate.Data))
	}
	if gotAfterUpdate.Name == nil || *gotAfterUpdate.Name != "zed-relogin@example.com" {
		gotName := "<nil>"
		if gotAfterUpdate.Name != nil {
			gotName = *gotAfterUpdate.Name
		}
		t.Fatalf("expected updated name %q, got %q", "zed-relogin@example.com", gotName)
	}
}
