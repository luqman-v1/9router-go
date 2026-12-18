package db

import "testing"

// The stream-recovery switches (issue #2713) ride the settings blob: a row
// seeded through UpdateSettingsRaw must read back through GetSettings, and a
// row that never named them must keep both off.
func TestGetSettings_StreamRecoveryRoundTrip(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(database)

	settings, err := repo.GetSettings()
	if err != nil || settings == nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if settings.StreamRecoveryEnabled || settings.StreamLengthContinuationEnabled {
		t.Fatalf("defaults must be off, got (%v, %v)", settings.StreamRecoveryEnabled, settings.StreamLengthContinuationEnabled)
	}

	if err := repo.UpdateSettingsRaw(map[string]any{
		"streamRecoveryEnabled":           true,
		"streamLengthContinuationEnabled": true,
	}); err != nil {
		t.Fatalf("UpdateSettingsRaw: %v", err)
	}
	settings, err = repo.GetSettings()
	if err != nil || settings == nil {
		t.Fatalf("GetSettings after update: %v", err)
	}
	if !settings.StreamRecoveryEnabled || !settings.StreamLengthContinuationEnabled {
		t.Fatalf("seeded switches lost, got (%v, %v)", settings.StreamRecoveryEnabled, settings.StreamLengthContinuationEnabled)
	}

	// A later write that omits the keys must not wipe them (merge semantics).
	if err := repo.UpdateSettingsRaw(map[string]any{"webhookEnabled": true}); err != nil {
		t.Fatalf("UpdateSettingsRaw merge: %v", err)
	}
	settings, err = repo.GetSettings()
	if err != nil || settings == nil {
		t.Fatalf("GetSettings after merge: %v", err)
	}
	if !settings.StreamRecoveryEnabled || !settings.StreamLengthContinuationEnabled {
		t.Fatalf("unrelated settings write wiped the switches, got (%v, %v)", settings.StreamRecoveryEnabled, settings.StreamLengthContinuationEnabled)
	}
}
