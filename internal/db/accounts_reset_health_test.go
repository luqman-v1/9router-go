package db

import (
	"context"
	"testing"
)

func TestResetProviderHealth_ProviderAndGlobalClearLocks(t *testing.T) {
	cases := []struct {
		name     string
		provider string
	}{
		{"provider-wide reset", "openai"},
		{"global reset", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, cleanup := setupHealthConnTestDB(t)
			defer cleanup()
			insertTestConn(t, repo)

			ctx := context.Background()
			if err := repo.LockConnectionModel(ctx, "conn-1", "gpt-4", 3600, 3); err != nil {
				t.Fatalf("LockConnectionModel: %v", err)
			}
			if err := repo.ResetProviderHealth(ctx, tc.provider, ""); err != nil {
				t.Fatalf("ResetProviderHealth(%q, \"\"): %v", tc.provider, err)
			}
			if !repo.IsProviderAvailable(ctx, "openai", "gpt-4") {
				t.Fatalf("provider still unavailable after ResetProviderHealth(%q, \"\")", tc.provider)
			}
			if got := repo.GetConnectionBackoffLevel(ctx, "conn-1"); got != 0 {
				t.Fatalf("backoffLevel = %d, want 0", got)
			}
		})
	}
}
