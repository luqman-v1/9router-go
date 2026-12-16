package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/models"
	"9router/proxy/internal/proxy/kiroidentity"
)

// Kiro's client-version gate answers "This version of Kiro is no longer
// supported" to a stale identity, so the live catalog must present the same
// shared identity the refresh path sends (upstream decolua/9router@ada236da).
// The machine id stays a sha256 of the account seed, so no raw credential
// reaches a header.
func TestFetchKiroLiveCatalogSendsSharedIDEIdentity(t *testing.T) {
	var gotUA, gotAmzUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		gotAmzUA = r.Header.Get("x-amz-user-agent")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":[{"modelId":"auto"}]}`))
	}))
	defer srv.Close()

	prev := kiroCatalogBaseURL
	kiroCatalogBaseURL = srv.URL + "/%s"
	t.Cleanup(func() { kiroCatalogBaseURL = prev })

	const accessToken = "token-kiro"
	h := &ChatHandler{Client: srv.Client()}
	connData := &shared.ConnectionData{
		AccessToken:          accessToken,
		ProviderSpecificData: map[string]any{},
	}
	got := h.fetchKiroLiveCatalog(context.Background(), &models.ProviderConnection{ID: "conn-kiro"}, connData, accessToken)
	if len(got) == 0 {
		t.Fatal("catalog fetch returned no models")
	}

	wantUA, wantAmzUA := kiroidentity.Headers(accessToken, "runtime")
	if gotUA != wantUA {
		t.Errorf("User-Agent = %q, want shared runtime identity %q", gotUA, wantUA)
	}
	if gotAmzUA != wantAmzUA {
		t.Errorf("x-amz-user-agent = %q, want %q", gotAmzUA, wantAmzUA)
	}
	if !strings.Contains(gotUA, "api/codewhispererruntime#1.0.0 m/N,E KiroIDE-1.4.154-") {
		t.Error("User-Agent must name the runtime SDK client and KiroIDE-1.4.154")
	}
	if !strings.HasSuffix(gotUA, kiroidentity.MachineID(accessToken)) {
		t.Error("User-Agent must end in the sha256 machine id of the account seed")
	}
	if strings.Contains(gotUA+gotAmzUA, accessToken) {
		t.Errorf("identity headers leak the raw credential: %q / %q", gotUA, gotAmzUA)
	}
}
