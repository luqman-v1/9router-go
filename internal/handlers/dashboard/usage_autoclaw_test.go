package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/models"
)

func autoclawTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/agent-assetmgr/api/v2/wallets", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("X-Auth-Sign"); got == "" {
			t.Errorf("wallets: missing X-Auth-Sign")
		}
		if got := r.Header.Get("Authorization"); !strings.HasPrefix(got, "Bearer ") {
			t.Errorf("wallets: Authorization = %q, want Bearer…", got)
		}
		_, _ = w.Write([]byte(`{"code":0,"msg":"SUCCESS","data":{"total_balance":1464,"wallets":[
			{"public_wallet_type":"reward","display_name":"Reward Points","balance":0,"balance_view":"0","display":false,"priority":10},
			{"public_wallet_type":"daily","display_name":"Daily Points","balance":0,"balance_view":"0","display":false,"priority":20},
			{"public_wallet_type":"subscription","display_name":"Subscription Points","balance":0,"balance_view":"0","display":false,"priority":30}
		]}}`))
	})
	mux.HandleFunc("/agent-assetmgr/api/v1/wallet-instances", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"msg":"SUCCESS","data":{"total_balance":1464,"wallet_instances":[
			{"wallet_type":"earned","wallet_scope":"campaign","public_wallet_type":"reward","balance":1464,"display":true,"status":"active","effective_at":"2026-12-07T15:17:03+08:00"},
			{"wallet_type":"earned","wallet_scope":"long_term","public_wallet_type":"reward","balance":0,"display":true,"status":"active","effective_at":"2026-12-04T17:21:12+08:00"}
		]}}`))
	})
	mux.HandleFunc("/agent-assetmgr/api/v1/ledgers_std", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"msg":"SUCCESS","data":{"entries":[
			{"amount":-1,"description":"AutoClaw Auto model usage"},
			{"amount":1500,"description":"New-user credits (Day 4/7) +1500"},
			{"amount":10000,"description":"New-user credits (Day 1/7) +10000"}
		]}}`))
	})
	return httptest.NewServer(mux)
}

func TestFetchAutoclawUsageRows(t *testing.T) {
	srv := autoclawTestServer(t)
	t.Cleanup(srv.Close)
	prev := autoclawUsageOrigin
	autoclawUsageOrigin = srv.URL
	t.Cleanup(func() { autoclawUsageOrigin = prev })

	res := fetchAutoclawUsage(context.Background(), "Bearer tok-test", "dev-1", "")
	if res.message != "" {
		t.Fatalf("message = %q, want quota rows", res.message)
	}
	if res.plan != "AutoClaw (Day 4/7)" {
		t.Errorf("plan = %q, want AutoClaw (Day 4/7)", res.plan)
	}
	if len(res.quotas) != 3 {
		t.Fatalf("quotas = %d rows, want 3 (reward, daily, subscription): %v", len(res.quotas), res.quotas)
	}
	daily, ok := res.quotas["Daily Points"].(map[string]any)
	if !ok {
		t.Fatalf("missing Daily Points row: %v", res.quotas)
	}
	if daily["isCreditBalance"] != true || daily["currency"] != "credits" {
		t.Errorf("daily row = %v, want credit balance in credits", daily)
	}
	if daily["remaining"] != float64(0) {
		t.Errorf("daily remaining = %v, want 0", daily["remaining"])
	}
	reward, ok := res.quotas["Reward Points"].(map[string]any)
	if !ok {
		t.Fatalf("missing Reward Points row: %v", res.quotas)
	}
	if reward["resetAt"] != "2026-12-07T15:17:03+08:00" {
		t.Errorf("reward resetAt = %v, want campaign effective_at", reward["resetAt"])
	}
	if res.extra["campaignDay"] != "Day 4/7" {
		t.Errorf("campaignDay extra = %v, want Day 4/7", res.extra["campaignDay"])
	}
}

func TestFetchAutoclawUsageAuthAndEmpty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":410000,"msg":"Invalid access token"}`))
	}))
	t.Cleanup(srv.Close)
	prev := autoclawUsageOrigin
	autoclawUsageOrigin = srv.URL
	t.Cleanup(func() { autoclawUsageOrigin = prev })

	res := fetchAutoclawUsage(context.Background(), "Bearer tok", "dev-1", "")
	if res.bare != true || !strings.Contains(res.message, "re-authorize") {
		t.Errorf("401 result = %+v, want bare re-authorize message", res)
	}

	res = fetchAutoclawUsage(context.Background(), "  ", "dev-1", "")
	if res.bare != true || !strings.Contains(res.message, "no access token") {
		t.Errorf("empty-token result = %+v, want bare no-token message", res)
	}
}

func TestFetchProviderUsageDispatchesAutoclaw(t *testing.T) {
	srv := autoclawTestServer(t)
	t.Cleanup(srv.Close)
	prev := autoclawUsageOrigin
	autoclawUsageOrigin = srv.URL
	t.Cleanup(func() { autoclawUsageOrigin = prev })

	data := map[string]any{
		"accessToken": "Bearer tok-test",
		"apiKey":      "refresh-tok|dev-1|appkey",
		"providerSpecificData": map[string]any{
			"deviceId": "dev-1",
		},
	}
	res, ok := fetchProviderUsage(context.Background(), "autoclaw", data)
	if !ok || len(res.quotas) == 0 {
		t.Fatalf("fetchProviderUsage(autoclaw) = ok:%v quotas:%d, want rows", ok, len(res.quotas))
	}
	// Response must round-trip through the frontend default parser shape:
	// every row carries isCreditBalance + currency.
	var raw map[string]any
	blob, _ := json.Marshal(res.toResponse())
	if err := json.Unmarshal(blob, &raw); err != nil {
		t.Fatalf("marshal response: %v", err)
	}
	quotas, _ := raw["quotas"].(map[string]any)
	if quotas == nil || len(quotas) == 0 {
		t.Fatalf("toResponse quotas empty: %v", raw)
	}
	for name, v := range quotas {
		row, _ := v.(map[string]any)
		if row["isCreditBalance"] != true {
			t.Errorf("row %q missing isCreditBalance: %v", name, row)
		}
	}
}

func TestAutoclawUsageEligible(t *testing.T) {
	conn := &models.ProviderConnection{Provider: "autoclaw", AuthType: "oauth"}
	if !isUsageEligibleConnection(conn) {
		t.Error("autoclaw oauth connection must be usage-eligible for the quota tracker")
	}
	keyConn := &models.ProviderConnection{Provider: "autoclaw", AuthType: "apikey"}
	if isUsageEligibleConnection(keyConn) {
		t.Error("autoclaw apikey connection must stay ineligible (oauth-only provider)")
	}
}

func TestAutoclawSplitCredential(t *testing.T) {
	rt, dev, key := autoclawSplitCredential("refresh-tok|dev-9|appkey-9")
	if rt != "refresh-tok" || dev != "dev-9" || key != "appkey-9" {
		t.Errorf("split = (%q,%q,%q), want (refresh-tok,dev-9,appkey-9)", rt, dev, key)
	}
	rt, dev, key = autoclawSplitCredential("only-refresh")
	if rt != "only-refresh" || dev != "" || key != "" {
		t.Errorf("bare split = (%q,%q,%q), want (only-refresh,,)", rt, dev, key)
	}
}
