package db

import (
	"testing"
)

// The reservation toggle (issue #2720) is a plain settings bool. The settings
// row is parsed through the per-section applies, so a field on SettingsData
// without an apply case reads back as its default even though the raw write
// stored it — this round-trip is what pins the parse case.

func TestBudgetReservationDisabledRoundTrips(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	if _, err := database.Exec(`CREATE TABLE IF NOT EXISTS settings (
		id INTEGER PRIMARY KEY,
		data TEXT NOT NULL
	);`); err != nil {
		t.Fatalf("failed to create settings table: %v", err)
	}

	repo := NewRepo(database)
	first, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings failed: %v", err)
	}
	if first.BudgetReservationDisabled {
		t.Fatal("budget reservation must default on")
	}

	if err := repo.UpdateSettingsRaw(map[string]any{"budgetReservationDisabled": true}); err != nil {
		t.Fatalf("UpdateSettingsRaw: %v", err)
	}
	second, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings after write: %v", err)
	}
	if !second.BudgetReservationDisabled {
		t.Fatal("budgetReservationDisabled = false after seeding true — the parse case is missing")
	}

	// And back off again: the toggle is read fresh per request, so an
	// operator re-enabling takes effect without a restart.
	if err := repo.UpdateSettingsRaw(map[string]any{"budgetReservationDisabled": false}); err != nil {
		t.Fatalf("UpdateSettingsRaw off: %v", err)
	}
	third, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings after write off: %v", err)
	}
	if third.BudgetReservationDisabled {
		t.Fatal("budgetReservationDisabled = true after seeding false")
	}
}
