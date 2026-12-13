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
