package oauth

import (
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/providers"
)

func assertConnectionRedactedAndHydrated(t *testing.T, repo *db.Repo, connID string, secrets ...string) {
	t.Helper()
	var raw string
	if err := repo.RawDB().QueryRow(`SELECT data FROM providerConnections WHERE id = ?`, connID).Scan(&raw); err != nil {
		t.Fatalf("read raw data for %s: %v", connID, err)
	}
	for _, s := range secrets {
		if strings.Contains(raw, s) {
			t.Fatalf("expected credentials to be redacted at rest for %s (len=%d)", connID, len(raw))
		}
	}
	got, err := repo.GetProviderConnectionByID(connID)
	if err != nil {
		t.Fatalf("hydrate connection %s: %v", connID, err)
	}
	for _, s := range secrets {
		if !strings.Contains(got.Data, s) {
			t.Fatalf("hydrated connection %s missing expected credential (len=%d)", connID, len(got.Data))
		}
	}
	if got.Priority == nil {
		t.Fatalf("expected non-nil default priority for %s", connID)
	}
}

func TestSaveFreePiConnection_SealsCredentialsAcrossUpdate(t *testing.T) {
	const token = "fp-vault-secret"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"latest":"` + providers.FreePiClientVersion + `","models":[]}`))
	}))
	defer srv.Close()
	oldBase := freePiAuthBaseURL
	freePiAuthBaseURL = srv.URL
	t.Cleanup(func() { freePiAuthBaseURL = oldBase })

	handler, repo := setupSealedOAuthHandler(t)
	req := httptest.NewRequest(http.MethodPost, "/api/oauth/free-pi/poll", nil)
	rec := httptest.NewRecorder()
	handler.saveFreePiConnection(rec, req, token)
	if rec.Code != http.StatusOK {
		t.Fatalf("initial saveFreePiConnection status = %d: %s", rec.Code, rec.Body.String())
	}

	connID := "fp-" + shortHash(token)
	assertConnectionRedactedAndHydrated(t, repo, connID, token)

	if _, err := repo.RawDB().Exec(`UPDATE providerConnections SET isActive = 0 WHERE id = ?`, connID); err != nil {
		t.Fatalf("deactivate free-pi row: %v", err)
	}
	req2 := httptest.NewRequest(http.MethodPost, "/api/oauth/free-pi/poll", nil)
	rec2 := httptest.NewRecorder()
	handler.saveFreePiConnection(rec2, req2, token)
	if rec2.Code != http.StatusOK {
		t.Fatalf("update saveFreePiConnection status = %d: %s", rec2.Code, rec2.Body.String())
	}

	assertConnectionRedactedAndHydrated(t, repo, connID, token)
	got, err := repo.GetProviderConnectionByID(connID)
	if err != nil {
		t.Fatalf("read free-pi row after update: %v", err)
	}
	if got.IsActive != 1 {
		t.Fatalf("expected free-pi row reactivated on reconnect, got isActive=%d", got.IsActive)
	}
}

func TestHandleOAuthGrokCliBulkImport_SealsCredentials(t *testing.T) {
	const accessTok = "grok-bulk-at-secret"
	const refreshTok = "grok-bulk-rt-secret"

	handler, repo := setupSealedOAuthHandler(t)
	req := httptest.NewRequest(http.MethodPost, "/api/oauth/grok-cli/bulk-import",
		strings.NewReader(`[{"accessToken":"`+accessTok+`","refreshToken":"`+refreshTok+`","email":"grok@example.com","name":"Grok Bulk"}]`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.HandleOAuthGrokCliBulkImport(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HandleOAuthGrokCliBulkImport status = %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Success int `json:"success"`
		Results []struct {
			Ok bool   `json:"ok"`
			ID string `json:"id"`
		} `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Success != 1 || len(resp.Results) != 1 || resp.Results[0].ID == "" {
		t.Fatalf("unexpected bulk import response (err=%v): %s", err, rec.Body.String())
	}
	assertConnectionRedactedAndHydrated(t, repo, resp.Results[0].ID, accessTok, refreshTok)
}

func TestSaveKiroAPIKeyConnection_SealsCredentialsAcrossUpdate(t *testing.T) {
	const key1 = "kiro-apikey-secret-1"
	const key2 = "kiro-apikey-secret-2"
	handler, repo := setupSealedOAuthHandler(t)

	rec1 := httptest.NewRecorder()
	handler.saveKiroAPIKeyConnection(rec1, "kiro-ak-test", "Initial Kiro", "kiro@example.com", map[string]any{
		"apiKey":      key1,
		"accessToken": key1,
	})
	if rec1.Code != http.StatusOK {
		t.Fatalf("create kiro api_key status = %d: %s", rec1.Code, rec1.Body.String())
	}
	assertConnectionRedactedAndHydrated(t, repo, "kiro-ak-test", key1)

	got1, _ := repo.GetProviderConnectionByID("kiro-ak-test")
	if got1.AuthType != "api_key" {
		t.Fatalf("authType = %q, want api_key", got1.AuthType)
	}

	rec2 := httptest.NewRecorder()
	handler.saveKiroAPIKeyConnection(rec2, "kiro-ak-test", "Updated Kiro", "kiro@example.com", map[string]any{
		"apiKey":      key2,
		"accessToken": key2,
	})
	if rec2.Code != http.StatusOK {
		t.Fatalf("update kiro api_key status = %d: %s", rec2.Code, rec2.Body.String())
	}
	assertConnectionRedactedAndHydrated(t, repo, "kiro-ak-test", key2)
	got2, _ := repo.GetProviderConnectionByID("kiro-ak-test")
	if got2.Name == nil || *got2.Name != "Updated Kiro" {
		t.Fatalf("expected updated name on kiro api_key connection")
	}
}

func TestSaveSpecialConnection_SealsCredentialsAcrossUpdate(t *testing.T) {
	const tok1 = "special-at-secret-1"
	const rt1 = "special-rt-secret-1"
	const tok2 = "special-at-secret-2"
	const rt2 = "special-rt-secret-2"
	handler, repo := setupSealedOAuthHandler(t)

	rec1 := httptest.NewRecorder()
	handler.saveSpecialConnection(rec1, "qwen", "qwen-spec-test", "Initial Special", "spec@example.com", map[string]any{
		"apiKey":       tok1,
		"accessToken":  tok1,
		"refreshToken": rt1,
	}, nil)
	if rec1.Code != http.StatusOK {
		t.Fatalf("create special connection status = %d: %s", rec1.Code, rec1.Body.String())
	}
	assertConnectionRedactedAndHydrated(t, repo, "qwen-spec-test", tok1, rt1)

	rec2 := httptest.NewRecorder()
	handler.saveSpecialConnection(rec2, "qwen", "qwen-spec-test", "Updated Special", "spec@example.com", map[string]any{
		"apiKey":       tok2,
		"accessToken":  tok2,
		"refreshToken": rt2,
	}, nil)
	if rec2.Code != http.StatusOK {
		t.Fatalf("update special connection status = %d: %s", rec2.Code, rec2.Body.String())
	}
	assertConnectionRedactedAndHydrated(t, repo, "qwen-spec-test", tok2, rt2)
	got2, _ := repo.GetProviderConnectionByID("qwen-spec-test")
	if got2.Name == nil || *got2.Name != "Updated Special" {
		t.Fatalf("expected updated name on special connection")
	}
}

func TestHandleOAuthImportKiroSocialAndCodexBulk_SealsCredentials(t *testing.T) {
	t.Run("HandleOAuthImport", func(t *testing.T) {
		const apiKey = "import-secret-ak"
		const rt = "import-secret-rt"
		handler, repo := setupSealedOAuthHandler(t)

		req := httptest.NewRequest(http.MethodPost, "/api/oauth/codex/import",
			strings.NewReader(`{"apiKey":"`+apiKey+`","refreshToken":"`+rt+`","name":"Imported Codex"}`))
		req.SetPathValue("provider", "codex")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.HandleOAuthImport(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("HandleOAuthImport status = %d: %s", rec.Code, rec.Body.String())
		}
		var out struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.ID == "" {
			t.Fatalf("unmarshal HandleOAuthImport response: %v", err)
		}
		assertConnectionRedactedAndHydrated(t, repo, out.ID, apiKey, rt)
	})

	t.Run("HandleOAuthKiroSocialExchange", func(t *testing.T) {
		const at = "kiro-soc-at-secret"
		const rt = "kiro-soc-rt-secret"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"accessToken":"` + at + `","refreshToken":"` + rt + `","expiresIn":3600,"profileArn":"arn:kiro"}`))
		}))
		defer srv.Close()
		oldURL := kiroSocialTokenURL
		kiroSocialTokenURL = srv.URL
		t.Cleanup(func() { kiroSocialTokenURL = oldURL })

		handler, repo := setupSealedOAuthHandler(t)
		req := httptest.NewRequest(http.MethodPost, "/api/oauth/kiro/social-exchange",
			strings.NewReader(`{"code":"code-1","codeVerifier":"ver-1","provider":"github"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.HandleOAuthKiroSocialExchange(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("HandleOAuthKiroSocialExchange status = %d: %s", rec.Code, rec.Body.String())
		}
		var out struct {
			Connection struct {
				ID string `json:"id"`
			} `json:"connection"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Connection.ID == "" {
			t.Fatalf("unmarshal HandleOAuthKiroSocialExchange response: %v", err)
		}
		assertConnectionRedactedAndHydrated(t, repo, out.Connection.ID, at, rt)
	})

	t.Run("HandleOAuthCodexBulkImport", func(t *testing.T) {
		const at = "codex-bulk-at-secret"
		handler, repo := setupSealedOAuthHandler(t)
		req := httptest.NewRequest(http.MethodPost, "/api/oauth/codex/bulk-import",
			strings.NewReader(`{"tokens":[{"accessToken":"`+at+`","name":"Bulk Codex"}]}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.HandleOAuthCodexBulkImport(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("HandleOAuthCodexBulkImport status = %d: %s", rec.Code, rec.Body.String())
		}
		var out struct {
			Imported []string `json:"imported"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Imported) != 1 {
			t.Fatalf("unmarshal HandleOAuthCodexBulkImport response: %v", err)
		}
		assertConnectionRedactedAndHydrated(t, repo, out.Imported[0], at)
	})
}
