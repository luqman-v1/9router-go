package db

import (
	"context"
	"testing"
	"time"
)

// TestUsageByModelSinceSumsPerModelInWindow pins the read behind the
// usage-based combo strategy (#2714): one GROUP BY over the ledger inside a
// timestamp floor, keyed per (provider, model), with rows outside the floor
// and rows of other providers excluded. The key joins on "\x00" because a
// model id can itself carry a slash.
func TestUsageByModelSinceSumsPerModelInWindow(t *testing.T) {
	repo := openEphemeralSchemaDB(t)
	database := repo.db

	now := time.Now().UTC()
	seed := func(provider, model string, age time.Duration, prompt, completion int, cost float64) {
		t.Helper()
		_, err := database.Exec(`INSERT INTO usageHistory
			(timestamp, provider, model, endpoint, promptTokens, completionTokens, cost, status, tokens)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			now.Add(-age).Format(time.RFC3339), provider, model, "/v1/chat/completions", prompt, completion, cost, "success", "{}")
		if err != nil {
			t.Fatalf("seed %s/%s: %v", provider, model, err)
		}
	}

	seed("p", "a", 10*time.Minute, 100, 50, 0.20)
	seed("p", "a", 20*time.Minute, 100, 0, 0.10)
	seed("p", "b", 30*time.Minute, 10, 0, 0.01)
	seed("p", "old", 2*time.Hour, 5000, 0, 5.0)
	seed("q", "a", 5*time.Minute, 7, 0, 0.0)

	usage, err := repo.UsageByModelSince(context.Background(), now.Add(-time.Hour).Format(time.RFC3339))
	if err != nil {
		t.Fatalf("UsageByModelSince: %v", err)
	}
	got := usage["p\x00a"]
	if got.Tokens != 250 || got.Cost < 0.2999 || got.Cost > 0.3001 {
		t.Fatalf("p/a rank: got %+v, want 250 tokens at 0.30", got)
	}
	if got := usage["p\x00b"]; got.Tokens != 10 {
		t.Fatalf("p/b rank: got %+v, want 10 tokens", got)
	}
	if got := usage["q\x00a"]; got.Tokens != 7 {
		t.Fatalf("q/a rank: got %+v, want 7 tokens (same model id, other provider)", got)
	}
	if leaked, ok := usage["p\x00old"]; ok {
		t.Fatalf("window floor leaked an old row: %+v", leaked)
	}
}
