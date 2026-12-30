package db

import (
	"context"
	"testing"
	"time"
)

// The dashboard's health reset advertised "health state and rate-limit locks
// reset", but only cleared modelLock_*: a connection parked by
// LockConnectionRateLimit kept its rateLimitedUntil, so the selector still
// skipped it and the next request answered "all in cooldown" until the
// original window expired. The reset must clear that park too.
func TestResetProviderHealth_ClearsAccountCooldown(t *testing.T) {
	repo, cleanup := setupHealthConnTestDB(t)
	defer cleanup()
	insertTestConn(t, repo)

	ctx := context.Background()
	until := time.Now().UTC().Add(40 * time.Minute).Truncate(time.Second)
	if err := repo.LockConnectionRateLimit(ctx, "conn-1", until, 2, 429, "hourly ceiling"); err != nil {
		t.Fatalf("LockConnectionRateLimit: %v", err)
	}
	if _, ok := ConnectionCooldownUntil(readConnData(t, repo, "conn-1")); !ok {
		t.Fatal("precondition: the connection must carry a cooldown before the reset")
	}

	if err := repo.ResetProviderHealth(ctx, "openai", ""); err != nil {
		t.Fatalf("ResetProviderHealth: %v", err)
	}
	if got, ok := ConnectionCooldownUntil(readConnData(t, repo, "conn-1")); ok {
		t.Errorf("cooldown survived the reset: %s", got.Format(time.RFC3339))
	}
	if got := repo.GetConnectionBackoffLevel(ctx, "conn-1"); got != 0 {
		t.Errorf("backoffLevel = %d, want 0", got)
	}
}

// A ban park is a different verdict from a spent quota window: it climbs an
// escalating ladder and is released by a successful request or a repaired
// account, not by an operator's rate-limit reset.
func TestResetProviderHealth_KeepsAccountBanPark(t *testing.T) {
	repo, cleanup := setupHealthConnTestDB(t)
	defer cleanup()
	insertTestConn(t, repo)

	ctx := context.Background()
	if _, _, err := repo.RecordConnectionAccountBanFailure(t.Context(), "conn-1"); err != nil {
		t.Fatalf("RecordConnectionAccountBanFailure: %v", err)
	}
	if err := repo.ResetProviderHealth(ctx, "openai", ""); err != nil {
		t.Fatalf("ResetProviderHealth: %v", err)
	}
	if until, ok := ConnectionAccountLockUntil(readConnData(t, repo, "conn-1")); !ok || !until.After(time.Now()) {
		t.Errorf("ban park was cleared by the rate-limit reset (until=%v, ok=%v)", until, ok)
	}
}
