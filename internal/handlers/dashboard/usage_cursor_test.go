package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The Jyh-cipher checksum is pinned against an independent transcription of
// the upstream algorithm (open-sse/utils/cursorChecksum.js,
// decolua/9router@3ef4d8e3) for fixed minute-stamps and machine ids.
func TestCursorChecksum(t *testing.T) {
	for _, tt := range []struct {
		unixMinutes int64
		machineID   string
		want        string
	}{
		{1796000000, "machine-1", "pabPxhMYmachine-1"},
		{1796000000, "abc123", "pabPxhMYabc123"},
		{0, "x", "paaoq6-0x"},
		{1, "y", "paaoq6-zy"},
		{1757123456, "ZZ9-pl", "pabQbgGGZZ9-pl"},
	} {
		if got := cursorChecksumAt(tt.unixMinutes, tt.machineID); got != tt.want {
			t.Errorf("cursorChecksumAt(%d, %q) = %q, want %q", tt.unixMinutes, tt.machineID, got, tt.want)
		}
	}
}

func TestCursorCleanToken(t *testing.T) {
	if got := cursorCleanToken("workos::cursor-token"); got != "cursor-token" {
		t.Errorf("cursorCleanToken(stored form) = %q, want cursor-token", got)
	}
	if got := cursorCleanToken("cursor-token"); got != "cursor-token" {
		t.Errorf("cursorCleanToken(bare form) = %q, want cursor-token", got)
	}
}

// The deterministic half of the header set: bearer token, machine-id
// fallback derivation, client key, session id and client version (upstream
// buildCursorHeaders).
func TestCursorUsageHeaders(t *testing.T) {
	headers := cursorUsageHeaders("workos::tok-123", "machine-1")
	if headers["authorization"] != "Bearer tok-123" {
		t.Errorf("authorization = %q, want Bearer tok-123", headers["authorization"])
	}
	if headers["x-cursor-client-version"] != "3.12.17" {
		t.Errorf("client version = %q, want 3.12.17", headers["x-cursor-client-version"])
	}
	if headers["x-cursor-client-type"] != "ide" || headers["x-ghost-mode"] != "true" {
		t.Errorf("identity headers = %q / %q, want ide / true", headers["x-cursor-client-type"], headers["x-ghost-mode"])
	}
	if headers["x-cursor-checksum"] == "" {
		t.Error("x-cursor-checksum is empty")
	}
	// No machine id stored: the IDE's sha256 derivation is the fallback.
	derived := cursorUsageHeaders("tok-123", "")
	wantKey := cursorHashed64Hex("tok-123", "machineId")
	if derived["x-cursor-checksum"] != cursorChecksum(wantKey) {
		t.Errorf("machine-id fallback checksum = %q, want the checksum over the derived id", derived["x-cursor-checksum"])
	}
	if derived["x-session-id"] != headers["x-session-id"] {
		t.Error("session id must be the deterministic uuidv5 over the token, not a random uuid")
	}
	if headers["x-client-key"] != cursorHashed64Hex("tok-123", "") {
		t.Errorf("x-client-key = %q, want sha256(token) hex", headers["x-client-key"])
	}
	// The JSON variant swaps the Connect content type for a JSON one.
	jsonHeaders := cursorConnectJSONHeaders("tok-123", "machine-1")
	if jsonHeaders["content-type"] != "application/json" || jsonHeaders["accept"] != "application/json" {
		t.Errorf("json headers = %q / %q, want application/json / application/json", jsonHeaders["content-type"], jsonHeaders["accept"])
	}
}

// pointCursorURLs redirects the three DashboardService calls at a test server.
func pointCursorURLs(base string) func() {
	period, plan, auth := cursorPeriodUsageURL, cursorPlanInfoURL, cursorAuthUsageURL
	cursorPeriodUsageURL = base + "/GetCurrentPeriodUsage"
	cursorPlanInfoURL = base + "/GetPlanInfo"
	cursorAuthUsageURL = base + "/auth/usage"
	return func() {
		cursorPeriodUsageURL, cursorPlanInfoURL, cursorAuthUsageURL = period, plan, auth
	}
}

// A Pro/Team plan reports cents-based spend buckets; the dashboard rows carry
// 2-decimal USD and the page's percentage semantics (upstream
// addPlanSpendQuotas + addOnDemandQuota).
func TestFetchCursorUsage_PlanSpendQuotas(t *testing.T) {
	var gotPeriodAuth string
	mux := http.NewServeMux()
	mux.HandleFunc("/GetCurrentPeriodUsage", func(w http.ResponseWriter, r *http.Request) {
		gotPeriodAuth = r.Header.Get("Authorization")
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("period content-type = %q, want application/json", ct)
		}
		_, _ = w.Write([]byte(`{
			"planUsage":{"limit":2000,"includedSpend":1200,"remaining":800,"totalPercentUsed":65,"autoPercentUsed":40,"apiPercentUsed":25},
			"spendLimitUsage":{"individualLimit":5000,"individualUsed":1200,"individualRemaining":3800},
			"billingCycleEnd":"2026-12-31T00:00:00Z",
			"displayMessage":"ignored when rows exist"
		}`))
	})
	mux.HandleFunc("/GetPlanInfo", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"planInfo":{"planName":"Pro+"}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	restore := pointCursorURLs(srv.URL)
	defer restore()

	res := fetchCursorUsage(context.Background(), "workos::tok-123", map[string]any{"machineId": "machine-1"})
	if res.message != "" {
		t.Fatalf("message = %q, want none (rows exist): %#v", res.message, res.quotas)
	}
	if res.plan != "Cursor Pro+" {
		t.Errorf("plan = %q, want Cursor Pro+", res.plan)
	}
	if gotPeriodAuth != "Bearer tok-123" {
		t.Errorf("period authorization = %q, want Bearer tok-123", gotPeriodAuth)
	}
	if row, ok := res.quotas["Plan (USD)"].(map[string]any); !ok {
		t.Fatalf("Plan (USD) row missing: %#v", res.quotas)
	} else {
		if row["used"] != 12.0 || row["total"] != 20.0 {
			t.Errorf("Plan row used/total = %v/%v, want 12/20", row["used"], row["total"])
		}
		if row["remainingPercentage"] != 35.0 {
			t.Errorf("Plan remainingPercentage = %v, want 35 (100-65, from totalPercentUsed)", row["remainingPercentage"])
		}
	}
	if row, ok := res.quotas["Auto models (%)"].(map[string]any); !ok {
		t.Fatal(`"Auto models (%)" row missing`)
	} else if row["used"] != 40.0 || row["remainingPercentage"] != 60.0 {
		t.Errorf("Auto row = %#v, want used 40 / remaining 60", row)
	}
	if row, ok := res.quotas["On-demand (USD)"].(map[string]any); !ok {
		t.Fatal(`"On-demand (USD)" row missing`)
	} else if row["used"] != 12.0 || row["total"] != 50.0 {
		t.Errorf("On-demand row = %#v, want used 12 / total 50", row)
	}
}

// A plan with no planUsage limit falls back to the percentage row.
func TestFetchCursorUsage_IncludedUsagePercent(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/GetCurrentPeriodUsage", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"planUsage":{"totalPercentUsed":72},"billingCycleEnd":"2026-12-31T00:00:00Z"}`))
	})
	mux.HandleFunc("/GetPlanInfo", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"planInfo":{"planName":"Ultra"}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	restore := pointCursorURLs(srv.URL)
	defer restore()

	res := fetchCursorUsage(context.Background(), "tok", nil)
	if row, ok := res.quotas["Included usage"].(map[string]any); !ok {
		t.Fatalf("Included usage row missing: %#v", res.quotas)
	} else if row["used"] != 72.0 || row["remainingPercentage"] != 28.0 {
		t.Errorf("Included row = %#v, want used 72 / remaining 28", row)
	}
	if res.plan != "Cursor Ultra" {
		t.Errorf("plan = %q, want Cursor Ultra", res.plan)
	}
}

// A pooled (team) spend limit produces the team row, not the individual one.
func TestFetchCursorUsage_TeamOnDemand(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/GetCurrentPeriodUsage", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"spendLimitUsage":{"pooledLimit":10000,"pooledUsed":3000},"billingCycleEnd":"2026-12-31T00:00:00Z"}`))
	})
	mux.HandleFunc("/GetPlanInfo", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	restore := pointCursorURLs(srv.URL)
	defer restore()

	res := fetchCursorUsage(context.Background(), "tok", nil)
	if _, ok := res.quotas["Team on-demand (USD)"]; !ok {
		t.Fatalf("Team on-demand (USD) row missing: %#v", res.quotas)
	}
	if _, ok := res.quotas["On-demand (USD)"]; ok {
		t.Error("individual row present on a pooled-only plan")
	}
	// The plan label read fails open: the default stands.
	if res.plan != "Cursor" {
		t.Errorf("plan = %q, want Cursor (label read failed open)", res.plan)
	}
}

// An empty period payload falls back to /auth/usage request buckets (the
// Enterprise shape).
func TestFetchCursorUsage_AuthUsageFallback(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/GetCurrentPeriodUsage", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"displayMessage":"No data for this plan"}`))
	})
	mux.HandleFunc("/auth/usage", func(w http.ResponseWriter, r *http.Request) {
		if auth := r.Header.Get("Authorization"); auth != "Bearer tok" {
			t.Errorf("auth usage authorization = %q, want Bearer tok", auth)
		}
		_, _ = w.Write([]byte(`{"startOfMonth":"2026-12-01T00:00:00Z","premium":{"maxRequestUsage":500,"numRequests":200},"free":{"maxRequestUsage":100,"numRequests":90}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	restore := pointCursorURLs(srv.URL)
	defer restore()

	res := fetchCursorUsage(context.Background(), "tok", nil)
	if res.message != "" {
		t.Fatalf("message = %q, want none (buckets exist)", res.message)
	}
	if row, ok := res.quotas["premium requests"].(map[string]any); !ok {
		t.Fatalf("premium requests row missing: %#v", res.quotas)
	} else if row["used"] != 200.0 || row["total"] != 500.0 {
		t.Errorf("premium row = %#v, want used 200 / total 500", row)
	}
	if row, ok := res.quotas["free requests"].(map[string]any); !ok {
		t.Fatalf("free requests row missing: %#v", res.quotas)
	} else if row["remainingPercentage"] != 10.0 {
		t.Errorf("free row remainingPercentage = %v, want 10", row["remainingPercentage"])
	}
}

// No rows anywhere: the provider's displayMessage is the operator-facing
// answer, and the generic fallback otherwise.
func TestFetchCursorUsage_NoQuotaData(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/GetCurrentPeriodUsage", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"displayMessage":"You are on a legacy plan."}`))
	})
	mux.HandleFunc("/auth/usage", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"startOfMonth":"2026-12-01T00:00:00Z"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	restore := pointCursorURLs(srv.URL)
	defer restore()

	res := fetchCursorUsage(context.Background(), "tok", nil)
	if res.message != "You are on a legacy plan." {
		t.Errorf("message = %q, want the provider displayMessage", res.message)
	}
	if len(res.quotas) != 0 {
		t.Errorf("quotas = %#v, want none", res.quotas)
	}

	mux2 := http.NewServeMux()
	mux2.HandleFunc("/GetCurrentPeriodUsage", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	})
	mux2.HandleFunc("/auth/usage", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	})
	srv2 := httptest.NewServer(mux2)
	defer srv2.Close()
	restore2 := pointCursorURLs(srv2.URL)
	defer restore2()

	res2 := fetchCursorUsage(context.Background(), "tok", nil)
	if res2.message != "Cursor connected. No quota data returned for this plan." {
		t.Errorf("message = %q, want the generic no-data message", res2.message)
	}
}

func TestFetchCursorUsage_AuthFailures(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		mux := http.NewServeMux()
		mux.HandleFunc("/GetCurrentPeriodUsage", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
		})
		srv := httptest.NewServer(mux)
		restore := pointCursorURLs(srv.URL)
		res := fetchCursorUsage(context.Background(), "tok", nil)
		restore()
		srv.Close()
		if res.message != "Cursor authentication failed. Reconnect the Cursor provider." {
			t.Errorf("status %d: message = %q, want the reconnect message", status, res.message)
		}
	}
}

func TestFetchCursorUsage_MissingToken(t *testing.T) {
	res := fetchCursorUsage(context.Background(), "", nil)
	if res.plan != "Cursor" || res.message != "Cursor access token not available. Reconnect Cursor to view quota." {
		t.Errorf("result = %#v, want the reconnect message on plan Cursor", res)
	}
}

// Integer-typed counts (json/v2 decodes JSON integers as int, not float64)
// must map the same as float spellings — the fields ride arbitrary wire JSON.
func TestFetchCursorUsage_IntegerTypedCounts(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/GetCurrentPeriodUsage", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"planUsage":{"limit":2000,"includedSpend":1200,"totalPercentUsed":65},"spendLimitUsage":{"individualLimit":5000,"individualUsed":1200,"individualRemaining":3800}}`))
	})
	mux.HandleFunc("/GetPlanInfo", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	restore := pointCursorURLs(srv.URL)
	defer restore()

	res := fetchCursorUsage(context.Background(), "tok", nil)
	row, ok := res.quotas["Plan (USD)"].(map[string]any)
	if !ok {
		t.Fatalf("Plan (USD) row missing: %#v", res.quotas)
	}
	if row["used"] != 12.0 || row["total"] != 20.0 {
		t.Errorf("integer-typed cents row = %#v, want used 12 / total 20", row)
	}
	demand, ok := res.quotas["On-demand (USD)"].(map[string]any)
	if !ok || demand["total"] != 50.0 || demand["used"] != 12.0 {
		t.Errorf("On-demand row = %#v, want used 12 / total 50", demand)
	}
}

// The wire's billingCycleEnd is an RFC3339 timestamp; the row carries the
// gateway's normalized resetAt (the same helper the other providers use).
func TestFetchCursorUsage_BillingCycleResetAt(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/GetCurrentPeriodUsage", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"planUsage":{"limit":100,"includedSpend":10},"billingCycleEnd":"2026-12-31T00:00:00Z"}`))
	})
	mux.HandleFunc("/GetPlanInfo", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	restore := pointCursorURLs(srv.URL)
	defer restore()

	res := fetchCursorUsage(context.Background(), "tok", nil)
	row, _ := res.quotas["Plan (USD)"].(map[string]any)
	want := usageResetTime("2026-12-31T00:00:00Z")
	if row["resetAt"] != want {
		t.Errorf("resetAt = %v, want %v", row["resetAt"], want)
	}
}
