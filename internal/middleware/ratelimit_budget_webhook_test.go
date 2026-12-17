package middleware

import (
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"9router/proxy/internal/budget"
	"9router/proxy/internal/db"
	"9router/proxy/internal/webhook"
)

// webhookReceiver captures the deliveries the budget gate fires, so the test
// waits out the fire-and-forget goroutine instead of sleeping.
type webhookDelivery struct {
	body map[string]any
}

func webhookReceiver(t *testing.T, count int) (*httptest.Server, chan webhookDelivery) {
	t.Helper()
	ch := make(chan webhookDelivery, count+4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Errorf("webhook body is not JSON: %v (%s)", err, body)
		}
		ch <- webhookDelivery{body: payload}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv, ch
}

func waitWebhook(t *testing.T, ch chan webhookDelivery) webhookDelivery {
	t.Helper()
	select {
	case d := <-ch:
		return d
	case <-time.After(3 * time.Second):
		t.Fatal("no webhook delivery within 3s")
		return webhookDelivery{}
	}
}

func assertNoWebhook(t *testing.T, ch chan webhookDelivery) {
	t.Helper()
	select {
	case d := <-ch:
		t.Fatalf("unexpected webhook delivery: %v", d.body)
	case <-time.After(300 * time.Millisecond):
	}
}

// TestBudgetWebhookFiresAlertAndExhausted proves the budget gate's two
// outbound events (issue #2684): a spend crossing the alert threshold fires
// budget_approaching while the request is still served, a refused request
// fires budget_exhausted, and the payload carries aggregates only — the key
// by its ID, spend and limit numbers, no raw key material.
func TestBudgetWebhookFiresAlertAndExhausted(t *testing.T) {
	webhook.ResetForTest()
	defer webhook.ResetForTest()
	srv, ch := webhookReceiver(t, 2)
	webhook.SetSource(func() *db.SettingsData {
		return &db.SettingsData{
			WebhookEnabled: true,
			WebhookUrl:     srv.URL,
			WebhookEvents:  db.WebhookEventsConfig{Quota: true},
		}
	})

	rl := NewRateLimiter(time.Minute)
	rl.SetBudgetReader(&stubBudget{spend: budget.Spend{Micros: 950_000, Tokens: 10}})
	handler := RequireRateLimit(rl, nil, nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	key := budgetKey(1_000_000, 0, budget.PeriodMonthly, 90, true)

	// 95% of a monthly 1.00 budget against a 90% alert: served, but alerting.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, budgetRequest(key))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (alerting serves)", rec.Code)
	}
	if got := rec.Header().Get("X-Budget-Status"); got != "approaching" {
		t.Fatalf("X-Budget-Status = %q, want approaching", got)
	}
	d := waitWebhook(t, ch)
	if d.body["event"] != "quota" || d.body["name"] != "budget_approaching" {
		t.Errorf("event/name = %v/%v, want quota/budget_approaching", d.body["event"], d.body["name"])
	}
	if d.body["apiKeyId"] != "budget" {
		t.Errorf("apiKeyId = %v, want the key's ID", d.body["apiKeyId"])
	}
	if d.body["limitMicros"] != float64(1_000_000) || d.body["spendMicros"] != float64(950_000) {
		t.Errorf("spend/limit micros = %v/%v, want 950000/1000000", d.body["spendMicros"], d.body["limitMicros"])
	}
	if _, ok := d.body["key"]; ok {
		t.Errorf("payload carries a key field: %v", d.body)
	}

	// Same scope+event again inside the dedupe window: no second POST.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, budgetRequest(key))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	assertNoWebhook(t, ch)

	// Spend past the hard ceiling: refused with 402, budget_exhausted fires
	// under its own event name.
	rl.SetBudgetReader(&stubBudget{spend: budget.Spend{Micros: 2_000_000, Tokens: 10}})
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, budgetRequest(key))
	if rec.Code != http.StatusPaymentRequired {
		t.Fatalf("status = %d, want 402", rec.Code)
	}
	d = waitWebhook(t, ch)
	if d.body["name"] != "budget_exhausted" {
		t.Errorf("name = %v, want budget_exhausted", d.body["name"])
	}
	assertNoWebhook(t, ch)
}

// TestBudgetWebhookOffByDefault proves the event costs nothing unless the
// operator switched the quota flag on: an armed budget crossing fires no POST.
func TestBudgetWebhookOffByDefault(t *testing.T) {
	webhook.ResetForTest()
	defer webhook.ResetForTest()
	srv, ch := webhookReceiver(t, 1)
	webhook.SetSource(func() *db.SettingsData {
		return &db.SettingsData{WebhookEnabled: true, WebhookUrl: srv.URL}
	})

	rl := NewRateLimiter(time.Minute)
	rl.SetBudgetReader(&stubBudget{spend: budget.Spend{Micros: 950_000, Tokens: 10}})
	handler := RequireRateLimit(rl, nil, nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, budgetRequest(budgetKey(1_000_000, 0, budget.PeriodMonthly, 90, true)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	assertNoWebhook(t, ch)
}
