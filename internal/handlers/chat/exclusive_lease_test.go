package chat

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/models"
)

// buildLeaseRequest assembles the request an exclusive-lease client sends:
// the lease headers plus the authenticated key the middleware resolved.
func buildLeaseRequest(t *testing.T, key *models.APIKey, owner, generation string) *http.Request {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	if owner != "" {
		r.Header.Set(leaseOwnerHeader, owner)
	}
	if generation != "" {
		r.Header.Set(leaseGenerationHeader, generation)
	}
	return r
}

func leaseScopedKey(id string, allowed ...string) *models.APIKey {
	meta := `{"scopes":["lease:exclusive"],"allowedConnections":[`
	for i, c := range allowed {
		if i > 0 {
			meta += ","
		}
		meta += `"` + c + `"`
	}
	meta += "]}"
	return &models.APIKey{ID: id, Key: "test-" + id, IsActive: 1, Metadata: &meta}
}

func seedLeaseConns(t *testing.T, repo *db.Repo, provider string, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if err := repo.CreateProviderConnection(context.Background(), id, provider, "apikey", id, `{"apiKey":"k-`+id+`"}`); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}
}

// A leased connection is unavailable to every other caller: unmanaged
// traffic rotates past it and a probe pinned to it refuses instead of
// spending the leased account's quota window (OmniRoute
// exclusiveLeaseIsolation: isConnectionUnavailableToAuxiliaryActivity).
func TestExclusiveLease_UnmanagedTrafficSkipsLeasedConnection(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	handler := NewChatHandler(repo)
	seedLeaseConns(t, repo, "lease-test", "conn-a", "conn-b")
	defer resetExclusiveLeasesForTest()

	owner := "vlo_" + strings.Repeat("a", 43)
	key := leaseScopedKey("key-owner", "conn-a", "conn-b")

	ctx, leaseErr := withExclusiveLeaseRequest(context.Background(), buildLeaseRequest(t, key, owner, ""), key)
	if leaseErr != nil {
		t.Fatalf("lease request rejected: %s", leaseErr.Body)
	}
	conn, _, err := handler.getBestConnectionWithContext(ctx, "lease-test", "", nil, "")
	if err != nil {
		t.Fatalf("owner acquire: %v", err)
	}
	if conn.ID != "conn-a" {
		t.Fatalf("owner picked %s, want conn-a", conn.ID)
	}

	// Unmanaged traffic must rotate to the free connection, never the leased one.
	conn, _, err = handler.getBestConnection("lease-test", "", nil, "")
	if err != nil {
		t.Fatalf("unmanaged pick: %v", err)
	}
	if conn.ID != "conn-b" {
		t.Fatalf("unmanaged picked %s, want conn-b", conn.ID)
	}

	// A second owner must not take conn-b while... it takes conn-b here; lease
	// it too and the third owner finds nothing.
	owner2 := "vlo_" + strings.Repeat("b", 43)
	ctx2, leaseErr := withExclusiveLeaseRequest(context.Background(), buildLeaseRequest(t, leaseScopedKey("key-2", "conn-a", "conn-b"), owner2, ""), leaseScopedKey("key-2", "conn-a", "conn-b"))
	if leaseErr != nil {
		t.Fatalf("second lease request rejected: %s", leaseErr.Body)
	}
	conn, _, err = handler.getBestConnectionWithContext(ctx2, "lease-test", "", nil, "")
	if err != nil {
		t.Fatalf("second owner acquire: %v", err)
	}
	if conn.ID != "conn-b" {
		t.Fatalf("second owner picked %s, want conn-b", conn.ID)
	}

	owner3 := "vlo_" + strings.Repeat("c", 43)
	ctx3, leaseErr := withExclusiveLeaseRequest(context.Background(), buildLeaseRequest(t, leaseScopedKey("key-3", "conn-a", "conn-b"), owner3, ""), leaseScopedKey("key-3", "conn-a", "conn-b"))
	if leaseErr != nil {
		t.Fatalf("third lease request rejected: %s", leaseErr.Body)
	}
	_, _, err = handler.getBestConnectionWithContext(ctx3, "lease-test", "", nil, "")
	if err == nil {
		t.Fatal("third owner served with every connection leased")
	}
	var ue *upstreamError
	if !asUpstreamError(err, &ue) {
		t.Fatalf("third owner error %v, want a typed lease refusal", err)
	}
	if ue.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("third owner status %d, want 429", ue.StatusCode)
	}
	if !strings.Contains(string(ue.Body), "LEASE_CAPACITY_UNAVAILABLE") {
		t.Fatalf("third owner body %s, want LEASE_CAPACITY_UNAVAILABLE", ue.Body)
	}

	// A probe pinned to a leased connection refuses (fail-closed).
	probeCtx := handlerutil.WithProbeContext(context.Background())
	_, _, err = handler.getBestConnectionWithContext(probeCtx, "lease-test", "conn-a", nil, "")
	if err == nil || !strings.Contains(err.Error(), "leased") {
		t.Fatalf("probe on leased connection: %v, want a lease refusal", err)
	}

	// An unmanaged pin to the leased connection refuses the same way.
	_, _, err = handler.getBestConnection("lease-test", "conn-a", nil, "")
	if err == nil || !strings.Contains(err.Error(), "leased") {
		t.Fatalf("unmanaged pin on leased connection: %v, want a lease refusal", err)
	}
}

func asUpstreamError(err error, target **upstreamError) bool {
	var ue *upstreamError
	if errors.As(err, &ue) {
		*target = ue
		return true
	}
	return false
}

// The owner's lease sticks: a later request from the same owner keeps the
// leased connection even when rotation would prefer another, and the
// generation fence rejects a stale or missing lease (OmniRoute
// exclusiveConnectionLeasePolicy request-mode errors).
func TestExclusiveLease_OwnerSticksAndFence(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	handler := NewChatHandler(repo)
	seedLeaseConns(t, repo, "lease-test", "conn-a", "conn-b")
	defer resetExclusiveLeasesForTest()

	owner := "vlo_" + strings.Repeat("a", 43)
	key := leaseScopedKey("key-owner", "conn-a", "conn-b")

	ctx, leaseErr := withExclusiveLeaseRequest(context.Background(), buildLeaseRequest(t, key, owner, ""), key)
	if leaseErr != nil {
		t.Fatalf("acquire request rejected: %s", leaseErr.Body)
	}
	first, _, err := handler.getBestConnectionWithContext(ctx, "lease-test", "", nil, "")
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	gen := exclusiveLeaseGenerationForTest(owner)

	// Same owner again: the lease pins to the same connection.
	ctx2, leaseErr := withExclusiveLeaseRequest(context.Background(), buildLeaseRequest(t, key, owner, ""), key)
	if leaseErr != nil {
		t.Fatalf("re-acquire request rejected: %s", leaseErr.Body)
	}
	again, _, err := handler.getBestConnectionWithContext(ctx2, "lease-test", "", nil, "")
	if err != nil {
		t.Fatalf("re-acquire: %v", err)
	}
	if again.ID != first.ID {
		t.Fatalf("owner moved %s -> %s, want the lease to stick", first.ID, again.ID)
	}

	// Request mode with the right generation stays pinned.
	ctx3, _ := withExclusiveLeaseRequest(context.Background(), buildLeaseRequest(t, key, owner, gen), key)
	pinned, _, err := handler.getBestConnectionWithContext(ctx3, "lease-test", "", nil, "")
	if err != nil {
		t.Fatalf("fenced request: %v", err)
	}
	if pinned.ID != first.ID {
		t.Fatalf("fenced request picked %s, want %s", pinned.ID, first.ID)
	}

	// Request mode without a lease: 409 LEASE_REQUIRED.
	fresh := "vlo_" + strings.Repeat("z", 43)
	ctx4, _ := withExclusiveLeaseRequest(context.Background(), buildLeaseRequest(t, key, fresh, "1"), key)
	_, _, err = handler.getBestConnectionWithContext(ctx4, "lease-test", "", nil, "")
	if err == nil || !strings.Contains(err.Error(), "LEASE_REQUIRED") {
		t.Fatalf("unleased fenced request: %v, want LEASE_REQUIRED", err)
	}

	// Request mode with a stale generation: 409 LEASE_FENCE_STALE.
	ctx5, _ := withExclusiveLeaseRequest(context.Background(), buildLeaseRequest(t, key, owner, "99"), key)
	_, _, err = handler.getBestConnectionWithContext(ctx5, "lease-test", "", nil, "")
	if err == nil || !strings.Contains(err.Error(), "LEASE_FENCE_STALE") {
		t.Fatalf("stale generation: %v, want LEASE_FENCE_STALE", err)
	}

	// Request mode pinned at another connection: 409 LEASE_CONNECTION_MISMATCH.
	ctx6, _ := withExclusiveLeaseRequest(context.Background(), buildLeaseRequest(t, key, owner, gen), key)
	_, _, err = handler.getBestConnectionWithContext(ctx6, "lease-test", "conn-b", nil, "")
	if err == nil || !strings.Contains(err.Error(), "LEASE_CONNECTION_MISMATCH") {
		t.Fatalf("mismatched pin: %v, want LEASE_CONNECTION_MISMATCH", err)
	}

	// Releasing at request end frees the connection for unmanaged traffic.
	releaseExclusiveLeaseFromContext(ctx)
	conn, _, err := handler.getBestConnection("lease-test", "", nil, "")
	if err != nil {
		t.Fatalf("post-release pick: %v", err)
	}
	if conn.ID != "conn-a" {
		t.Fatalf("post-release picked %s, want conn-a free again", conn.ID)
	}
}

// The key class is the lease: headers on a key without the scope are unmanaged
// traffic, and a scoped key without allowed connections is refused at the
// boundary (OmniRoute leaseContext validateExclusiveLeaseKeyConfiguration).
func TestExclusiveLease_KeyScopes(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	handler := NewChatHandler(repo)
	seedLeaseConns(t, repo, "lease-test", "conn-a", "conn-b")
	defer resetExclusiveLeasesForTest()

	plain := &models.APIKey{ID: "key-plain", Key: "test-plain", IsActive: 1}

	// A lease header on an unscoped key is ignored: unmanaged traffic.
	owner := "vlo_" + strings.Repeat("d", 43)
	ctx, leaseErr := withExclusiveLeaseRequest(context.Background(), buildLeaseRequest(t, plain, owner, ""), plain)
	if leaseErr != nil {
		t.Fatal("unscoped lease headers refused; want them ignored")
	}
	if exclusiveLeaseFromContext(ctx) != nil {
		t.Fatal("unscoped key produced a lease context")
	}
	conn, _, err := handler.getBestConnectionWithContext(ctx, "lease-test", "", nil, "")
	if err != nil {
		t.Fatalf("unmanaged pick: %v", err)
	}
	if conn.ID != "conn-a" {
		t.Fatalf("picked %s, want conn-a (nothing leased)", conn.ID)
	}

	// A scoped key with no allowed connections is a configuration error.
	bad := &models.APIKey{ID: "key-bad", Key: "test-bad", IsActive: 1, Metadata: strptr(`{"scopes":["lease:exclusive"]}`)}
	if _, leaseErr := withExclusiveLeaseRequest(context.Background(), buildLeaseRequest(t, bad, owner, ""), bad); leaseErr == nil {
		t.Fatal("scoped key without allowed connections accepted")
	}

	// A scoped key may not lease a connection outside its allowlist.
	narrow := leaseScopedKey("key-narrow", "conn-b")
	ctx2, leaseErr := withExclusiveLeaseRequest(context.Background(), buildLeaseRequest(t, narrow, owner, ""), narrow)
	if leaseErr != nil {
		t.Fatal("narrow key refused")
	}
	_, _, err = handler.getBestConnectionWithContext(ctx2, "lease-test", "conn-a", nil, "")
	if err == nil || !strings.Contains(err.Error(), "allowed connections") {
		t.Fatalf("lease outside allowlist: %v, want a refusal", err)
	}
}

func strptr(s string) *string { return &s }
