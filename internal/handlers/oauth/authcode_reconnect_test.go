package oauth

import (
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/vault"
)

// reconnectFixture is the fake Google-ish issuer: a token endpoint that hands
// out the access token the test asks for, and a userinfo endpoint that reports
// the account the test asks for. Both are driven by the request body / query so
// one server covers every case.
func reconnectFixture(t *testing.T, accessToken, account string, tokenCalls, userInfoCalls *int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/token"):
			if tokenCalls != nil {
				*tokenCalls++
			}
			w.Write([]byte(`{"access_token":"` + accessToken + `","refresh_token":"fresh-refresh","expires_in":3600,"id_token":"fresh-id"}`))
		case strings.HasSuffix(r.URL.Path, "/userinfo"):
			if userInfoCalls != nil {
				*userInfoCalls++
			}
			w.Write([]byte(`{"email":"` + account + `","name":"Fresh Name"}`))
		default:
			t.Errorf("unexpected issuer path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

// reconnectBody is the exchange payload that asks for a renewal in place.

// beginReconnectFlow drives HandleAuthCodeAuthorize for a reconnect and returns
// the server-issued state. A client-supplied state is never trusted.
func beginReconnectFlow(t *testing.T, handler *OAuthHandler, provider, connID string) string {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/oauth/authcode/authorize?provider="+provider+
		"&reconnectConnectionId="+connID, nil)
	rec := httptest.NewRecorder()
	handler.HandleAuthCodeAuthorize(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("authorize: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("authorize decode: %v", err)
	}
	if body.State == "" {
		t.Fatalf("authorize returned empty state")
	}
	return body.State
}
func reconnectBody(id string) string {
	return `{"provider":"gemini-cli","code":"c","reconnectConnectionId":"` + id + `"}`
}

// decodeData parses a stored payload for value comparison: marshaled JSON of
// the same map is not stable across runs, so a string compare is flaky.
func decodeData(t *testing.T, raw string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("decode row data %q: %v", raw, err)
	}
	return out
}

func reconnectRepo(t *testing.T) (*db.Repo, func()) {
	t.Helper()
	database, cleanup := setupTestDB(t)
	v, err := vault.New([]byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatalf("build vault: %v", err)
	}
	repo := db.NewRepo(database)
	repo.SetVault(v)
	return repo, cleanup
}

// seedReconnectTarget is one operator-owned OAuth row: a custom name, a
// priority, disabled, a providerSpecificData block and a stored account.
func seedReconnectTarget(t *testing.T, repo *db.Repo, provider, id, email string) {
	t.Helper()
	payload := `{"apiKey":"old-access","accessToken":"old-access","refreshToken":"old-refresh",` +
		`"email":"` + email + `","providerSpecificData":{"enabledModels":["gc-1"]},"proxyPoolId":"pool-9"}`
	priority := 7
	if err := repo.CreateProviderConnectionFull(t.Context(), id, provider, "oauth", "My Gemini row", &priority, payload); err != nil {
		t.Fatalf("seed %s: %v", id, err)
	}
	if _, err := repo.RawDB().Exec(`UPDATE providerConnections SET isActive = 0 WHERE id = ?`, id); err != nil {
		t.Fatalf("disable %s: %v", id, err)
	}
}

func reconnectProvider(mockURL string) func() {
	old := authcodeProviders["gemini-cli"]
	authcodeProviders["gemini-cli"] = &authcodeConfig{
		providers:    []string{"gemini-cli"},
		clientID:     "cid",
		secret:       "sec",
		authorizeURL: mockURL + "/auth",
		tokenURL:     mockURL + "/token",
		userInfoURL:  mockURL + "/userinfo",
		connPrefix:   "gc-",
		display:      "Gemini CLI",
	}
	return func() { authcodeProviders["gemini-cli"] = old }
}

func TestAuthCodeReconnect_SameAccountRenewsTheSelectedRowInPlace(t *testing.T) {
	mock := reconnectFixture(t, "fresh-access", "operator@example.com", nil, nil)
	defer mock.Close()
	defer reconnectProvider(mock.URL)()

	repo, cleanup := reconnectRepo(t)
	defer cleanup()
	const selected = "gc-selected-row"
	seedReconnectTarget(t, repo, "gemini-cli", selected, "operator@example.com")

	handler := NewOAuthHandler(repo)
	state := beginReconnectFlow(t, handler, "gemini-cli", selected)
	req := httptest.NewRequest("POST", "/api/oauth/authcode/exchange",
		strings.NewReader(`{"provider":"gemini-cli","code":"c","state":"`+state+`","reconnectConnectionId":"`+selected+`"}`))
	rec := httptest.NewRecorder()
	handler.HandleAuthCodeExchange(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// The response names the row the operator selected, not a credential hash.
	if !strings.Contains(rec.Body.String(), `"connectionId":"`+selected+`"`) {
		t.Errorf("response does not name the selected row: %s", rec.Body.String())
	}

	got, err := repo.GetProviderConnectionByID(selected)
	if err != nil || got == nil {
		t.Fatalf("read selected row: %v", err)
	}
	if got.Name == nil || *got.Name != "My Gemini row" {
		t.Errorf("name not preserved: %v", got.Name)
	}
	if got.Priority == nil || *got.Priority != 7 {
		t.Errorf("priority not preserved: %v", got.Priority)
	}
	if got.IsActive != 0 {
		t.Errorf("enabled state not preserved: %d", got.IsActive)
	}

	var data map[string]any
	if err := json.Unmarshal([]byte(got.Data), &data); err != nil {
		t.Fatalf("decode row data: %v (%s)", err, got.Data)
	}
	if data["accessToken"] != "fresh-access" {
		t.Errorf("access token not renewed: %v", data["accessToken"])
	}
	if data["refreshToken"] != "fresh-refresh" {
		t.Errorf("refresh token not renewed: %v", data["refreshToken"])
	}
	if data["email"] != "operator@example.com" {
		t.Errorf("account email lost: %v", data["email"])
	}
	psd, ok := data["providerSpecificData"].(map[string]any)
	if !ok || psd["enabledModels"] == nil {
		t.Errorf("operator providerSpecificData not preserved: %v", data["providerSpecificData"])
	}
	if data["proxyPoolId"] != "pool-9" {
		t.Errorf("operator proxyPoolId not preserved: %v", data["proxyPoolId"])
	}

	// Exactly one row for the provider: the old row is renewed, not shadowed.
	var count int
	if err := repo.RawDB().QueryRow(`SELECT COUNT(*) FROM providerConnections WHERE provider = ?`, "gemini-cli").Scan(&count); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if count != 1 {
		t.Errorf("expected 1 row after reconnect, got %d", count)
	}

	// The credential is sealed, not plaintext in the data column.
	var raw string
	if err := repo.RawDB().QueryRow(`SELECT data FROM providerConnections WHERE id = ?`, selected).Scan(&raw); err != nil {
		t.Fatalf("read raw data: %v", err)
	}
	if strings.Contains(raw, "fresh-access") || strings.Contains(raw, "fresh-refresh") {
		t.Errorf("credentials are plaintext at rest: %s", raw)
	}
}

func TestAuthCodeReconnect_RejectsForeignAccountWithoutMutation(t *testing.T) {
	mock := reconnectFixture(t, "fresh-access", "someone-else@example.com", nil, nil)
	defer mock.Close()
	defer reconnectProvider(mock.URL)()

	repo, cleanup := reconnectRepo(t)
	defer cleanup()
	const selected = "gc-selected-row"
	seedReconnectTarget(t, repo, "gemini-cli", selected, "operator@example.com")
	before, err := repo.GetProviderConnectionByID(selected)
	if err != nil || before == nil {
		t.Fatalf("seed read: %v", err)
	}

	handler := NewOAuthHandler(repo)
	state := beginReconnectFlow(t, handler, "gemini-cli", selected)
	req := httptest.NewRequest("POST", "/api/oauth/authcode/exchange",
		strings.NewReader(`{"provider":"gemini-cli","code":"c","state":"`+state+`","reconnectConnectionId":"`+selected+`"}`))
	rec := httptest.NewRecorder()
	handler.HandleAuthCodeExchange(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}

	after, err := repo.GetProviderConnectionByID(selected)
	if err != nil || after == nil {
		t.Fatalf("read after: %v", err)
	}
	if !reflect.DeepEqual(decodeData(t, before.Data), decodeData(t, after.Data)) {
		t.Errorf("row was mutated by the rejected reconnect:\nbefore %s\nafter  %s", before.Data, after.Data)
	}
	var count int
	if err := repo.RawDB().QueryRow(`SELECT COUNT(*) FROM providerConnections WHERE provider = ?`, "gemini-cli").Scan(&count); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if count != 1 {
		t.Errorf("rejected reconnect added a row: %d", count)
	}
}

func TestAuthCodeReconnect_RejectsUnusableTargetBeforeAnyUpstreamCall(t *testing.T) {
	var tokenCalls, userInfoCalls int
	mock := reconnectFixture(t, "fresh-access", "operator@example.com", &tokenCalls, &userInfoCalls)
	defer mock.Close()
	defer reconnectProvider(mock.URL)()

	cases := []struct {
		name   string
		body   string
		target func(repo *db.Repo)
	}{
		{
			name: "missing row",
			body: `{"provider":"gemini-cli","code":"c","reconnectConnectionId":"gc-nope"}`,
		},
		{
			name: "api-key row",
			body: `{"provider":"gemini-cli","code":"c","reconnectConnectionId":"gc-apikey"}`,
			target: func(repo *db.Repo) {
				if err := repo.CreateProviderConnection(t.Context(), "gc-apikey", "gemini-cli", "apikey", "Key row", "sk-gc-apikey-value"); err != nil {
					t.Fatalf("seed api-key row: %v", err)
				}
			},
		},
		{
			name: "row of another provider",
			body: `{"provider":"gemini-cli","code":"c","reconnectConnectionId":"cl-other"}`,
			target: func(repo *db.Repo) {
				payload := `{"apiKey":"x","email":"operator@example.com"}`
				priority := 1
				if err := repo.CreateProviderConnectionFull(t.Context(), "cl-other", "claude", "oauth", "Claude row", &priority, payload); err != nil {
					t.Fatalf("seed claude row: %v", err)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, cleanup := reconnectRepo(t)
			defer cleanup()
			if tc.target != nil {
				tc.target(repo)
			}
			handler := NewOAuthHandler(repo)
			req := httptest.NewRequest("POST", "/api/oauth/authcode/exchange", strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			handler.HandleAuthCodeExchange(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
			}
			if tokenCalls != 0 || userInfoCalls != 0 {
				t.Errorf("issuer was contacted for an unusable target: token=%d userinfo=%d", tokenCalls, userInfoCalls)
			}
		})
	}
}

// Without reconnectConnectionId the exchange keeps its old shape: a new token
// hash mints a second row, and the row nothing selected is not touched.
func TestAuthCodeExchange_OrdinaryLoginUnchanged(t *testing.T) {
	mock := reconnectFixture(t, "plain-login-access", "operator@example.com", nil, nil)
	defer mock.Close()
	defer reconnectProvider(mock.URL)()

	repo, cleanup := reconnectRepo(t)
	defer cleanup()
	const selected = "gc-selected-row"
	seedReconnectTarget(t, repo, "gemini-cli", selected, "operator@example.com")
	before, err := repo.GetProviderConnectionByID(selected)
	if err != nil || before == nil {
		t.Fatalf("seed read: %v", err)
	}

	handler := NewOAuthHandler(repo)
	req := httptest.NewRequest("POST", "/api/oauth/authcode/exchange",
		strings.NewReader(`{"provider":"gemini-cli","code":"c"}`))
	rec := httptest.NewRecorder()
	handler.HandleAuthCodeExchange(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var count int
	if err := repo.RawDB().QueryRow(`SELECT COUNT(*) FROM providerConnections WHERE provider = ?`, "gemini-cli").Scan(&count); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if count != 2 {
		t.Errorf("expected the ordinary login to add its own row, got %d rows", count)
	}
	after, err := repo.GetProviderConnectionByID(selected)
	if err != nil || after == nil {
		t.Fatalf("read after: %v", err)
	}
	if !reflect.DeepEqual(decodeData(t, before.Data), decodeData(t, after.Data)) {
		t.Errorf("an ordinary login mutated a row nobody selected")
	}
}

// reconnectIflowFixture is the fake iFlow issuer: userinfo reports an apiKey,
// an email and a phone, driven by the test. The token endpoint still answers
// so the exchange path is identical to gemini-cli.
func reconnectIflowFixture(t *testing.T, accessToken, apiKey, account, phone string, onUserInfo func()) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/token"):
			w.Write([]byte(`{"access_token":"` + accessToken + `","refresh_token":"fresh-refresh","expires_in":3600,"id_token":"fresh-id"}`))
		case strings.HasSuffix(r.URL.Path, "/userinfo"):
			if onUserInfo != nil {
				onUserInfo()
			}
			w.Write([]byte(`{"success":true,"data":{"apiKey":"` + apiKey + `","email":"` + account + `","phone":"` + phone + `","nickname":"iflow user"}}`))
		default:
			t.Errorf("unexpected issuer path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func reconnectIflowProvider(mockURL string) func() {
	old := authcodeProviders["iflow"]
	authcodeProviders["iflow"] = &authcodeConfig{
		providers:    []string{"iflow"},
		clientID:     "cid",
		secret:       "sec",
		authorizeURL: mockURL + "/auth",
		tokenURL:     mockURL + "/token",
		userInfoURL:  mockURL + "/userinfo",
		useBasic:     true,
		connPrefix:   "if-",
		display:      "iFlow",
	}
	return func() { authcodeProviders["iflow"] = old }
}

// The UI enables Reconnect for iflow too (supportsReconnect in
// ProviderConnectionsCard.svelte), and on base iflow identity is the phone when
// no email is stored: the same phone renews the row, a different one is
// rejected without touching it.
func TestAuthCodeReconnect_IflowSameAccountRenewsTheSelectedRowInPlace(t *testing.T) {
	mock := reconnectIflowFixture(t, "fresh-access", "sk-iflow-fresh", "", "+8613800000000", nil)
	defer mock.Close()
	defer reconnectIflowProvider(mock.URL)()

	repo, cleanup := reconnectRepo(t)
	defer cleanup()
	const selected = "if-selected-row"
	seedReconnectTarget(t, repo, "iflow", selected, "+8613800000000")

	handler := NewOAuthHandler(repo)
	state := beginReconnectFlow(t, handler, "iflow", selected)
	req := httptest.NewRequest("POST", "/api/oauth/authcode/exchange",
		strings.NewReader(`{"provider":"iflow","code":"c","state":"`+state+`","reconnectConnectionId":"`+selected+`"}`))
	rec := httptest.NewRecorder()
	handler.HandleAuthCodeExchange(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"connectionId":"`+selected+`"`) {
		t.Errorf("response does not name the selected row: %s", rec.Body.String())
	}

	got, err := repo.GetProviderConnectionByID(selected)
	if err != nil || got == nil {
		t.Fatalf("read selected row: %v", err)
	}
	if got.Name == nil || *got.Name != "My Gemini row" {
		t.Errorf("name not preserved: %v", got.Name)
	}
	if got.Priority == nil || *got.Priority != 7 {
		t.Errorf("priority not preserved: %v", got.Priority)
	}
	if got.IsActive != 0 {
		t.Errorf("enabled state not preserved: %d", got.IsActive)
	}

	var data map[string]any
	if err := json.Unmarshal([]byte(got.Data), &data); err != nil {
		t.Fatalf("decode row data: %v (%s)", err, got.Data)
	}
	// The usable key is the userinfo apiKey, not the token-endpoint access token.
	if data["apiKey"] != "sk-iflow-fresh" {
		t.Errorf("apiKey not renewed from userinfo: %v", data["apiKey"])
	}
	if data["accessToken"] != "fresh-access" {
		t.Errorf("access token not renewed: %v", data["accessToken"])
	}
	if data["email"] != "+8613800000000" {
		t.Errorf("account identity lost: %v", data["email"])
	}
	if data["proxyPoolId"] != "pool-9" {
		t.Errorf("operator proxyPoolId not preserved: %v", data["proxyPoolId"])
	}

	var count int
	if err := repo.RawDB().QueryRow(`SELECT COUNT(*) FROM providerConnections WHERE provider = ?`, "iflow").Scan(&count); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if count != 1 {
		t.Errorf("expected 1 row after reconnect, got %d", count)
	}
}

func TestAuthCodeReconnect_IflowForeignAccountRejected(t *testing.T) {
	mock := reconnectIflowFixture(t, "fresh-access", "sk-iflow-fresh", "", "+8613999999999", nil)
	defer mock.Close()
	defer reconnectIflowProvider(mock.URL)()

	repo, cleanup := reconnectRepo(t)
	defer cleanup()
	const selected = "if-selected-row"
	seedReconnectTarget(t, repo, "iflow", selected, "+8613800000000")
	before, err := repo.GetProviderConnectionByID(selected)
	if err != nil || before == nil {
		t.Fatalf("seed read: %v", err)
	}

	handler := NewOAuthHandler(repo)
	state := beginReconnectFlow(t, handler, "iflow", selected)
	req := httptest.NewRequest("POST", "/api/oauth/authcode/exchange",
		strings.NewReader(`{"provider":"iflow","code":"c","state":"`+state+`","reconnectConnectionId":"`+selected+`"}`))
	rec := httptest.NewRecorder()
	handler.HandleAuthCodeExchange(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}

	after, err := repo.GetProviderConnectionByID(selected)
	if err != nil || after == nil {
		t.Fatalf("read after: %v", err)
	}
	if !reflect.DeepEqual(decodeData(t, before.Data), decodeData(t, after.Data)) {
		t.Errorf("iflow row was mutated by the rejected reconnect:\nbefore %s\nafter  %s", before.Data, after.Data)
	}
	var count int
	if err := repo.RawDB().QueryRow(`SELECT COUNT(*) FROM providerConnections WHERE provider = ?`, "iflow").Scan(&count); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if count != 1 {
		t.Errorf("rejected reconnect added a row: %d", count)
	}
}

// The operator edits the connection while the sign-in popup is open. The edit
// must land in the row: the reconnect merges onto the payload as it exists at
// write time, not the snapshot taken when the popup opened.
func TestAuthCodeReconnect_OperatorEditDuringFlowSurvives(t *testing.T) {
	mock := reconnectFixture(t, "fresh-access", "operator@example.com", nil, nil)
	defer mock.Close()
	defer reconnectProvider(mock.URL)()

	repo, cleanup := reconnectRepo(t)
	defer cleanup()
	const selected = "gc-selected-row"
	seedReconnectTarget(t, repo, "gemini-cli", selected, "operator@example.com")

	// The console edit lands while the popup is open: a new proxy pool and
	// testStatus, through the same overwrite path the dashboard uses.
	mock.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/token"):
			w.Write([]byte(`{"access_token":"fresh-access","refresh_token":"fresh-refresh","expires_in":3600,"id_token":"fresh-id"}`))
		case strings.HasSuffix(r.URL.Path, "/userinfo"):
			edited := `{"apiKey":"old-access","accessToken":"old-access","refreshToken":"old-refresh",` +
				`"email":"operator@example.com","providerSpecificData":{"enabledModels":["gc-1"]},` +
				`"proxyPoolId":"pool-10","testStatus":"probing"}`
			if err := repo.ReplaceProviderConnectionPayload(t.Context(), selected, "My Gemini row", edited); err != nil {
				t.Fatalf("operator edit: %v", err)
			}
			w.Write([]byte(`{"email":"operator@example.com","name":"Fresh Name"}`))
		default:
			t.Errorf("unexpected issuer path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	handler := NewOAuthHandler(repo)
	state := beginReconnectFlow(t, handler, "gemini-cli", selected)
	req := httptest.NewRequest("POST", "/api/oauth/authcode/exchange",
		strings.NewReader(`{"provider":"gemini-cli","code":"c","state":"`+state+`","reconnectConnectionId":"`+selected+`"}`))
	rec := httptest.NewRecorder()
	handler.HandleAuthCodeExchange(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	got, err := repo.GetProviderConnectionByID(selected)
	if err != nil || got == nil {
		t.Fatalf("read selected row: %v", err)
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(got.Data), &data); err != nil {
		t.Fatalf("decode row data: %v (%s)", err, got.Data)
	}
	if data["proxyPoolId"] != "pool-10" {
		t.Errorf("the operator's mid-flow edit was clobbered: proxyPoolId = %v", data["proxyPoolId"])
	}
	if data["testStatus"] != "probing" {
		t.Errorf("the operator's mid-flow edit was clobbered: testStatus = %v", data["testStatus"])
	}
	if data["accessToken"] != "fresh-access" {
		t.Errorf("access token not renewed: %v", data["accessToken"])
	}
	if data["refreshToken"] != "fresh-refresh" {
		t.Errorf("refresh token not renewed: %v", data["refreshToken"])
	}
	var count int
	if err := repo.RawDB().QueryRow(`SELECT COUNT(*) FROM providerConnections WHERE provider = ?`, "gemini-cli").Scan(&count); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if count != 1 {
		t.Errorf("expected 1 row after reconnect, got %d", count)
	}
}

// Regression: a reconnect exchange without a state (or with a blank one) must
// fail closed before any upstream call or row mutation.
func TestAuthCodeReconnect_MissingStateFailsClosed(t *testing.T) {
	var tokenCalls, userInfoCalls int
	mock := reconnectFixture(t, "fresh-access", "operator@example.com", &tokenCalls, &userInfoCalls)
	defer mock.Close()
	defer reconnectProvider(mock.URL)()
	repo, cleanup := reconnectRepo(t)
	defer cleanup()
	const selected = "gc-selected-row"
	seedReconnectTarget(t, repo, "gemini-cli", selected, "operator@example.com")
	before, _ := repo.GetProviderConnectionByID(selected)
	handler := NewOAuthHandler(repo)
	req := httptest.NewRequest("POST", "/api/oauth/authcode/exchange",
		strings.NewReader(`{"provider":"gemini-cli","code":"c","state":"","reconnectConnectionId":"`+selected+`"}`))
	rec := httptest.NewRecorder()
	handler.HandleAuthCodeExchange(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if tokenCalls != 0 || userInfoCalls != 0 {
		t.Fatalf("upstream contacted: token=%d userinfo=%d", tokenCalls, userInfoCalls)
	}
	after, _ := repo.GetProviderConnectionByID(selected)
	if !reflect.DeepEqual(decodeData(t, before.Data), decodeData(t, after.Data)) {
		t.Fatalf("row mutated")
	}
}

// Regression: a forged/unbound state must be rejected.
func TestAuthCodeReconnect_ForgedStateFailsClosed(t *testing.T) {
	mock := reconnectFixture(t, "fresh-access", "operator@example.com", nil, nil)
	defer mock.Close()
	defer reconnectProvider(mock.URL)()
	repo, cleanup := reconnectRepo(t)
	defer cleanup()
	const selected = "gc-selected-row"
	seedReconnectTarget(t, repo, "gemini-cli", selected, "operator@example.com")
	handler := NewOAuthHandler(repo)
	req := httptest.NewRequest("POST", "/api/oauth/authcode/exchange",
		strings.NewReader(`{"provider":"gemini-cli","code":"c","state":"forged-state","reconnectConnectionId":"`+selected+`"}`))
	rec := httptest.NewRecorder()
	handler.HandleAuthCodeExchange(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
}

// Regression: state bound to row A must not authorize a reconnect for row B.
func TestAuthCodeReconnect_StateBoundToOtherRowFailsClosed(t *testing.T) {
	mock := reconnectFixture(t, "fresh-access", "operator@example.com", nil, nil)
	defer mock.Close()
	defer reconnectProvider(mock.URL)()
	repo, cleanup := reconnectRepo(t)
	defer cleanup()
	const rowA = "gc-row-a"
	const rowB = "gc-row-b"
	seedReconnectTarget(t, repo, "gemini-cli", rowA, "operator@example.com")
	seedReconnectTarget(t, repo, "gemini-cli", rowB, "operator@example.com")
	handler := NewOAuthHandler(repo)
	stateA := beginReconnectFlow(t, handler, "gemini-cli", rowA)
	req := httptest.NewRequest("POST", "/api/oauth/authcode/exchange",
		strings.NewReader(`{"provider":"gemini-cli","code":"c","state":"`+stateA+`","reconnectConnectionId":"`+rowB+`"}`))
	rec := httptest.NewRecorder()
	handler.HandleAuthCodeExchange(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
}

// Regression: a consumed state cannot be replayed.
func TestAuthCodeReconnect_ReplayedStateFailsClosed(t *testing.T) {
	mock := reconnectFixture(t, "fresh-access", "operator@example.com", nil, nil)
	defer mock.Close()
	defer reconnectProvider(mock.URL)()
	repo, cleanup := reconnectRepo(t)
	defer cleanup()
	const selected = "gc-selected-row"
	seedReconnectTarget(t, repo, "gemini-cli", selected, "operator@example.com")
	handler := NewOAuthHandler(repo)
	state := beginReconnectFlow(t, handler, "gemini-cli", selected)
	// First exchange consumes the state.
	req1 := httptest.NewRequest("POST", "/api/oauth/authcode/exchange",
		strings.NewReader(`{"provider":"gemini-cli","code":"c","state":"`+state+`","reconnectConnectionId":"`+selected+`"}`))
	rec1 := httptest.NewRecorder()
	handler.HandleAuthCodeExchange(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("first exchange: %d: %s", rec1.Code, rec1.Body.String())
	}
	// Replay with the same state must fail.
	req2 := httptest.NewRequest("POST", "/api/oauth/authcode/exchange",
		strings.NewReader(`{"provider":"gemini-cli","code":"c","state":"`+state+`","reconnectConnectionId":"`+selected+`"}`))
	rec2 := httptest.NewRecorder()
	handler.HandleAuthCodeExchange(rec2, req2)
	if rec2.Code != http.StatusBadRequest {
		t.Fatalf("replay status = %d, want 400: %s", rec2.Code, rec2.Body.String())
	}
}

// Regression: client-supplied ?state= on authorize is ignored for reconnect.
func TestAuthCodeReconnect_ClientSuppliedStateIgnored(t *testing.T) {
	repo, cleanup := reconnectRepo(t)
	defer cleanup()
	const selected = "gc-selected-row"
	seedReconnectTarget(t, repo, "gemini-cli", selected, "operator@example.com")
	handler := NewOAuthHandler(repo)
	req := httptest.NewRequest("GET", "/api/oauth/authcode/authorize?provider=gemini-cli&state=attacker&reconnectConnectionId="+selected, nil)
	rec := httptest.NewRecorder()
	handler.HandleAuthCodeAuthorize(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("authorize: %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.State == "attacker" || len(body.State) != 32 {
		t.Fatalf("state not server-issued: %q", body.State)
	}
	// Exchange with the attacker state must fail.
	exReq := httptest.NewRequest("POST", "/api/oauth/authcode/exchange",
		strings.NewReader(`{"provider":"gemini-cli","code":"c","state":"attacker","reconnectConnectionId":"`+selected+`"}`))
	exRec := httptest.NewRecorder()
	handler.HandleAuthCodeExchange(exRec, exReq)
	if exRec.Code != http.StatusBadRequest {
		t.Fatalf("attacker state accepted: %d: %s", exRec.Code, exRec.Body.String())
	}
}

// Regression: authorize rejects unusable reconnect targets.
func TestAuthCodeReconnect_AuthorizeRejectsUnusableTarget(t *testing.T) {
	repo, cleanup := reconnectRepo(t)
	defer cleanup()
	if err := repo.CreateProviderConnection(t.Context(), "gc-apikey", "gemini-cli", "apikey", "Key row", "sk-gc-apikey-value"); err != nil {
		t.Fatalf("seed apikey: %v", err)
	}
	payload := `{"apiKey":"x","email":"operator@example.com"}`
	priority := 1
	if err := repo.CreateProviderConnectionFull(t.Context(), "cl-other", "claude", "oauth", "Claude row", &priority, payload); err != nil {
		t.Fatalf("seed claude: %v", err)
	}
	cases := []struct {
		name string
		id   string
	}{
		{"missing", "gc-nope"},
		{"apikey", "gc-apikey"},
		{"wrong provider", "cl-other"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler := NewOAuthHandler(repo)
			req := httptest.NewRequest("GET", "/api/oauth/authcode/authorize?provider=gemini-cli&reconnectConnectionId="+tc.id, nil)
			rec := httptest.NewRecorder()
			handler.HandleAuthCodeAuthorize(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s: status = %d, want 400: %s", tc.name, rec.Code, rec.Body.String())
			}
		})
	}
	// No repo at all.
	h := NewOAuthHandler(nil)
	req := httptest.NewRequest("GET", "/api/oauth/authcode/authorize?provider=gemini-cli&reconnectConnectionId=gc-x", nil)
	rec := httptest.NewRecorder()
	h.HandleAuthCodeAuthorize(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("no-repo: status = %d, want 400", rec.Code)
	}
}
