package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/models"
)

// The live catalog refresh is the one Kiro path that never announced its
// TokenType: an API-key or external-IdP credential then reads as a Builder ID
// session, CodeWhisperer answers 400 Invalid profileArn, and the connection
// silently falls back to the static catalog (upstream decolua/9router#ba2bbd68).
// Every auth path now sends what the request path sends.
func TestFetchKiroLiveCatalogSendsTokenTypeAndEffectiveProfileArn(t *testing.T) {
	for _, tc := range []struct {
		name           string
		authMethod     string
		profileArn     string
		wantTokenType  string
		wantProfileArn string
	}{
		{
			name:          "api key announces API_KEY and sends no stored ARN",
			authMethod:    "api_key",
			profileArn:    "arn:aws:codewhisperer:us-east-1:999:profile/FOREIGN",
			wantTokenType: "API_KEY",
		},
		{
			name:          "external IdP announces EXTERNAL_IDP",
			authMethod:    "external_idp",
			wantTokenType: "EXTERNAL_IDP",
		},
		{
			name:       "IdP sends no TokenType but drops the stored ARN too",
			authMethod: "idc",
			profileArn: "arn:aws:codewhisperer:us-east-1:999:profile/FOREIGN",
		},
		{
			name:       "builder id sends no TokenType and no ARN",
			authMethod: "builder-id",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotTokenType, gotProfileArn string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotTokenType = r.Header.Get("TokenType")
				gotProfileArn = r.URL.Query().Get("profileArn")
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"models":[{"modelId":"auto","modelName":"Auto","tokenLimits":{"maxInputTokens":300000}}]}`))
			}))
			defer srv.Close()

			prev := kiroCatalogBaseURL
			kiroCatalogBaseURL = srv.URL + "/%s"
			t.Cleanup(func() { kiroCatalogBaseURL = prev })

			psd := map[string]any{}
			if tc.authMethod != "" {
				psd["authMethod"] = tc.authMethod
			}
			if tc.profileArn != "" {
				psd["profileArn"] = tc.profileArn
			}
			h := &ChatHandler{Client: srv.Client()}
			conn := &models.ProviderConnection{ID: "conn-kiro"}
			connData := &shared.ConnectionData{
				AccessToken:          "token-kiro",
				ProviderSpecificData: psd,
			}
			got := h.fetchKiroLiveCatalog(context.Background(), conn, connData, connData.AccessToken)
			if len(got) == 0 {
				t.Fatal("catalog fetch returned no models")
			}
			if gotTokenType != tc.wantTokenType {
				t.Errorf("TokenType = %q, want %q", gotTokenType, tc.wantTokenType)
			}
			if gotProfileArn != tc.wantProfileArn {
				t.Errorf("profileArn = %q, want %q", gotProfileArn, tc.wantProfileArn)
			}
		})
	}
}

// A builder-id connection with its own ARN keeps sending it: an explicit
// per-connection ARN always wins, and the region it names is queried.
func TestFetchKiroLiveCatalogKeepsExplicitProfileArn(t *testing.T) {
	var gotProfileArn string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotProfileArn = r.URL.Query().Get("profileArn")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":[{"modelId":"auto"}]}`))
	}))
	defer srv.Close()

	prev := kiroCatalogBaseURL
	kiroCatalogBaseURL = srv.URL + "/%s"
	t.Cleanup(func() { kiroCatalogBaseURL = prev })

	h := &ChatHandler{Client: srv.Client()}
	connData := &shared.ConnectionData{
		AccessToken: "token-kiro",
		ProviderSpecificData: map[string]any{
			"profileArn": "arn:aws:codewhisperer:eu-central-1:123456789012:profile/ABC",
		},
	}
	_ = h.fetchKiroLiveCatalog(context.Background(), &models.ProviderConnection{ID: "conn-kiro"}, connData, connData.AccessToken)
	want := "arn:aws:codewhisperer:eu-central-1:123456789012:profile/ABC"
	if gotProfileArn != want {
		t.Errorf("profileArn = %q, want %q", gotProfileArn, want)
	}
}
