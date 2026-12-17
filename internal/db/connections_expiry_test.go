package db

import (
	"context"
	"os"
	"testing"
	"time"
)

// addDaysUTC is an RFC3339 timestamp days from now, the shape
// UpdateConnectionExpiry stores and ConnectionExpiryStatus parses.
func addDaysUTC(days int) string {
	return time.Now().UTC().Add(time.Duration(days) * 24 * time.Hour).Format(time.RFC3339)
}

// TestConnectionExpiryStatusDerivation pins the status derivation against the
// OmniRoute contract (issue #2679): null or unparseable is unknown and never
// faked into a date, expiry at or before now is expired, anything within
// alertDays (default 7) is expiring_soon, and the rest is active.
func TestConnectionExpiryStatusDerivation(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	days := func(n int) *int { return &n }
	str := func(s string) *string { return &s }
	cases := []struct {
		name      string
		expiresAt *string
		alertDays *int
		want      string
	}{
		{"nil expiresAt is unknown", nil, nil, ExpiryStatusUnknown},
		{"empty expiresAt is unknown", str(""), nil, ExpiryStatusUnknown},
		{"unparseable expiresAt is unknown, never a fake date", str("next tuesday"), nil, ExpiryStatusUnknown},
		{"expiry in the past is expired", str("2026-12-16T00:00:00Z"), nil, ExpiryStatusExpired},
		{"expiry exactly now is expired", str("2026-12-17T12:00:00Z"), nil, ExpiryStatusExpired},
		{"3 days out with the default alert window is expiring_soon", str("2026-12-20T12:00:00Z"), nil, ExpiryStatusExpiringSoon},
		{"exactly alertDays out is expiring_soon", str("2026-12-24T12:00:00Z"), days(7), ExpiryStatusExpiringSoon},
		{"one second past the window is active", str("2026-12-24T12:00:01Z"), days(7), ExpiryStatusActive},
		{"wide window flags a far expiry", str("2027-06-01T00:00:00Z"), days(365), ExpiryStatusExpiringSoon},
		{"0 alertDays never flags a future expiry", str("2026-12-17T13:00:00Z"), days(0), ExpiryStatusActive},
		{"default is 7 days when alertDays is nil", str("2026-12-23T11:59:59Z"), nil, ExpiryStatusExpiringSoon},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ConnectionExpiryStatus(tc.expiresAt, tc.alertDays, now); got != tc.want {
				t.Fatalf("ConnectionExpiryStatus = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestConnectionExpiryTypeContract pins the expiryType vocabulary so a typo
// cannot ride into the database through the dashboard.
func TestConnectionExpiryTypeContract(t *testing.T) {
	for _, valid := range []string{ExpiryTypeOAuthToken, ExpiryTypeSubscription, ExpiryTypeAPICredits, ExpiryTypeFreeTierReset} {
		if !IsValidConnectionExpiryType(valid) {
			t.Errorf("IsValidConnectionExpiryType(%q) = false, want true", valid)
		}
	}
	for _, invalid := range []string{"", "oauth", "token", "OAUTH_TOKEN", "subscription "} {
		if IsValidConnectionExpiryType(invalid) {
			t.Errorf("IsValidConnectionExpiryType(%q) = true, want false", invalid)
		}
	}
}

// TestConnectionExpiryUpdateAndList pins the repo round-trip: the registry
// fields are written to their own columns, read back by
// ListConnectionExpirations and GetProviderConnectionByID, an omitted field
// leaves the stored one alone, an empty string clears it, and a status
// transition stamps lastChecked.
func TestConnectionExpiryUpdateAndList(t *testing.T) {
	repo := openEphemeralSchemaDB(t)
	ctx := context.Background()
	if err := repo.CreateProviderConnection(ctx, "c-exp", "claude", "oauth", "Claude Pro", "k"); err != nil {
		t.Fatalf("create connection: %v", err)
	}

	future := addDaysUTC(40)
	alert := 30
	note := "team seat, renews every December"
	expiryType := ExpiryTypeSubscription
	if err := repo.UpdateConnectionExpiry(ctx, "c-exp", ConnectionExpiryUpdate{
		ExpiryType: &expiryType,
		ExpiresAt:  &future,
		AlertDays:  &alert,
		Note:       &note,
		StampCheck: true,
	}); err != nil {
		t.Fatalf("update expiry: %v", err)
	}

	rows, err := repo.ListConnectionExpirations(ctx)
	if err != nil {
		t.Fatalf("list expirations: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("ListConnectionExpirations = %d rows, want 1", len(rows))
	}
	row := rows[0]
	if row.ID != "c-exp" || row.Provider != "claude" {
		t.Fatalf("row identity = (%q, %q), want (c-exp, claude)", row.ID, row.Provider)
	}
	if row.Name == nil || *row.Name != "Claude Pro" {
		t.Fatalf("row name = %v, want Claude Pro", row.Name)
	}
	if row.ExpiryType != ExpiryTypeSubscription {
		t.Fatalf("row expiryType = %q, want %q", row.ExpiryType, ExpiryTypeSubscription)
	}
	if row.ExpiresAt == nil || *row.ExpiresAt != future {
		t.Fatalf("row expiresAt = %v, want %q", row.ExpiresAt, future)
	}
	if row.AlertDays == nil || *row.AlertDays != 30 {
		t.Fatalf("row alertDays = %v, want 30", row.AlertDays)
	}
	if row.Note == nil || *row.Note != note {
		t.Fatalf("row note = %v, want %q", row.Note, note)
	}
	if row.LastChecked == nil || *row.LastChecked == "" {
		t.Fatalf("row lastChecked not stamped by the write that changed expiry state")
	}
	if got := ConnectionExpiryStatus(row.ExpiresAt, row.AlertDays, time.Now().UTC()); got != ExpiryStatusActive {
		t.Fatalf("status for a %s expiry at alertDays 30 = %q, want active", future, got)
	}

	// A fresh connection without any registry data is unknown, never a fake date.
	if err := repo.CreateProviderConnection(ctx, "c-plain", "codex", "apikey", "Codex", "k2"); err != nil {
		t.Fatalf("create plain connection: %v", err)
	}
	rows, err = repo.ListConnectionExpirations(ctx)
	if err != nil {
		t.Fatalf("list expirations: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("ListConnectionExpirations = %d rows, want 2", len(rows))
	}
	plain := rows[len(rows)-1]
	if plain.ID != "c-plain" {
		t.Fatalf("second row id = %q, want c-plain", plain.ID)
	}
	if plain.ExpiresAt != nil || plain.ExpiryType != "" || plain.LastChecked != nil {
		t.Fatalf("untouched row carries registry state: %+v", plain)
	}
	if plain.AlertDays != nil && *plain.AlertDays != DefaultConnectionAlertDays {
		t.Fatalf("untouched row alertDays = %v, want the column default 7", plain.AlertDays)
	}

	// An omitted field is untouched; an empty string is a deliberate clear.
	keep := addDaysUTC(50)
	if err := repo.UpdateConnectionExpiry(ctx, "c-exp", ConnectionExpiryUpdate{ExpiresAt: &keep}); err != nil {
		t.Fatalf("update expiresAt only: %v", err)
	}
	conn, err := repo.GetProviderConnectionByID("c-exp")
	if err != nil || conn == nil {
		t.Fatalf("get connection: %v", err)
	}
	if conn.ExpiryType != ExpiryTypeSubscription {
		t.Fatalf("omitted expiryType must not clear the stored one, got %q", conn.ExpiryType)
	}
	if conn.Note == nil || *conn.Note != note {
		t.Fatalf("omitted note must not clear the stored one, got %v", conn.Note)
	}
	cleared := ""
	if err := repo.UpdateConnectionExpiry(ctx, "c-exp", ConnectionExpiryUpdate{Note: &cleared}); err != nil {
		t.Fatalf("clear note: %v", err)
	}
	conn, err = repo.GetProviderConnectionByID("c-exp")
	if err != nil || conn == nil {
		t.Fatalf("get connection after clear: %v", err)
	}
	if conn.Note != nil && *conn.Note != "" {
		t.Fatalf("empty note must clear the stored one, got %q", *conn.Note)
	}

	// Unknown id writes nothing.
	if err := repo.UpdateConnectionExpiry(ctx, "no-such", ConnectionExpiryUpdate{StampCheck: true}); err == nil {
		t.Fatalf("update on a missing connection must error")
	}
}

// TestConnectionExpiryRunsOnBothEngines is the dual-engine differential: the
// same registry write and read lands the same row on SQLite and PostgreSQL.
// The PostgreSQL leg skips without TEST_PG_DSN; the pg-smoke workflow names
// this test in its -run list so the leg runs in CI.
func TestConnectionExpiryRunsOnBothEngines(t *testing.T) {
	ctx := context.Background()
	exercise := func(t *testing.T, repo *Repo, id string, cleanup func()) {
		t.Helper()
		if cleanup != nil {
			t.Cleanup(cleanup)
		}
		if err := repo.CreateProviderConnection(ctx, id, "claude", "oauth", "Claude Pro", "k"); err != nil {
			t.Fatalf("create connection: %v", err)
		}
		expiryType := ExpiryTypeOAuthToken
		expiresAt := addDaysUTC(3)
		note := "refresh failed once, watch it"
		if err := repo.UpdateConnectionExpiry(ctx, id, ConnectionExpiryUpdate{
			ExpiryType: &expiryType,
			ExpiresAt:  &expiresAt,
			Note:       &note,
			StampCheck: true,
		}); err != nil {
			t.Fatalf("update expiry: %v", err)
		}
		rows, err := repo.ListConnectionExpirations(ctx)
		if err != nil {
			t.Fatalf("list expirations: %v", err)
		}
		var row *ConnectionExpiryRow
		for i := range rows {
			if rows[i].ID == id {
				row = &rows[i]
			}
		}
		if row == nil {
			t.Fatalf("row for %s missing from the list", id)
		}
		if row.ExpiryType != expiryType || row.ExpiresAt == nil || *row.ExpiresAt != expiresAt {
			t.Fatalf("row = %+v, want expiryType %q expiresAt %q", row, expiryType, expiresAt)
		}
		if row.Note == nil || *row.Note != note {
			t.Fatalf("row note = %v, want %q", row.Note, note)
		}
		if row.LastChecked == nil || *row.LastChecked == "" {
			t.Fatalf("row lastChecked not stamped")
		}
		if row.AlertDays == nil || *row.AlertDays != DefaultConnectionAlertDays {
			t.Fatalf("row alertDays = %v, want the column default 7", row.AlertDays)
		}
		if got := ConnectionExpiryStatus(row.ExpiresAt, row.AlertDays, time.Now().UTC()); got != ExpiryStatusExpiringSoon {
			t.Fatalf("status = %q, want expiring_soon", got)
		}
	}

	t.Run("sqlite", func(t *testing.T) {
		exercise(t, openEphemeralSchemaDB(t), "c-expiry-sqlite", nil)
	})

	pgDSN := os.Getenv("TEST_PG_DSN")
	if pgDSN == "" {
		t.Skip("TEST_PG_DSN not set; skipping PG differential")
	}
	t.Run("postgres", func(t *testing.T) {
		conn, err := OpenDatabase(pgDSN)
		if err != nil {
			t.Fatalf("open pg: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		if err := EnsureCoreSchema(conn); err != nil {
			t.Fatalf("pg schema: %v", err)
		}
		repo := NewRepo(conn)
		id := time.Now().UTC().Format("c-expiry-20060102-150405.000000000")
		cleanup := func() {
			_, _ = conn.ExecContext(ctx, `DELETE FROM providerConnections WHERE id = ?`, id)
		}
		exercise(t, repo, id, cleanup)
	})
}
