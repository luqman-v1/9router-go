package chat

import (
	"context"
	"net/http"
	"testing"

	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/models"
	"9router/proxy/internal/proxy/executor"
)

// withQoderLiveDoer swaps the live-catalog transport for the duration of a test
// and records the URLs it was asked for.
func withQoderLiveDoer(t *testing.T, status int, body string, gotURL *string) {
	t.Helper()
	orig := qoderLiveDoer
	qoderLiveDoer = func() executor.QoderDoer {
		return func(_ context.Context, _ string, rawURL string, _ map[string]string, _ []byte) (int, []byte, error) {
			*gotURL = rawURL
			return status, []byte(body), nil
		}
	}
	t.Cleanup(func() { qoderLiveDoer = orig })
}

// A Teams connection's live catalog must come from the CN gateway's model list,
// never the intl api3 host: a cross-wired host would sign the request for one
// deployment and send it to the other (AGENTS.md section 3.A).
func TestQoderTeamLiveCatalogUsesCNModelList(t *testing.T) {
	var gotURL string
	withQoderLiveDoer(t, http.StatusOK, `{"chat":[{"key":"qfmodel","display_name":"Qwen Flash","enable":true}]}`, &gotURL)

	h := &ChatHandler{}
	conn := &models.ProviderConnection{ID: "c1", Provider: "qoder-team"}
	data := &shared.ConnectionData{
		AccessToken: "dt-team",
		ProviderSpecificData: map[string]any{
			"userId":    "u-1",
			"machineId": "m-1",
		},
	}
	models := h.fetchQoderLiveCatalog(context.Background(), conn, data, "dt-team")
	if gotURL != "https://gateway.qoder.com.cn/algo/api/v2/model/list" {
		t.Fatalf("model list url = %q", gotURL)
	}
	if len(models) == 0 || models[0].ID != "qfmodel" {
		t.Errorf("models = %+v, want the live qfmodel entry first", models)
	}
}

// The Teams alias resolves to the same CN endpoint table as the id itself.
func TestQoderTeamAliasResolvesToCNRegion(t *testing.T) {
	var gotURL string
	withQoderLiveDoer(t, http.StatusOK, `{"chat":[{"key":"auto","enable":true}]}`, &gotURL)

	h := &ChatHandler{}
	conn := &models.ProviderConnection{ID: "c1", Provider: "qdteam"}
	data := &shared.ConnectionData{
		AccessToken:          "dt-team",
		ProviderSpecificData: map[string]any{"userId": "u-1", "machineId": "m-1"},
	}
	h.fetchQoderLiveCatalog(context.Background(), conn, data, "dt-team")
	if gotURL != "https://gateway.qoder.com.cn/algo/api/v2/model/list" {
		t.Errorf("alias model list url = %q", gotURL)
	}
}
