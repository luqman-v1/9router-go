package auth

import (
	"testing"
	"time"
)

// lockIP drives a bucket into its first lockout (5 failures).
func lockTestIP(t *testing.T, ip string) {
	t.Helper()
	for range 5 {
		RecordLoginFail(ip)
	}
	if locked, _ := LoginLocked(ip); !locked {
		t.Fatalf("ip %s did not lock after 5 failures", ip)
	}
}

func TestListLoginLockoutsListsOnlyLockedBuckets(t *testing.T) {
	ResetLoginLimiter()
	t.Cleanup(ResetLoginLimiter)

	// A fail bucket below the threshold must not read as a lockout.
	for range 4 {
		RecordLoginFail("203.0.113.10")
	}
	if got := ListLoginLockouts(); len(got) != 0 {
		t.Fatalf("unlocked fail bucket listed: %+v", got)
	}

	RecordLoginFail("203.0.113.10") // 5th failure locks it
	time.Sleep(10 * time.Millisecond)
	lockTestIP(t, "203.0.113.11")

	got := ListLoginLockouts()
	if len(got) != 2 {
		t.Fatalf("ListLoginLockouts() = %+v, want 2 rows", got)
	}
	// Newest lock first (lockUntil DESC).
	if got[0].IP != "203.0.113.11" || got[1].IP != "203.0.113.10" {
		t.Errorf("order = [%s %s], want [203.0.113.11 203.0.113.10]", got[0].IP, got[1].IP)
	}
	for _, row := range got {
		if row.LockUntil.Before(time.Now()) {
			t.Errorf("row %s: LockUntil %v is in the past", row.IP, row.LockUntil)
		}
		if row.LastFailAt.IsZero() {
			t.Errorf("row %s: LastFailAt is zero", row.IP)
		}
		if row.LockLevel < 1 {
			t.Errorf("row %s: LockLevel = %d, want >= 1", row.IP, row.LockLevel)
		}
		if row.Fails != 0 {
			t.Errorf("row %s: Fails = %d, want 0 (reset on lock)", row.IP, row.Fails)
		}
	}
}

func TestClearLoginLockoutClearsExactlyOneIP(t *testing.T) {
	ResetLoginLimiter()
	t.Cleanup(ResetLoginLimiter)

	lockTestIP(t, "203.0.113.10")
	time.Sleep(10 * time.Millisecond)
	lockTestIP(t, "203.0.113.11")

	ClearLoginLockout("203.0.113.10")
	if locked, _ := LoginLocked("203.0.113.10"); locked {
		t.Error("cleared IP must not be locked")
	}
	if locked, _ := LoginLocked("203.0.113.11"); !locked {
		t.Error("clearing one IP must not touch the other bucket")
	}
	if got := ListLoginLockouts(); len(got) != 1 || got[0].IP != "203.0.113.11" {
		t.Errorf("list after clear = %+v, want only 203.0.113.11", got)
	}

	// Clearing an unknown IP is a no-op, not an error.
	ClearLoginLockout("203.0.113.99")
	if got := ListLoginLockouts(); len(got) != 1 {
		t.Errorf("list after no-op clear = %+v, want 1 row", got)
	}
}

func TestListLoginLockoutsCapsAt100(t *testing.T) {
	ResetLoginLimiter()
	t.Cleanup(ResetLoginLimiter)

	for i := range 105 {
		lockTestIP(t, "203.0.113."+string(rune('a'+i%26))+string(rune('a'+i/26)))
	}
	if got := ListLoginLockouts(); len(got) != 100 {
		t.Fatalf("len(ListLoginLockouts()) = %d, want capped at 100", len(got))
	}
}
