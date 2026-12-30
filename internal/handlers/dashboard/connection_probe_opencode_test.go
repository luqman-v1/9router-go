package dashboard

import (
	"context"
	"net/http"
	"testing"

	"9router/proxy/internal/proxy/oauth"
)

// An OpenCode Console sign-in stores the device-grant access token as an OAuth
// connection, so the dashboard probe must prove it against the Console member
// endpoint (upstream decolua/9router 3fd1242,
// src/app/api/providers/[id]/test/testUtils.js OAUTH_TEST_CONFIG) rather than
// spending inference quota on a chat call. The URL is spelled literally so the
// file compiles on the base tree, where the assertion fails as a behavioural
// red (no probe reaches the Console at all).
func TestTestConnection_OpencodeConsoleProbesMemberEndpoint(t *testing.T) {
	for _, provider := range []string{"opencode-go", "opencode-zen"} {
		t.Run(provider, func(t *testing.T) {
			repo, cleanup := setupProbeTestDB(t)
			defer cleanup()

			payload := `{"accessToken":"console-access-token","expiresAt":"2099-01-01T00:00:00Z"}`
			if err := repo.CreateProviderConnectionFull(context.Background(), "conn-"+provider, provider, "oauth", "Console", nil, payload); err != nil {
				t.Fatalf("create connection: %v", err)
			}

			var gotMethod, gotURL, gotAuth, gotUA string
			original := connectionProbeDo
			connectionProbeDo = func(_ context.Context, _ *http.Client, method, rawURL string, headers map[string]string, _ []byte) (int, []byte, error) {
				gotMethod, gotURL = method, rawURL
				gotAuth, gotUA = headers["Authorization"], headers["User-Agent"]
				return http.StatusOK, []byte(`{"id":"user-1","email":"dev@example.com"}`), nil
			}
			t.Cleanup(func() { connectionProbeDo = original })

			_, body := postTestConnection(t, repo, "conn-"+provider)
			if body["valid"] != true {
				t.Fatalf("expected valid, got %v (%v)", body["valid"], body["error"])
			}
			if gotURL == "" {
				t.Fatal("the probe never ran: no Console member endpoint call")
			}
			if gotMethod != http.MethodGet {
				t.Errorf("method = %s, want GET", gotMethod)
			}
			if gotURL != "https://opencode.ai/console/api/user" {
				t.Errorf("url = %s, want the Console member endpoint", gotURL)
			}
			if want := "Bearer console-access-token"; gotAuth != want {
				t.Errorf("Authorization = %q, want %q", gotAuth, want)
			}
			if gotUA != "opencode/1.18.31" {
				t.Errorf("User-Agent = %q, want the OpenCode CLI agent", gotUA)
			}
		})
	}
}

// The Console token is refreshable like the chat lane's: an expired connection
// renews through the shared refresher registry before the member endpoint is
// probed, and the probe then runs with the fresh token.
func TestTestConnection_OpencodeConsoleRefreshesExpiredToken(t *testing.T) {
	repo, cleanup := setupProbeTestDB(t)
	defer cleanup()

	const provider = "opencode-go"
	payload := `{"accessToken":"stale","refreshToken":"console-refresh","expiresAt":"2020-01-01T00:00:00Z"}`
	if err := repo.CreateProviderConnectionFull(context.Background(), "conn-ocg-expired", provider, "oauth", "Console", nil, payload); err != nil {
		t.Fatalf("create connection: %v", err)
	}

	original := oauth.Get(provider)
	oauth.Register(provider, func(_ context.Context, _ *oauth.Params) (*oauth.TokenResult, error) {
		return &oauth.TokenResult{AccessToken: "fresh-console-token", RefreshToken: "fresh-refresh", ExpiresIn: 3600}, nil
	})
	t.Cleanup(func() {
		if original != nil {
			oauth.Register(provider, original)
		} else {
			oauth.Unregister(provider)
		}
	})

	var gotAuth string
	originalProbe := connectionProbeDo
	connectionProbeDo = func(_ context.Context, _ *http.Client, _, _ string, headers map[string]string, _ []byte) (int, []byte, error) {
		gotAuth = headers["Authorization"]
		return http.StatusOK, []byte(`{"id":"user-1"}`), nil
	}
	t.Cleanup(func() { connectionProbeDo = originalProbe })

	_, body := postTestConnection(t, repo, "conn-ocg-expired")
	if body["valid"] != true || body["refreshed"] != true {
		t.Fatalf("unexpected body: %v", body)
	}
	if want := "Bearer fresh-console-token"; gotAuth != want {
		t.Errorf("Authorization = %q, want the refreshed token", gotAuth)
	}
	data := readConnectionData(t, repo, "conn-ocg-expired")
	if data["accessToken"] != "fresh-console-token" {
		t.Errorf("refreshed access token not persisted: %v", data["accessToken"])
	}
	if data["expiresAt"] == "2020-01-01T00:00:00Z" {
		t.Error("expected expiresAt to move after the refresh")
	}
}

// The Console probe var-spot check: the config really points at the Console
// member endpoint for both lanes, so a typo cannot send the device-grant
// bearer to the inference host.
func TestOpencodeConsoleProbeConfig(t *testing.T) {
	for _, provider := range []string{"opencode-go", "opencode-zen"} {
		cfg, ok := oauthProbeConfigs[provider]
		if !ok {
			t.Fatalf("%s missing from oauthProbeConfigs", provider)
		}
		if cfg.url != "https://opencode.ai/console/api/user" {
			t.Errorf("%s probe url = %s, want the Console member endpoint", provider, cfg.url)
		}
		if cfg.authHeader != "Authorization" || cfg.authPrefix != "Bearer " {
			t.Errorf("%s probe auth = %s %q", provider, cfg.authHeader, cfg.authPrefix)
		}
		if !cfg.refreshable {
			t.Errorf("%s probe must be refreshable so a rejected bearer renews inline (got refreshable=%v)", provider, cfg.refreshable)
		}
	}
}
