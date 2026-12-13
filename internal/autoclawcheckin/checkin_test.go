package autoclawcheckin

import (
	"path/filepath"
	"testing"
	"time"

	"9router/proxy/internal/models"
)

func TestLedger_RecordAndResults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "checkin.json")
	l, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := l.Results(); len(got) != 0 {
		t.Fatalf("fresh ledger has %d results", len(got))
	}
	now := time.Now()
	if err := l.Record(Result{AccountID: "c1", Provider: "autoclaw", Account: "a", Outcome: OutcomeClaimed, Credit: 200, CheckedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := l.Record(Result{AccountID: "c2", Provider: "autoclaw", Account: "b", Outcome: OutcomeDone, CheckedAt: now}); err != nil {
		t.Fatal(err)
	}
	l2, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := l2.Results(); len(got) != 2 {
		t.Fatalf("got %d results, want 2", len(got))
	}
	if err := l2.Record(Result{AccountID: "c1", Provider: "autoclaw", Account: "a", Outcome: OutcomeDone, CheckedAt: now}); err != nil {
		t.Fatal(err)
	}
	if len(l2.Results()) != 2 {
		t.Fatalf("update duplicated the entry: %d", len(l2.Results()))
	}
}

func TestAccountFromConnection(t *testing.T) {
	name, email := "acct", "a@b.c"
	conn := &models.ProviderConnection{
		ID: "c1", Name: &name, Email: &email, AuthType: "oauth",
		Data: `{"accessToken":"at","apiKey":"rt|dev-1|appkey-1","providerSpecificData":{"deviceId":"dev-9"}}`,
	}
	a := AccountFromConnection("autoclaw", conn)
	if a.Token != "at" || a.DeviceID != "dev-9" || a.AppKey != "appkey-1" || a.Name != "acct" {
		t.Fatalf("got %+v", a)
	}
	// Without providerSpecificData the credential carries the device id.
	noPSD := &models.ProviderConnection{ID: "c2", AuthType: "oauth", Data: `{"accessToken":"at","apiKey":"rt|dev-2|key-2"}`}
	a2 := AccountFromConnection("autoclaw", noPSD)
	if a2.DeviceID != "dev-2" || a2.AppKey != "key-2" {
		t.Fatalf("credential fallback: got %+v", a2)
	}
	// No stored token yields an empty Token.
	lease := &models.ProviderConnection{ID: "c3", AuthType: "oauth", Data: `{}`}
	if AccountFromConnection("autoclaw", lease).Token != "" {
		t.Error("lease should have no token")
	}
	// Email is the fallback name.
	noName := &models.ProviderConnection{ID: "c4", Email: &email, AuthType: "oauth", Data: `{"accessToken":"t"}`}
	if AccountFromConnection("autoclaw", noName).Name != "a@b.c" {
		t.Error("email should be the fallback name")
	}
}
