package db

import (
	"testing"
)

func TestBlockedIPsCRUD(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(db)

	// List on empty
	list, err := repo.ListBlockedIPs()
	if err != nil {
		t.Fatalf("ListBlockedIPs on empty: %v", err)
	}
	if len(list) != 0 {
		t.Errorf("expected 0 entries, got %d", len(list))
	}

	// Check unblocked
	blocked, err := repo.IsIPBlocked("203.0.113.7")
	if err != nil {
		t.Fatalf("IsIPBlocked: %v", err)
	}
	if blocked {
		t.Error("expected 203.0.113.7 to be unblocked initially")
	}

	// Block IP
	entry, err := repo.BlockIP("203.0.113.7", "US", "spamming", "admin")
	if err != nil {
		t.Fatalf("BlockIP: %v", err)
	}
	if entry.IP != "203.0.113.7" || entry.Country != "US" || entry.Reason != "spamming" {
		t.Errorf("unexpected entry: %+v", entry)
	}

	// Verify blocked
	blocked, err = repo.IsIPBlocked("203.0.113.7")
	if err != nil {
		t.Fatalf("IsIPBlocked: %v", err)
	}
	if !blocked {
		t.Error("expected 203.0.113.7 to be blocked after BlockIP")
	}

	// List
	list, err = repo.ListBlockedIPs()
	if err != nil {
		t.Fatalf("ListBlockedIPs: %v", err)
	}
	if len(list) != 1 || list[0].IP != "203.0.113.7" {
		t.Errorf("unexpected list: %+v", list)
	}

	// Unblock IP
	if err := repo.UnblockIP("203.0.113.7"); err != nil {
		t.Fatalf("UnblockIP: %v", err)
	}

	// Verify unblocked
	blocked, err = repo.IsIPBlocked("203.0.113.7")
	if err != nil {
		t.Fatalf("IsIPBlocked: %v", err)
	}
	if blocked {
		t.Error("expected 203.0.113.7 to be unblocked after UnblockIP")
	}

	// Refuses loopback and unspecified
	for _, bad := range []string{"127.0.0.1", "::1", "0.0.0.0"} {
		if _, err := repo.BlockIP(bad, "XX", "loopback", "admin"); err == nil {
			t.Errorf("expected BlockIP(%q) to fail, got nil", bad)
		}
	}
}

// TestIsIPBlocked_WarmCacheServesWithinTTL pins the in-process set the
// blocked-IP gate reads from: once a lookup has warmed the cache, a write that
// reaches the kv scope from outside this process is not served until the TTL
// re-read — that is the trade that keeps the per-request gate off SQLite.
// BlockIP and UnblockIP invalidate in-process (TestBlockedIPsCRUD); the
// foreign-write path here is what a second gateway instance produces.
func TestIsIPBlocked_WarmCacheServesWithinTTL(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(database)

	// Warm the cache.
	if _, err := repo.IsIPBlocked("203.0.113.7"); err != nil {
		t.Fatalf("warm IsIPBlocked: %v", err)
	}

	// A write from outside this process: straight to the kv scope, with no
	// in-process invalidation.
	if err := repo.SetKV(ScopeBlockedIPs, "203.0.113.7", `{"ip":"203.0.113.7"}`); err != nil {
		t.Fatalf("SetKV: %v", err)
	}

	blocked, err := repo.IsIPBlocked("203.0.113.7")
	if err != nil {
		t.Fatalf("IsIPBlocked with warm cache: %v", err)
	}
	if blocked {
		t.Fatal("a warm cache served a write from outside the process")
	}
}

// TestIsIPBlocked_ExpiredCacheReReads pins the TTL half: once the cache is
// stale the next lookup re-reads the scope, which is how a second process on
// the same database converges on the first one's writes.
func TestIsIPBlocked_ExpiredCacheReReads(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(database)

	if _, err := repo.IsIPBlocked("203.0.113.7"); err != nil {
		t.Fatalf("warm IsIPBlocked: %v", err)
	}
	if err := repo.SetKV(ScopeBlockedIPs, "203.0.113.7", `{"ip":"203.0.113.7"}`); err != nil {
		t.Fatalf("SetKV: %v", err)
	}

	old := blockedIPCacheTTL
	blockedIPCacheTTL = 0
	t.Cleanup(func() { blockedIPCacheTTL = old })

	blocked, err := repo.IsIPBlocked("203.0.113.7")
	if err != nil {
		t.Fatalf("IsIPBlocked after TTL: %v", err)
	}
	if !blocked {
		t.Fatal("an expired cache did not re-read the scope")
	}
}

func TestListBlockedIPsDeterministicOrder(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(db)

	// Insert out of order; the list must come back sorted by IP.
	for _, ip := range []string{"203.0.113.9", "198.51.100.2", "192.0.2.7"} {
		if _, err := repo.BlockIP(ip, "XX", "test", "admin"); err != nil {
			t.Fatalf("BlockIP(%q): %v", ip, err)
		}
	}

	want := []string{"192.0.2.7", "198.51.100.2", "203.0.113.9"}
	for i := range 5 {
		list, err := repo.ListBlockedIPs()
		if err != nil {
			t.Fatalf("ListBlockedIPs: %v", err)
		}
		if len(list) != len(want) {
			t.Fatalf("list len = %d, want %d", len(list), len(want))
		}
		for j, ip := range want {
			if list[j].IP != ip {
				t.Errorf("run %d: list[%d] = %q, want %q", i, j, list[j].IP, ip)
			}
		}
	}
}
