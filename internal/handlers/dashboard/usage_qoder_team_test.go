package dashboard

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// qoder-team reads its quota from the CN openapi host through the same
// fetchQoderUsageAt path qoder-cn uses. The host is a package-level constant,
// so this pins the dispatch (a Teams row must not fall through to the intl
// default) and the CN quota parsing.
func TestFetchProviderUsage_QoderTeamDispatchesToQoderUsage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"userQuota":{"total":100,"used":10,"remaining":90,"unit":"credits"}}`))
	}))
	defer srv.Close()

	res := fetchQoderUsageAt(t.Context(), "dt-team", srv.URL)
	if res.message != "" {
		t.Fatalf("unexpected message: %s", res.message)
	}
	if _, ok := res.quotas["user"]; !ok {
		t.Fatalf("expected the user quota in %v", res.quotas)
	}
}

func TestFetchQoderUsage_ExchangesPATForQuotaToken(t *testing.T) {
	var quotaAuth string
	quota := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		quotaAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"userQuota":{"total":300,"used":1,"remaining":299,"unit":"credits"}}`))
	}))
	defer quota.Close()
	exchange := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/jobToken/exchange" {
			t.Errorf("exchange path = %q", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"token":"jt-quota-test"}`))
	}))
	defer exchange.Close()
	prev := qoderQuotaJobTokenURL
	qoderQuotaJobTokenURL = func(string) string { return exchange.URL + "/jobToken/exchange" }
	t.Cleanup(func() { qoderQuotaJobTokenURL = prev })

	res := fetchQoderUsageAt(t.Context(), "pt-test", quota.URL)
	if res.message != "" {
		t.Fatalf("unexpected message: %s", res.message)
	}
	if quotaAuth != "Bearer jt-quota-test" {
		t.Fatalf("quota Authorization = %q, want exchanged job token", quotaAuth)
	}
	if _, ok := res.quotas["user"]; !ok {
		t.Fatalf("expected user quota in %v", res.quotas)
	}
}
