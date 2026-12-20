package chat

import (
	"context"
	"strings"
	"testing"

	"9router/proxy/internal/db"
)

// An acquire-mode request's deferred release fences on the generation the
// request actually claimed. Releasing with the ctx's acquire-mode 0 used to
// bypass the fence entirely and end whatever lease the owner held — including
// a newer one another same-owner request had claimed in the meantime.
func TestExclusiveLease_AcquireReleaseDoesNotKillNewerLease(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	handler := NewChatHandler(repo)
	seedLeaseConns(t, repo, "lease-test", "conn-a", "conn-b")
	defer resetExclusiveLeasesForTest()

	owner := "vlo_" + strings.Repeat("a", 43)
	key := leaseScopedKey("key-owner", "conn-a", "conn-b")

	// A: acquire mode, claims conn-a and stays in flight.
	ctxA, leaseErr := withExclusiveLeaseRequest(context.Background(), buildLeaseRequest(t, key, owner, ""), key)
	if leaseErr != nil {
		t.Fatalf("acquire A rejected: %s", leaseErr.Body)
	}
	if _, _, err := handler.getBestConnectionWithContext(ctxA, "lease-test", "", nil, ""); err != nil {
		t.Fatalf("acquire A: %v", err)
	}

	// B: acquire mode again, claims conn-b — the owner's single lease is
	// replaced by a newer generation while A is still in flight.
	ctxB, leaseErr := withExclusiveLeaseRequest(context.Background(), buildLeaseRequest(t, key, owner, ""), key)
	if leaseErr != nil {
		t.Fatalf("acquire B rejected: %s", leaseErr.Body)
	}
	if _, _, err := handler.getBestConnectionWithContext(ctxB, "lease-test", "conn-b", nil, ""); err != nil {
		t.Fatalf("acquire B: %v", err)
	}
	genB := exclusiveLeaseGenerationForTest(owner)

	// A finishes after B claimed: its release must not end B's lease.
	releaseExclusiveLeaseFromContext(ctxA)
	if got := exclusiveLeaseGenerationForTest(owner); got != genB {
		t.Fatalf("owner generation after A's release = %q, want %q: the acquire-mode release ended the newer lease", got, genB)
	}

	// The surviving lease still serves the owner: a fenced request on the
	// current generation is accepted, not 409 LEASE_REQUIRED.
	ctxC, _ := withExclusiveLeaseRequest(context.Background(), buildLeaseRequest(t, key, owner, genB), key)
	if _, _, err := handler.getBestConnectionWithContext(ctxC, "lease-test", "", nil, ""); err != nil {
		t.Fatalf("fenced pick after A's release: %v, want the lease to survive", err)
	}
}
