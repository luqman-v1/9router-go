package db

import (
	"context"
	"maps"
	"path/filepath"
	"testing"
	"time"
)

// TestListGuardrailPoliciesForScope pins the dashboard listing contract: a
// scope read without a subject returns subject-scoped rows too, while the
// resolver's exact match keeps returning only the scope-wide policy.
func TestListGuardrailPoliciesForScope(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.sqlite")
	database, err := OpenDatabase(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer database.Close()
	if err := EnsureCoreSchema(database); err != nil {
		t.Fatalf("core schema: %v", err)
	}
	repo := NewRepo(database)
	for _, policy := range []*GuardrailPolicy{
		{ID: "p-global", Scope: "global", ScopeID: "", Name: "global", Enabled: true, Config: `{"detectors":["pii"]}`},
		{ID: "p-model", Scope: "model", ScopeID: "gpt-4o-mini", Name: "model", Enabled: true, Config: `{"detectors":["injection"]}`},
		{ID: "p-provider", Scope: "provider", ScopeID: "openai", Name: "provider", Enabled: true, Config: `{"detectors":["pii"]}`},
	} {
		if err := repo.CreateGuardrailPolicy(policy); err != nil {
			t.Fatalf("create %s: %v", policy.ID, err)
		}
	}

	all, err := repo.ListGuardrailPoliciesForScope(context.Background(), "model")
	if err != nil {
		t.Fatalf("list for scope: %v", err)
	}
	if len(all) != 1 || all[0].ID != "p-model" {
		t.Fatalf("scope listing = %v, want only p-model", ids(all))
	}

	// The resolver's exact read must not start returning subject rows.
	exact, err := repo.ListGuardrailPolicies("model", "gpt-4o-mini")
	if err != nil {
		t.Fatalf("exact list: %v", err)
	}
	if len(exact) != 1 || exact[0].ID != "p-model" {
		t.Fatalf("exact listing = %v, want only p-model", ids(exact))
	}
	wide, err := repo.ListGuardrailPolicies("model", "")
	if err != nil {
		t.Fatalf("scope-wide list: %v", err)
	}
	if len(wide) != 0 {
		t.Fatalf("scope-wide listing = %v, want none", ids(wide))
	}
}

func ids(policies []*GuardrailPolicy) []string {
	out := make([]string, 0, len(policies))
	for _, p := range policies {
		out = append(out, p.ID)
	}
	return out
}

// TestGetGuardrailStats pins the trigger-statistics aggregation (#2658):
// totals per detector over the last `days` calendar days (UTC-midnight
// window), rows older than the 90-day retention never read, and days
// clamped to 1-90.
func TestGetGuardrailStats(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.sqlite")
	database, err := OpenDatabase(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer database.Close()
	if err := EnsureCoreSchema(database); err != nil {
		t.Fatalf("core schema: %v", err)
	}
	repo := NewRepo(database)

	insert := func(id, detector string, ageDays int) {
		t.Helper()
		created := time.Now().UTC().AddDate(0, 0, -ageDays).Format(time.RFC3339)
		if _, err := database.Exec(
			`INSERT INTO guardrail_logs
			 (id, tenant_id, request_id, api_key_id, provider, model, chain_id,
			  detector, direction, action, severity, reason, findings, created_at)
			 VALUES (?, 'default', '', '', '', '', '', ?, 'inbound', 'log_only', '', '', '[]', ?)`,
			id, detector, created,
		); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}
	insert("log-inj-1", "injection", 0)
	insert("log-inj-2", "injection", 1)
	insert("log-inj-3", "injection", 2)
	insert("log-pii-1", "pii", 0)
	// Past the 90-day retention: never counted, whatever the window.
	insert("log-stale", "secrets", 100)

	stats, err := repo.GetGuardrailStats(context.Background(), 14)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if stats.Days != 14 {
		t.Fatalf("days = %d, want 14", stats.Days)
	}
	want := map[string]int{"injection": 3, "pii": 1}
	if !maps.Equal(stats.Totals, want) {
		t.Fatalf("totals = %v, want %v", stats.Totals, want)
	}

	// The retention cap holds at the widest window too.
	stats, err = repo.GetGuardrailStats(context.Background(), 90)
	if err != nil {
		t.Fatalf("stats 90: %v", err)
	}
	if _, ok := stats.Totals["secrets"]; ok {
		t.Fatalf("100-day-old row counted despite the 90-day retention: %v", stats.Totals)
	}

	// days is clamped to 1-90 and the clamped value is what comes back.
	for _, tc := range []struct{ in, want int }{{0, 1}, {-5, 1}, {1000, 90}} {
		stats, err = repo.GetGuardrailStats(context.Background(), tc.in)
		if err != nil {
			t.Fatalf("stats %d: %v", tc.in, err)
		}
		if stats.Days != tc.want {
			t.Fatalf("days = %d, want %d (input %d)", stats.Days, tc.want, tc.in)
		}
	}

	// Read-only: the read writes nothing, so the row set is unchanged.
	var n int
	if err := database.QueryRow(`SELECT COUNT(*) FROM guardrail_logs`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 5 {
		t.Fatalf("guardrail_logs has %d rows after the stats reads, want 5 (read-only)", n)
	}
}
