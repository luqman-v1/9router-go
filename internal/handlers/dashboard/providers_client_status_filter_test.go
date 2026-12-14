package dashboard

import (
	"context"
	"slices"
	"testing"
	"time"
)

// connIDsOf lists the ids of the connections a filtered list returned, sorted
// so an assertion reads as a set and not as insertion order.
func connIDsOf(t *testing.T, out map[string]any) []string {
	t.Helper()
	raw, _ := out["connections"].([]any)
	ids := make([]string, 0, len(raw))
	for _, v := range raw {
		if m, ok := v.(map[string]any); ok {
			id, _ := m["id"].(string)
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// The two filters an operator with dozens of connections asks for: which
// accounts are failing hard, and which are parked in a cooldown window right
// now. Both read state the rotation layer already writes — no parallel store.
func TestProvidersClientFilters_ErrorAndCooldown(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)
	ctx := context.Background()
	now := time.Now().UTC()

	ids := []string{"c-ok", "c-authfail", "c-quota", "c-ratelimit", "c-oauthlocked", "c-accountlocked", "c-modellocked", "c-lapsed"}
	for _, id := range ids {
		if err := repo.CreateProviderConnection(ctx, id, "codex", "oauth", id, "secret-"+id); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}

	seeds := map[string]string{
		// Failed health: a rejected credential and a spent balance.
		"c-authfail": `{"testStatus":"unavailable","lastError":{"message":"invalid api key","status":401}}`,
		"c-quota":    `{"testStatus":"unavailable","lastError":"credit insufficient balance: balance=0"}`,
		// Live account-scoped parks the rotation layer folds into
		// ConnectionBlockedUntil.
		"c-oauthlocked":   `{"oauthLockedUntil":"` + now.Add(time.Hour).Format(time.RFC3339) + `"}`,
		"c-accountlocked": `{"accountLockedUntil":"` + now.Add(time.Hour).Format(time.RFC3339) + `"}`,
		// Lapsed window is not a cooldown.
		"c-lapsed": `{"rateLimitedUntil":"` + now.Add(-time.Hour).Format(time.RFC3339) + `"}`,
	}
	for id, data := range seeds {
		if err := repo.UpdateConnectionData(ctx, id, data); err != nil {
			t.Fatalf("data %s: %v", id, err)
		}
	}
	if err := repo.LockConnectionRateLimit(ctx, "c-ratelimit", now.Add(time.Hour), 1, 429, "Rate limit reached"); err != nil {
		t.Fatalf("lock c-ratelimit: %v", err)
	}
	// A model lock parks one model, not the account: the row reads
	// unavailable (red) but the account is not in a cooldown window.
	if err := repo.LockConnectionModel(ctx, "c-modellocked", "gpt-5", 3600, 1); err != nil {
		t.Fatalf("lock c-modellocked: %v", err)
	}

	r := setupProvidersClientRouter(h)
	cases := []struct {
		query string
		want  []string
	}{
		// Exactly the rows the dashboard paints red today.
		{"?accountStatus=error", []string{"c-authfail", "c-modellocked", "c-quota"}},
		{"?accountStatus=cooldown", []string{"c-accountlocked", "c-oauthlocked", "c-ratelimit"}},
		// Existing values and the unknown-value pass-through stay as they were.
		{"?accountStatus=all", sortedAll(ids)},
		{"?accountStatus=bogus", sortedAll(ids)},
	}
	for _, tc := range cases {
		got := connIDsOf(t, getProvidersClient(t, r, tc.query))
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s returned %v, want %v", tc.query, got, tc.want)
		}
	}
}

func sortedAll(ids []string) []string {
	out := slices.Clone(ids)
	slices.Sort(out)
	return out
}
