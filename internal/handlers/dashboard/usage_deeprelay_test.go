package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// stubDeepRelayBalance repoints the wallet endpoint at a test server.
func stubDeepRelayBalance(t *testing.T, url string) {
	t.Helper()
	previous := deeprelayBalanceURL
	deeprelayBalanceURL = url
	t.Cleanup(func() { deeprelayBalanceURL = previous })
}

// stubDeepRelayUsage repoints the best-effort spend-history endpoint.
func stubDeepRelayUsage(t *testing.T, url string) {
	t.Helper()
	previous := deeprelayUsageURL
	deeprelayUsageURL = url
	t.Cleanup(func() { deeprelayUsageURL = previous })
}

// deepRelayServer serves the wallet body plus the spend-history body. Both
// endpoints are stubbed together so a test never reaches the real vendor.
func deepRelayServer(t *testing.T, balanceBody, usageBody string, usageStatus int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/billing/balance":
			_, _ = w.Write([]byte(balanceBody))
		case "/v1/usage":
			if usageStatus != 0 {
				w.WriteHeader(usageStatus)
				return
			}
			_, _ = w.Write([]byte(usageBody))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func stubDeepRelayBoth(t *testing.T, balanceBody, usageBody string, usageStatus int) {
	t.Helper()
	srv := deepRelayServer(t, balanceBody, usageBody, usageStatus)
	stubDeepRelayBalance(t, srv.URL+"/v1/billing/balance")
	stubDeepRelayUsage(t, srv.URL+"/v1/usage?bucket=day")
}

// TestFetchDeepRelayUsage_BalanceIsCreditRow covers the documented balance
// contract: balance_dollars becomes a credit balance row, not a percentage,
// because the wallet has no spend cap to divide by.
func TestFetchDeepRelayUsage_BalanceIsCreditRow(t *testing.T) {
	var sawAuth, sawUsageQuery string
	var usageCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/billing/balance":
			sawAuth = r.Header.Get("Authorization")
			_, _ = w.Write([]byte(`{"balance_cents":12345,"balance_dollars":123.45,"auto_pay_enabled":false,"burn_cents_per_hour":null}`))
		case "/v1/usage":
			usageCalls++
			sawUsageQuery = r.URL.RawQuery
			_, _ = w.Write([]byte(`{"data":[],"next_cursor":null}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	stubDeepRelayBalance(t, srv.URL+"/v1/billing/balance")
	stubDeepRelayUsage(t, srv.URL+"/v1/usage?bucket=day")

	res := fetchDeepRelayUsage(context.Background(), "deeprelay_live_x")
	if res.message != "" {
		t.Fatalf("unexpected message: %s", res.message)
	}
	if sawAuth != "Bearer deeprelay_live_x" {
		t.Errorf("Authorization = %q, want bearer key", sawAuth)
	}
	if res.plan != "DeepRelay" {
		t.Errorf("plan = %q, want DeepRelay", res.plan)
	}
	row, ok := res.quotas["Wallet Balance"].(map[string]any)
	if !ok {
		t.Fatalf("missing Wallet Balance row: %v", res.quotas)
	}
	if row["total"] != 123.45 {
		t.Errorf("total = %v, want 123.45", row["total"])
	}
	if row["isCreditBalance"] != true || row["currency"] != "$" {
		t.Errorf("row = %v, want credit balance in dollars", row)
	}
	// burn_cents_per_hour is null and the spend history is empty: neither
	// extra row exists.
	if len(res.quotas) != 1 {
		t.Errorf("quotas = %v, want the balance row only", res.quotas)
	}
	if usageCalls != 1 || sawUsageQuery != "bucket=day" {
		t.Errorf("spend read: calls=%d query=%q, want one call with bucket=day", usageCalls, sawUsageQuery)
	}
}

// TestFetchDeepRelayUsage_FallsBackToCents keeps the row populated when the
// server omits balance_dollars but still reports cents.
func TestFetchDeepRelayUsage_FallsBackToCents(t *testing.T) {
	stubDeepRelayBoth(t, `{"balance_cents":500}`, `{"data":[]}`, 0)

	res := fetchDeepRelayUsage(context.Background(), "k")
	row, ok := res.quotas["Wallet Balance"].(map[string]any)
	if !ok {
		t.Fatalf("missing Wallet Balance row: %v (message %q)", res.quotas, res.message)
	}
	if row["total"] != 5.0 {
		t.Errorf("total = %v, want 5.00 from 500 cents", row["total"])
	}
}

func TestFetchDeepRelayUsage_RejectedKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	stubDeepRelayBalance(t, srv.URL+"/v1/billing/balance")

	res := fetchDeepRelayUsage(context.Background(), "bad")
	if res.plan != "DeepRelay" || res.message == "" {
		t.Errorf("want a DeepRelay message on 401, got plan=%q message=%q", res.plan, res.message)
	}
	if !strings.Contains(res.message, "authentication failed") {
		t.Errorf("message = %q, want the authentication-failed wording", res.message)
	}
}

// TestFetchDeepRelayUsage_403Scope pins the scope message: a key without
// billing:read is usable for chat but cannot see the wallet, and the row must
// say so instead of a generic forbidden.
func TestFetchDeepRelayUsage_403Scope(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"insufficient_scope","message":"billing:read required"}}`))
	}))
	t.Cleanup(srv.Close)
	stubDeepRelayBalance(t, srv.URL+"/v1/billing/balance")

	res := fetchDeepRelayUsage(context.Background(), "deeprelay_abc")
	if !strings.Contains(res.message, "billing:read") {
		t.Errorf("message = %q, want the billing:read scope explanation", res.message)
	}
	if res.quotas != nil {
		t.Errorf("quotas = %v, want none on 403", res.quotas)
	}
}

func TestFetchDeepRelayUsage_NoCredential(t *testing.T) {
	res := fetchDeepRelayUsage(context.Background(), "   ")
	if res.message == "" {
		t.Error("expected a message when no API key is present")
	}
}

// TestFetchDeepRelayUsage_BurnRowOnlyWhenReported keeps the burn row absent
// for a zero rate: a permanent "0 used · Unlimited" row is noise.
func TestFetchDeepRelayUsage_BurnRowOnlyWhenReported(t *testing.T) {
	stubDeepRelayBoth(t, `{"balance_dollars":4.45,"burn_cents_per_hour":250}`, `{"data":[]}`, 0)

	res := fetchDeepRelayUsage(context.Background(), "deeprelay_abc")
	burn, ok := res.quotas["Burn rate ($/h)"].(map[string]any)
	if !ok {
		t.Fatalf("missing Burn rate ($/h) row: %v", res.quotas)
	}
	if burn["used"] != 2.5 {
		t.Errorf("used = %v, want 2.5 (250 cents per hour)", burn["used"])
	}
	if burn["unlimited"] != true || burn["remainingPercentage"] != float64(100) {
		t.Errorf("burn row = %v, want an unlimited 100%% row", burn)
	}
	if burn["total"] != float64(0) {
		t.Errorf("total = %v, want 0 (a rate has no cap)", burn["total"])
	}
}

func TestFetchDeepRelayUsage_ZeroBurnHasNoRow(t *testing.T) {
	stubDeepRelayBoth(t, `{"balance_dollars":4.45,"burn_cents_per_hour":0}`, `{"data":[]}`, 0)

	res := fetchDeepRelayUsage(context.Background(), "deeprelay_abc")
	if _, ok := res.quotas["Burn rate ($/h)"]; ok {
		t.Errorf("burn row present for a zero rate: %v", res.quotas)
	}
}

// TestFetchDeepRelayUsage_SpendRowSumsCostCents sums the per-day history into
// one unlimited spend row (upstream spendQuota).
func TestFetchDeepRelayUsage_SpendRowSumsCostCents(t *testing.T) {
	stubDeepRelayBoth(t,
		`{"balance_cents":445,"balance_dollars":4.45,"burn_cents_per_hour":0}`,
		`{"data":[{"bucket_start":"2026-11-09T00:00:00.000Z","cost_cents":120},{"bucket_start":"2026-11-10T00:00:00.000Z","cost_cents":355}],"next_cursor":null}`,
		0)

	res := fetchDeepRelayUsage(context.Background(), "deeprelay_abc")
	spend, ok := res.quotas["Spend (30d)"].(map[string]any)
	if !ok {
		t.Fatalf("missing Spend (30d) row: %v", res.quotas)
	}
	if spend["used"] != 4.75 {
		t.Errorf("used = %v, want 4.75 (120 + 355 cents)", spend["used"])
	}
	if spend["unlimited"] != true || spend["remainingPercentage"] != float64(100) {
		t.Errorf("spend row = %v, want an unlimited 100%% row", spend)
	}
}

// TestFetchDeepRelayUsage_EmptyHistoryHasNoRow keeps the row absent when the
// vendor reports no usage records at all.
func TestFetchDeepRelayUsage_EmptyHistoryHasNoRow(t *testing.T) {
	stubDeepRelayBoth(t, `{"balance_dollars":4.45}`, `{"data":[],"next_cursor":null}`, 0)

	res := fetchDeepRelayUsage(context.Background(), "deeprelay_abc")
	if _, ok := res.quotas["Spend (30d)"]; ok {
		t.Errorf("spend row present for an empty history: %v", res.quotas)
	}
	if res.message != "" {
		t.Errorf("message = %q, want none (the balance row stands)", res.message)
	}
}

// TestFetchDeepRelayUsage_SpendFailureKeepsBalance proves the spend read is
// best-effort: a failing history endpoint must not cost the balance row.
func TestFetchDeepRelayUsage_SpendFailureKeepsBalance(t *testing.T) {
	stubDeepRelayBoth(t, `{"balance_dollars":4.45}`, ``, http.StatusInternalServerError)

	res := fetchDeepRelayUsage(context.Background(), "deeprelay_abc")
	if _, ok := res.quotas["Wallet Balance"].(map[string]any); !ok {
		t.Fatalf("balance row lost on a spend failure: %v (message %q)", res.quotas, res.message)
	}
	if _, ok := res.quotas["Spend (30d)"]; ok {
		t.Errorf("spend row present after a 500: %v", res.quotas)
	}
}

func TestDeepRelayIsUsageEligible(t *testing.T) {
	if !strSliceContains(usageSupportedProviders, "deeprelay") {
		t.Error("deeprelay missing from usageSupportedProviders")
	}
	if !strSliceContains(usageApikeyProviders, "deeprelay") {
		t.Error("deeprelay missing from usageApikeyProviders")
	}
	if !isUsageEligibleConnection(testUsageConn("deeprelay", "apikey")) {
		t.Error("deeprelay connection should be usage eligible")
	}
}
