package db

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/budget"
	"9router/proxy/internal/handlerutil"
)

// setupTeamsDB opens a throwaway database with the full runtime schema —
// teams reads and writes exercise real tables and indexes, the same honesty
// rule the budget ledger tests follow.
func setupTeamsDB(t *testing.T) *Repo {
	t.Helper()
	database, err := OpenDatabase(filepath.Join(t.TempDir(), "teams.sqlite"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := EnsureCoreSchema(database); err != nil {
		t.Fatalf("ensure core schema: %v", err)
	}
	return NewRepo(database)
}

// seedTeamKey inserts an api key row directly, in the shape CreateApiKey
// produces (id, key, name, isActive, createdAt).
func seedTeamKey(t *testing.T, r *Repo, id, key, name string) {
	t.Helper()
	_, err := r.db.Exec(
		`INSERT INTO apiKeys (id, key, name, isActive, createdAt) VALUES (?, ?, ?, 1, ?)`,
		id, key, name, time.Now().UTC().Format(time.RFC3339),
	)
	if err != nil {
		t.Fatalf("seed key %s: %v", id, err)
	}
}

// seedTeamLedgerRow inserts one usageHistory row attributed to a key's raw or
// masked spelling at a fixed timestamp (RFC3339 seconds, the ledger's shape).
func seedTeamLedgerRow(t *testing.T, r *Repo, ts, apiKey, clientKey string, cost float64, prompt, completion int64) {
	t.Helper()
	_, err := r.db.Exec(
		`INSERT INTO usageHistory (timestamp, apiKey, clientKey, promptTokens, completionTokens, cost, status)
		 VALUES (?, ?, ?, ?, ?, ?, 'success')`,
		ts, apiKey, clientKey, prompt, completion, cost,
	)
	if err != nil {
		t.Fatalf("seed ledger row: %v", err)
	}
}

func newTeam(name string, amount *float64, duration *string) *Team {
	return &Team{Name: name, MaxBudgetUsd: amount, BudgetDuration: duration}
}

func usdPtr(v float64) *float64 { return &v }
func strPtr(v string) *string   { return &v }

// mustCreateTeam creates a team and returns the row CreateTeam stamped.
func mustCreateTeam(t *testing.T, r *Repo, team *Team) *Team {
	t.Helper()
	if err := r.CreateTeam(team); err != nil {
		t.Fatalf("create team %s: %v", team.Name, err)
	}
	return team
}

func TestTeamCreateAndGetDefaults(t *testing.T) {
	r := setupTeamsDB(t)
	team := mustCreateTeam(t, r, newTeam("eng", nil, nil))
	if got, err := r.GetTeam("no-such-id"); err != nil || got != nil {
		t.Fatalf("unknown id must read nil: %v %v", got, err)
	}
	if team.Status != TeamStatusActive || team.Description != "" {
		t.Fatalf("defaults: status=%q description=%q", team.Status, team.Description)
	}
	if team.MaxBudgetUsd != nil || team.BudgetDuration != nil || team.BudgetResetAt != nil || team.ArchivedAt != nil {
		t.Fatalf("unset budget must read nil: %+v", team)
	}
	if team.ID == "" || team.CreatedAt == "" || team.CreatedAt != team.UpdatedAt {
		t.Fatalf("stamps: %+v", team)
	}
	if !strings.HasSuffix(team.CreatedAt, "Z") || !strings.Contains(team.CreatedAt, ".") {
		t.Fatalf("timestamps must be millisecond ISO: %q", team.CreatedAt)
	}
	got, err := r.GetTeam(team.ID)
	if err != nil || got == nil || got.ID != team.ID || got.Name != "eng" {
		t.Fatalf("get round-trip: %+v %v", got, err)
	}
}

func TestTeamCreateValidation(t *testing.T) {
	r := setupTeamsDB(t)
	cases := []struct {
		name    string
		team    *Team
		wantErr error
	}{
		{"empty name", newTeam("   ", nil, nil), ErrInvalidTeam},
		{"long name", newTeam(strings.Repeat("x", 201), nil, nil), ErrInvalidTeam},
		{"amount without duration", newTeam("a", usdPtr(5), nil), ErrInvalidTeam},
		{"duration without amount", newTeam("b", nil, strPtr("1d")), ErrInvalidTeam},
		{"negative amount", newTeam("c", usdPtr(-1), strPtr("1d")), ErrInvalidTeam},
		{"zero amount", newTeam("d", usdPtr(0), strPtr("1d")), ErrInvalidTeam},
		{"unknown duration", newTeam("e", usdPtr(5), strPtr("2d")), ErrInvalidTeam},
	}
	for _, tc := range cases {
		if err := r.CreateTeam(tc.team); !errors.Is(err, tc.wantErr) {
			t.Errorf("%s: want %v, got %v", tc.name, tc.wantErr, err)
		}
	}
	// The 200-char boundary is legal.
	if err := r.CreateTeam(newTeam(strings.Repeat("x", 200), nil, nil)); err != nil {
		t.Errorf("200-char name rejected: %v", err)
	}
}

func TestTeamCreateBudgetMintsReset(t *testing.T) {
	r := setupTeamsDB(t)
	before := time.Now().UTC()
	got := mustCreateTeam(t, r, newTeam("budgeted", usdPtr(25), strPtr("7d")))
	if got.MaxBudgetUsd == nil || *got.MaxBudgetUsd != 25 {
		t.Fatalf("amount: %+v", got.MaxBudgetUsd)
	}
	if got.BudgetDuration == nil || *got.BudgetDuration != "7d" {
		t.Fatalf("duration: %+v", got.BudgetDuration)
	}
	reset, err := time.Parse(time.RFC3339, *got.BudgetResetAt)
	if err != nil {
		t.Fatalf("parse reset %q: %v", *got.BudgetResetAt, err)
	}
	// The stored reset is truncated to millisecond precision, so allow a
	// millisecond of slack below the full 7d.
	if d := reset.Sub(before); d < 7*24*time.Hour-5*time.Millisecond || d > 7*24*time.Hour+time.Minute {
		t.Fatalf("reset must be ~7d out, got %v", d)
	}
}

func TestTeamDuplicateNameCaseInsensitive(t *testing.T) {
	r := setupTeamsDB(t)
	mustCreateTeam(t, r, newTeam("eng", nil, nil))
	if err := r.CreateTeam(newTeam("eng", nil, nil)); !errors.Is(err, ErrTeamNameExists) {
		t.Fatalf("exact dup: %v", err)
	}
	if err := r.CreateTeam(newTeam("ENG", nil, nil)); !errors.Is(err, ErrTeamNameExists) {
		t.Fatalf("case-insensitive dup: %v", err)
	}
}

func TestTeamUpdateBudgetRules(t *testing.T) {
	r := setupTeamsDB(t)
	team := mustCreateTeam(t, r, newTeam("u", nil, nil))

	// Enabling a budget mints a reset.
	up, err := r.UpdateTeam(team.ID, &TeamUpdate{MaxBudgetUsdPresent: true, MaxBudgetUsd: usdPtr(10), BudgetDurationPresent: true, BudgetDuration: strPtr("1d")})
	if err != nil {
		t.Fatalf("enable budget: %v", err)
	}
	firstReset := *up.BudgetResetAt

	// Editing the amount must NOT restart the cadence.
	time.Sleep(2 * time.Millisecond)
	up, err = r.UpdateTeam(team.ID, &TeamUpdate{MaxBudgetUsdPresent: true, MaxBudgetUsd: usdPtr(20)})
	if err != nil {
		t.Fatalf("edit budget: %v", err)
	}
	if *up.MaxBudgetUsd != 20 || *up.BudgetResetAt != firstReset {
		t.Fatalf("edit must keep reset: amount=%v reset=%s want %s", *up.MaxBudgetUsd, *up.BudgetResetAt, firstReset)
	}

	// Clearing (both fields nil) clears all three together.
	up, err = r.UpdateTeam(team.ID, &TeamUpdate{MaxBudgetUsdPresent: true, BudgetDurationPresent: true})
	if err != nil {
		t.Fatalf("clear budget: %v", err)
	}
	if up.MaxBudgetUsd != nil || up.BudgetDuration != nil || up.BudgetResetAt != nil {
		t.Fatalf("clear must empty all three: %+v", up)
	}

	// One-sided enable errors.
	if _, err := r.UpdateTeam(team.ID, &TeamUpdate{MaxBudgetUsdPresent: true, MaxBudgetUsd: usdPtr(5)}); !errors.Is(err, ErrInvalidTeam) {
		t.Fatalf("one-sided enable: %v", err)
	}

	// Duplicate name across a rename.
	other := mustCreateTeam(t, r, newTeam("other", nil, nil))
	if _, err := r.UpdateTeam(other.ID, &TeamUpdate{Name: strPtr("U")}); !errors.Is(err, ErrTeamNameExists) {
		t.Fatalf("rename onto existing (case-insensitive): %v", err)
	}

	// Archived teams cannot be updated.
	if _, err := r.ArchiveTeam(other.ID); err != nil {
		t.Fatalf("archive: %v", err)
	}
	if _, err := r.UpdateTeam(other.ID, &TeamUpdate{Name: strPtr("fresh")}); !errors.Is(err, ErrTeamArchived) {
		t.Fatalf("update archived: %v", err)
	}
}

func TestTeamArchiveClosesBindingsAndIsIdempotent(t *testing.T) {
	r := setupTeamsDB(t)
	team := mustCreateTeam(t, r, newTeam("a", nil, nil))
	seedTeamKey(t, r, "k1", "sk-key-1", "Key 1")
	if _, err := r.AssignApiKeyBillingTeam("k1", team.ID, nil); err != nil {
		t.Fatalf("assign: %v", err)
	}

	archived, err := r.ArchiveTeam(team.ID)
	if err != nil {
		t.Fatalf("archive: %v", err)
	}
	if archived.Status != TeamStatusArchived || archived.ArchivedAt == nil {
		t.Fatalf("archived shape: %+v", archived)
	}
	// Open binding closed, not deleted: history stays for attribution.
	history, err := r.ListApiKeyBillingHistory("k1")
	if err != nil || len(history) != 1 {
		t.Fatalf("history after archive: %d rows, %v", len(history), err)
	}
	if history[0].ValidTo == nil {
		t.Fatal("archive must close the open binding")
	}
	if from, perr := time.Parse(time.RFC3339, history[0].ValidFrom); perr == nil {
		if to, terr := time.Parse(time.RFC3339, *history[0].ValidTo); terr == nil && !to.After(from) {
			t.Fatalf("closed interval must be non-empty: %s..%s", history[0].ValidFrom, *history[0].ValidTo)
		}
	}
	if members, err := r.ListTeamMembers(team.ID); err != nil || len(members) != 0 {
		t.Fatalf("members after archive: %d, %v", len(members), err)
	}
	if _, err := r.AssignApiKeyBillingTeam("k1", team.ID, nil); !errors.Is(err, ErrTeamArchived) {
		t.Fatalf("assign to archived: %v", err)
	}
	// Idempotent second archive.
	again, err := r.ArchiveTeam(team.ID)
	if err != nil || again.Status != TeamStatusArchived {
		t.Fatalf("second archive: %v %v", again, err)
	}
	// Archived teams are excluded from the default list.
	list, err := r.ListTeams(false)
	if err != nil || len(list) != 0 {
		t.Fatalf("default list must exclude archived: %d, %v", len(list), err)
	}
	all, err := r.ListTeams(true)
	if err != nil || len(all) != 1 {
		t.Fatalf("includeArchived list: %d, %v", len(all), err)
	}
}

func TestAssignUnassignAndBillingHistory(t *testing.T) {
	r := setupTeamsDB(t)
	t1 := mustCreateTeam(t, r, newTeam("t1", nil, nil))
	t2 := mustCreateTeam(t, r, newTeam("t2", nil, nil))
	seedTeamKey(t, r, "k1", "sk-key-1", "Key 1")

	// Unknown team / key.
	if _, err := r.AssignApiKeyBillingTeam("k1", "nope", nil); !errors.Is(err, ErrTeamNotFound) {
		t.Fatalf("unknown team: %v", err)
	}
	if _, err := r.AssignApiKeyBillingTeam("nope", t1.ID, nil); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("unknown key: %v", err)
	}

	a1, err := r.AssignApiKeyBillingTeam("k1", t1.ID, nil)
	if err != nil {
		t.Fatalf("assign: %v", err)
	}
	if a1.ValidTo != nil || a1.TeamID != t1.ID || a1.ApiKeyID != "k1" {
		t.Fatalf("assignment shape: %+v", a1)
	}
	members, err := r.ListTeamMembers(t1.ID)
	if err != nil || len(members) != 1 || members[0].ApiKeyID != "k1" || members[0].ApiKeyName != "Key 1" {
		t.Fatalf("members: %+v %v", members, err)
	}
	if members[0].AssignedAt != a1.ValidFrom {
		t.Fatalf("assignedAt must be the binding's validFrom: %q vs %q", members[0].AssignedAt, a1.ValidFrom)
	}

	// Idempotent re-assign to the same team returns the same binding.
	same, err := r.AssignApiKeyBillingTeam("k1", t1.ID, nil)
	if err != nil || same.ID != a1.ID {
		t.Fatalf("idempotent assign: %+v %v", same, err)
	}

	// The reassignment instant must land after the first binding's start;
	// two assignments inside the same millisecond would collide, so give
	// the clock a fresh millisecond.
	time.Sleep(2 * time.Millisecond)

	// Optimistic concurrency: an expectation that does not match the key's
	// current team is retryable, not silent.
	if _, err := r.AssignApiKeyBillingTeam("k1", t2.ID, strPtr(t2.ID)); !errors.Is(err, ErrConcurrentAssignment) {
		t.Fatalf("stale expectation: %v", err)
	}
	// Matching expectation proceeds.
	a2, err := r.AssignApiKeyBillingTeam("k1", t2.ID, strPtr(t1.ID))
	if err != nil {
		t.Fatalf("matching expectation: %v", err)
	}
	if a2.TeamID != t2.ID || a2.ValidTo != nil {
		t.Fatalf("new binding shape: %+v", a2)
	}
	// The first binding closed at the reassignment instant.
	history, err := r.ListApiKeyBillingHistory("k1")
	if err != nil || len(history) != 2 {
		t.Fatalf("history: %d rows, %v", len(history), err)
	}
	if history[0].ID != a1.ID || history[0].ValidTo == nil || *history[0].ValidTo != a2.ValidFrom {
		t.Fatalf("reassignment must close the old binding at the new start: %+v", history[0])
	}

	// Only one open binding remains, under t2.
	if members, _ := r.ListTeamMembers(t1.ID); len(members) != 0 {
		t.Fatalf("old team must have no members: %+v", members)
	}

	// Unassign the wrong team: no-op.
	if removed, err := r.UnassignApiKeyBillingTeam("k1", t1.ID); err != nil || removed {
		t.Fatalf("unassign wrong team: %v %v", removed, err)
	}
	// Unassign the right one, then the second unassign finds nothing.
	if removed, err := r.UnassignApiKeyBillingTeam("k1", t2.ID); err != nil || !removed {
		t.Fatalf("unassign: %v %v", removed, err)
	}
	if removed, err := r.UnassignApiKeyBillingTeam("k1", t2.ID); err != nil || removed {
		t.Fatalf("double unassign: %v %v", removed, err)
	}
}

func TestAssignConcurrentDetectionViaUniqueIndex(t *testing.T) {
	r := setupTeamsDB(t)
	team := mustCreateTeam(t, r, newTeam("c", nil, nil))
	seedTeamKey(t, r, "k1", "sk-key-1", "Key 1")

	// A rival writer holds the key's open binding. The one-open-binding-per-
	// key partial unique index is what turns a second racing assignment into
	// a collision instead of a silent overwrite: a second open binding for
	// the key cannot exist.
	now := teamNow()
	if _, err := r.db.Exec(
		`INSERT INTO api_key_billing_team_history (id, api_key_id, team_id, valid_from, created_at)
		 VALUES ('rival', 'k1', ?, ?, ?)`, team.ID, now, now,
	); err != nil {
		t.Fatalf("seed rival binding: %v", err)
	}
	_, err := r.db.Exec(
		`INSERT INTO api_key_billing_team_history (id, api_key_id, team_id, valid_from, created_at)
		 VALUES ('rival2', 'k1', ?, ?, ?)`, team.ID, now, now,
	)
	if err == nil || !isUniqueViolation(err) {
		t.Fatalf("second open binding must violate the unique index, got %v", err)
	}
	// The insert path maps that collision to the retryable sentinel, and
	// only that collision.
	if got := mapBindingInsertError(err); !errors.Is(got, ErrConcurrentAssignment) {
		t.Fatalf("unique collision must map to the retryable conflict: %v", got)
	}
	if got := mapBindingInsertError(errors.New("disk I/O error")); errors.Is(got, ErrConcurrentAssignment) {
		t.Fatal("unrelated failures must not read as a conflict")
	}
	// The loser wrote nothing: the rival binding still owns the key.
	history, err := r.ListApiKeyBillingHistory("k1")
	if err != nil || len(history) != 1 || history[0].ID != "rival" || history[0].ValidTo != nil {
		t.Fatalf("rival binding must survive untouched: %+v %v", history, err)
	}
}

func TestTeamSpendAttributionAcrossReassignment(t *testing.T) {
	r := setupTeamsDB(t)
	oldTeam := mustCreateTeam(t, r, newTeam("old", nil, nil))
	newTeamRow := mustCreateTeam(t, r, newTeam("new", nil, nil))
	seedTeamKey(t, r, "k1", "sk-live-key-0001", "Key 1")

	// Bind the key to old-team, then reassign at a known instant.
	b1, err := r.AssignApiKeyBillingTeam("k1", oldTeam.ID, nil)
	if err != nil {
		t.Fatalf("assign: %v", err)
	}
	const cut = "2026-06-15T12:00:00.000Z"
	// The live assignment stamped "now"; pull the binding into the ledger
	// window the seeded rows below speak about.
	if _, err := r.db.Exec(
		`UPDATE api_key_billing_team_history SET valid_from = ? WHERE id = ?`,
		"2026-06-01T00:00:00.000Z", b1.ID,
	); err != nil {
		t.Fatalf("backdate binding: %v", err)
	}
	if _, err := r.db.Exec(
		`UPDATE api_key_billing_team_history SET valid_to = ? WHERE id = ?`, cut, b1.ID,
	); err != nil {
		t.Fatalf("close binding: %v", err)
	}
	if _, err := r.db.Exec(
		`INSERT INTO api_key_billing_team_history (id, api_key_id, team_id, valid_from, created_at)
		 VALUES ('b2', 'k1', ?, ?, ?)`, newTeamRow.ID, cut, cut,
	); err != nil {
		t.Fatalf("insert later binding: %v", err)
	}

	raw := "sk-live-key-0001"
	masked := handlerutil.MaskAPIKey(raw)
	// Two rows before the cut (old team's), one after (new team's), plus one
	// attributed through the masked clientKey spelling and one for another
	// key that must count for nobody.
	seedTeamLedgerRow(t, r, "2026-06-15T10:00:00Z", raw, "", 1.0, 100, 200) // old team: 1_000_000 micros
	seedTeamLedgerRow(t, r, "2026-06-15T11:59:59Z", raw, "", 2.0, 0, 0)     // old team: 2_000_000
	seedTeamLedgerRow(t, r, "2026-06-15T12:00:01Z", raw, "", 4.0, 0, 0)     // new team: 4_000_000
	seedTeamLedgerRow(t, r, "2026-06-15T13:00:00Z", "", masked, 8.0, 0, 0)  // new team via clientKey: 8_000_000
	seedTeamLedgerRow(t, r, "2026-06-15T13:30:00Z", "sk-other", "", 16.0, 0, 0)

	ctx := context.Background()
	const winStart = "2026-06-15T00:00:00.000Z"
	const winEnd = "2026-06-16T00:00:00.000Z"

	oldSpend, err := r.SpendForTeamSince(ctx, oldTeam.ID, winStart, winEnd)
	if err != nil {
		t.Fatalf("old team spend: %v", err)
	}
	if oldSpend.Micros != 3_000_000 {
		t.Fatalf("old team spend: want 3000000, got %d", oldSpend.Micros)
	}
	if oldSpend.Tokens != 300 {
		t.Fatalf("old team tokens: want 300, got %d", oldSpend.Tokens)
	}
	newSpend, err := r.SpendForTeamSince(ctx, newTeamRow.ID, winStart, winEnd)
	if err != nil {
		t.Fatalf("new team spend: %v", err)
	}
	if newSpend.Micros != 12_000_000 {
		t.Fatalf("new team spend: want 12000000, got %d", newSpend.Micros)
	}
	// A window that ends before the reassignment sees nothing of the new
	// team: the binding that starts at the cut contributes nothing to it.
	beforeSpend, err := r.SpendForTeamSince(ctx, newTeamRow.ID, "2026-06-15T00:00:00.000Z", "2026-06-15T12:00:00.000Z")
	if err != nil {
		t.Fatalf("pre-cut window: %v", err)
	}
	if beforeSpend.Micros != 0 {
		t.Fatalf("new team pre-cut spend must be 0, got %d", beforeSpend.Micros)
	}
	// Unassigning today does not refund the June window: the key WAS the
	// team's member while the rows landed, so attribution survives the
	// unassignment — that is the contract the history table exists for.
	if removed, err := r.UnassignApiKeyBillingTeam("k1", newTeamRow.ID); err != nil || !removed {
		t.Fatalf("unassign: %v %v", removed, err)
	}
	spend, err := r.SpendForTeamSince(ctx, newTeamRow.ID, winStart, winEnd)
	if err != nil || spend.Micros != 12_000_000 {
		t.Fatalf("historical attribution must survive unassignment: %d %v", spend.Micros, err)
	}
}

func TestAdvanceTeamBudgetWindow(t *testing.T) {
	r := setupTeamsDB(t)
	amount, duration := usdPtr(10), strPtr("1d")
	team := mustCreateTeam(t, r, newTeam("w", amount, duration))

	// A fresh reset is in the future: advancing is a no-op.
	now := time.Now().UTC()
	same, err := r.AdvanceTeamBudgetWindow(team, now)
	if err != nil || *same.BudgetResetAt != *team.BudgetResetAt {
		t.Fatalf("fresh window must not move: %v vs %v", same.BudgetResetAt, team.BudgetResetAt)
	}

	// A reset 30 hours in the past advances by 2 whole days.
	stale := now.Add(-30 * time.Hour)
	reset2d := stale.Format("2006-01-02T15:04:05.000Z")
	if _, err := r.db.Exec(
		`UPDATE teams SET budget_reset_at = ? WHERE id = ?`, reset2d, team.ID,
	); err != nil {
		t.Fatalf("backdate: %v", err)
	}
	advanced, err := r.AdvanceTeamBudgetWindow(team, now)
	if err != nil {
		t.Fatalf("advance: %v", err)
	}
	next, err := time.Parse(time.RFC3339, *advanced.BudgetResetAt)
	if err != nil {
		t.Fatalf("parse advanced reset: %v", err)
	}
	if d := next.Sub(now); d <= 0 || d > 24*time.Hour {
		t.Fatalf("advanced reset must land in the next window, got %v", d)
	}

	// Concurrent advancers: the CAS means the second read sees the first's
	// row rather than double-shifting.
	again, err := r.AdvanceTeamBudgetWindow(team, now)
	if err != nil || *again.BudgetResetAt != *advanced.BudgetResetAt {
		t.Fatalf("second advance must be a no-op: %v vs %v", again.BudgetResetAt, advanced.BudgetResetAt)
	}

	// Unknown duration or garbage reset is reported, not swallowed.
	bad := &Team{ID: team.ID, MaxBudgetUsd: amount, BudgetDuration: strPtr("2d"), BudgetResetAt: strPtr(reset2d)}
	if _, err := r.AdvanceTeamBudgetWindow(bad, now); err == nil {
		t.Fatal("unknown duration must error")
	}
	badReset := &Team{ID: team.ID, MaxBudgetUsd: amount, BudgetDuration: duration, BudgetResetAt: strPtr("not-a-time")}
	if _, err := r.AdvanceTeamBudgetWindow(badReset, now); err == nil {
		t.Fatal("invalid reset must error")
	}
}

func TestTeamKeyOptionsNoCredentials(t *testing.T) {
	r := setupTeamsDB(t)
	team := mustCreateTeam(t, r, newTeam("opt", nil, nil))
	seedTeamKey(t, r, "k1", "sk-secret-1", "Key 1")
	seedTeamKey(t, r, "k2", "sk-secret-2", "Key 2")
	if _, err := r.AssignApiKeyBillingTeam("k1", team.ID, nil); err != nil {
		t.Fatalf("assign: %v", err)
	}

	options, err := r.ListTeamKeyOptions()
	if err != nil || len(options) != 2 {
		t.Fatalf("options: %d, %v", len(options), err)
	}
	byID := map[string]*TeamKeyOption{}
	for _, o := range options {
		byID[o.ID] = o
	}
	if byID["k1"].TeamID == nil || *byID["k1"].TeamID != team.ID || byID["k1"].TeamName == nil || *byID["k1"].TeamName != "opt" {
		t.Fatalf("k1 option: %+v", byID["k1"])
	}
	if byID["k2"].TeamID != nil {
		t.Fatalf("k2 must be unassigned: %+v", byID["k2"])
	}
}

func TestGetActiveBillingTeamForKey(t *testing.T) {
	r := setupTeamsDB(t)
	team := mustCreateTeam(t, r, newTeam("active", nil, nil))
	seedTeamKey(t, r, "k1", "sk-key-1", "Key 1")

	if got, err := r.GetActiveBillingTeamForKey("k1"); err != nil || got != nil {
		t.Fatalf("unassigned key must resolve to nil: %v %v", got, err)
	}
	if _, err := r.AssignApiKeyBillingTeam("k1", team.ID, nil); err != nil {
		t.Fatalf("assign: %v", err)
	}
	got, err := r.GetActiveBillingTeamForKey("k1")
	if err != nil || got == nil || got.ID != team.ID {
		t.Fatalf("active team: %+v %v", got, err)
	}
	// An archived team stops resolving even with the binding still open.
	if _, err := r.db.Exec(
		`UPDATE teams SET status = ? WHERE id = ?`, TeamStatusArchived, team.ID,
	); err != nil {
		t.Fatalf("archive: %v", err)
	}
	if got, err := r.GetActiveBillingTeamForKey("k1"); err != nil || got != nil {
		t.Fatalf("archived team must not resolve: %v %v", got, err)
	}
}

// TestTeamSpendUsesBudgetReaderInterface pins that *Repo satisfies the
// budget.TeamReader seam the shared-budget assessment reads through.
func TestTeamSpendUsesBudgetReaderInterface(t *testing.T) {
	r := setupTeamsDB(t)
	var reader budget.TeamReader = r
	spend, err := reader.SpendForTeamSince(context.Background(), "missing", "2026-01-01T00:00:00.000Z", "2026-01-02T00:00:00.000Z")
	if err != nil || spend.Micros != 0 {
		t.Fatalf("unknown team must read zero: %+v %v", spend, err)
	}
}
