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
	req := httptest.NewRequest("POST", "/api/oauth/authcode/exchange",
		strings.NewReader(reconnectBody(selected)))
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
	req := httptest.NewRequest("POST", "/api/oauth/authcode/exchange",
		strings.NewReader(reconnectBody(selected)))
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
