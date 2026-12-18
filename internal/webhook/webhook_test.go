package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/db"
)

// delivered captures one POST the receiver saw, so tests can assert on the
// body and the signature header without sleeps: the channel waits out the
// fire-and-forget goroutine.
type delivered struct {
	body      []byte
	signature string
}

func receiver(t *testing.T, count int) (*httptest.Server, chan delivered) {
	t.Helper()
	ch := make(chan delivered, count+4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		ch <- delivered{body: body, signature: r.Header.Get(SignatureHeader)}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv, ch
}

func waitOne(t *testing.T, ch chan delivered) delivered {
	t.Helper()
	select {
	case d := <-ch:
		return d
	case <-time.After(3 * time.Second):
		t.Fatal("no webhook delivery within 3s")
		return delivered{}
	}
}

func assertNone(t *testing.T, ch chan delivered) {
	t.Helper()
	select {
	case d := <-ch:
		t.Fatalf("unexpected delivery: %s", d.body)
	case <-time.After(300 * time.Millisecond):
	}
}

func sourceFor(s *db.SettingsData) func() *db.SettingsData {
	return func() *db.SettingsData { return s }
}

func maskOff() *bool {
	b := false
	return &b
}

// TestNotifySignsAndDelivers pins the wire contract: JSON body, HMAC-SHA256
// signature over the exact body bytes in X-Webhook-Signature.
func TestNotifySignsAndDelivers(t *testing.T) {
	ResetForTest()
	defer ResetForTest()
	srv, ch := receiver(t, 1)
	SetSource(sourceFor(&db.SettingsData{
		WebhookEnabled: true,
		WebhookUrl:     srv.URL,
		WebhookSecret:  "s3cret",
		WebhookEvents:  db.WebhookEventsConfig{Usage: true},
	}))
	Notify("usage", map[string]any{"event": "usage", "model": "m"})
	d := waitOne(t, ch)
	var payload map[string]any
	if err := json.Unmarshal(d.body, &payload); err != nil {
		t.Fatalf("body is not JSON: %v (%s)", err, d.body)
	}
	mac := hmac.New(sha256.New, []byte("s3cret"))
	mac.Write(d.body)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if d.signature != want {
		t.Errorf("signature = %q, want %q", d.signature, want)
	}
}

// TestNotifySkipsWhenDisabled proves the off-by-default contract: no URL, no
// enabled switch or no event flag, no POST.
func TestNotifySkipsWhenDisabled(t *testing.T) {
	ResetForTest()
	defer ResetForTest()
	srv, ch := receiver(t, 1)
	cases := map[string]*db.SettingsData{
		"not enabled": {WebhookUrl: srv.URL, WebhookEvents: db.WebhookEventsConfig{Usage: true}},
		"no url":      {WebhookEnabled: true, WebhookEvents: db.WebhookEventsConfig{Usage: true}},
		"flag off":    {WebhookEnabled: true, WebhookUrl: srv.URL},
	}
	for name, s := range cases {
		t.Run(name, func(t *testing.T) {
			SetSource(sourceFor(s))
			Notify("usage", map[string]any{"event": "usage"})
			assertNone(t, ch)
		})
	}
}

// TestNotifyMasksCredentialFieldsByDefault pins masking ON by default: a
// key-like field is delivered as "[masked]", the never-sensitive fields pass.
func TestNotifyMasksCredentialFieldsByDefault(t *testing.T) {
	ResetForTest()
	defer ResetForTest()
	srv, ch := receiver(t, 1)
	SetSource(sourceFor(&db.SettingsData{
		WebhookEnabled: true,
		WebhookUrl:     srv.URL,
		WebhookEvents:  db.WebhookEventsConfig{Usage: true},
	}))
	Notify("usage", map[string]any{
		"event":  "usage",
		"apiKey": "sk-live-credential",
		"model":  "m",
	})
	d := waitOne(t, ch)
	var payload map[string]any
	if err := json.Unmarshal(d.body, &payload); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	if got := payload["apiKey"]; got != "[masked]" {
		t.Errorf("apiKey = %v, want [masked]", got)
	}
	if got := payload["model"]; got != "m" {
		t.Errorf("model = %v, want m", got)
	}
	if strings.Contains(string(d.body), "sk-live-credential") {
		t.Errorf("raw credential leaked in body: %s", d.body)
	}
}

// TestNotifyMaskOffKeepsCallerForm proves the operator opt-out: with
// maskCredentials off the value passes as the caller built it (the caller is
// contract-bound to pass only the masked caller form, never a raw key).
func TestNotifyMaskOffKeepsCallerForm(t *testing.T) {
	ResetForTest()
	defer ResetForTest()
	srv, ch := receiver(t, 1)
	SetSource(sourceFor(&db.SettingsData{
		WebhookEnabled: true,
		WebhookUrl:     srv.URL,
		WebhookEvents:  db.WebhookEventsConfig{Usage: true, MaskCredentials: maskOff()},
	}))
	Notify("usage", map[string]any{"event": "usage", "apiKey": "sk-***abcd"})
	d := waitOne(t, ch)
	var payload map[string]any
	if err := json.Unmarshal(d.body, &payload); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	if got := payload["apiKey"]; got != "sk-***abcd" {
		t.Errorf("apiKey = %v, want the caller-supplied masked form", got)
	}
}

// TestQuotaDedupeOneDeliveryPerScopeAndEvent pins the budget-alert dedupe
// window: one delivery per apiKeyId+event inside the window, a different
// scope or event name delivers again.
func TestQuotaDedupeOneDeliveryPerScopeAndEvent(t *testing.T) {
	ResetForTest()
	defer ResetForTest()
	srv, ch := receiver(t, 2)
	SetSource(sourceFor(&db.SettingsData{
		WebhookEnabled: true,
		WebhookUrl:     srv.URL,
		WebhookEvents:  db.WebhookEventsConfig{Quota: true},
	}))
	first := map[string]any{"event": "quota", "name": "budget_exhausted", "apiKeyId": "k1"}
	Notify("quota", first)
	waitOne(t, ch)
	Notify("quota", first) // same scope+event inside the window: suppressed
	Notify("quota", map[string]any{"event": "quota", "name": "budget_exhausted", "apiKeyId": "k2"})
	Notify("quota", map[string]any{"event": "quota", "name": "budget_approaching", "apiKeyId": "k1"})
	d2 := waitOne(t, ch)
	d3 := waitOne(t, ch)
	bodies := map[string]bool{}
	for _, d := range []delivered{d2, d3} {
		var payload map[string]any
		if err := json.Unmarshal(d.body, &payload); err != nil {
			t.Fatalf("body is not JSON: %v", err)
		}
		bodies[payload["apiKeyId"].(string)+"|"+payload["name"].(string)] = true
	}
	if len(bodies) != 2 {
		t.Errorf("dedupe window delivered %v, want exactly k2|budget_exhausted and k1|budget_approaching", bodies)
	}
	assertNone(t, ch)
}

// TestUnknownEventNotDelivered pins the closed event set: exactly usage,
// quota and error fire; anything else is dropped.
func TestUnknownEventNotDelivered(t *testing.T) {
	ResetForTest()
	defer ResetForTest()
	srv, ch := receiver(t, 1)
	SetSource(sourceFor(&db.SettingsData{
		WebhookEnabled: true,
		WebhookUrl:     srv.URL,
		WebhookEvents:  db.WebhookEventsConfig{Usage: true},
	}))
	Notify("nonsense", map[string]any{"event": "nonsense"})
	assertNone(t, ch)
	Notify("usage", map[string]any{"event": "usage"})
	waitOne(t, ch)
}

// TestConfigCachedAcrossEvents pins the 30 s config cache: a burst of events
// reads the settings row once, so a hot request path pays no DB read per row.
func TestConfigCachedAcrossEvents(t *testing.T) {
	ResetForTest()
	defer ResetForTest()
	srv, ch := receiver(t, 3)
	reads := 0
	SetSource(func() *db.SettingsData {
		reads++
		return &db.SettingsData{
			WebhookEnabled: true,
			WebhookUrl:     srv.URL,
			WebhookEvents:  db.WebhookEventsConfig{Usage: true},
		}
	})
	for i := 0; i < 3; i++ {
		Notify("usage", map[string]any{"event": "usage", "n": i})
		waitOne(t, ch)
	}
	if reads != 1 {
		t.Errorf("settings read %d times for 3 events, want 1 (config cache)", reads)
	}
}

// TestNoSourceConfiguredIsNoop proves the emitter is silent before the
// server wires a source (and in tests that never configured one).
func TestNoSourceConfiguredIsNoop(t *testing.T) {
	ResetForTest()
	defer ResetForTest()
	Notify("usage", map[string]any{"event": "usage"})
}
