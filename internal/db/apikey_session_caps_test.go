package db

import "testing"

// The per-session cap columns (#2721): additive apiKeys columns read through
// the same scan the F-2 budget columns ride, with 0 meaning off so every key
// written before the feature behaves as before.

// TestSessionCapsRoundTrip proves the three columns survive the write/read
// pair through the full additive key read and the listing path, and that a
// fresh key reads all-off.
func TestSessionCapsRoundTrip(t *testing.T) {
	r := openEphemeralSchemaDB(t)
	if err := r.CreateApiKey("sc", "sk-sess...-001", "session caps key", "m"); err != nil {
		t.Fatalf("CreateApiKey: %v", err)
	}
	got, err := r.GetApiKeyByID("sc")
	if err != nil || got == nil {
		t.Fatalf("GetApiKeyByID: %v", err)
	}
	if got.MaxBudgetPerSession != 0 || got.MaxIterations != 0 || got.RequireSessionID {
		t.Errorf("fresh key caps = %d/%d/%v, want all off",
			got.MaxBudgetPerSession, got.MaxIterations, got.RequireSessionID)
	}
	if err := r.SetApiKeySessionCaps("sc", 2_500_000, 200, true); err != nil {
		t.Fatalf("SetApiKeySessionCaps: %v", err)
	}
	got, err = r.GetApiKeyByID("sc")
	if err != nil || got == nil {
		t.Fatalf("GetApiKeyByID after set: %v", err)
	}
	if got.MaxBudgetPerSession != 2_500_000 || got.MaxIterations != 200 || !got.RequireSessionID {
		t.Errorf("caps = %d/%d/%v, want 2500000/200/true",
			got.MaxBudgetPerSession, got.MaxIterations, got.RequireSessionID)
	}
	// The listing path uses the same reader and must agree.
	keys, err := r.GetApiKeys()
	if err != nil {
		t.Fatalf("GetApiKeys: %v", err)
	}
	var listed *int
	for i := range keys {
		if keys[i].ID == "sc" {
			listed = &keys[i].MaxIterations
		}
	}
	if listed == nil || *listed != 200 {
		t.Errorf("listing MaxIterations = %v, want 200", listed)
	}
	// Clearing writes 0/false back off.
	if err := r.SetApiKeySessionCaps("sc", 0, 0, false); err != nil {
		t.Fatalf("clear SetApiKeySessionCaps: %v", err)
	}
	if got, _ = r.GetApiKeyByID("sc"); got.MaxBudgetPerSession != 0 || got.MaxIterations != 0 || got.RequireSessionID {
		t.Errorf("cleared caps = %d/%d/%v, want all off", got.MaxBudgetPerSession, got.MaxIterations, got.RequireSessionID)
	}
}
