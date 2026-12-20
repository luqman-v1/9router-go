package chat

import (
	"testing"
)

// InvalidateLiveCatalogPersisted must scope the KV purge to the named
// provider's connections (review round 4, major 3): deleting one provider's
// models must not wipe sibling providers' persisted catalogs.

func TestInvalidateLiveCatalogPersisted_ScopedToProvider(t *testing.T) {
	repo := newTestRepo(t)

	seed := func(connID, provider string) {
		t.Helper()
		if err := repo.SetKV("liveCatalogs", connID, `{"syncedAt":"2026-12-20T00:00:00Z","provider":"`+provider+`","models":[]}`); err != nil {
			t.Fatalf("seed kv %s: %v", connID, err)
		}
	}
	seed("conn-a", "prov-a")
	seed("conn-b", "prov-b")

	InvalidateLiveCatalogPersisted(repo, "prov-a")

	kv, err := repo.GetKVScope("liveCatalogs")
	if err != nil {
		t.Fatalf("kv scope: %v", err)
	}
	if _, ok := kv["conn-a"]; ok {
		t.Fatal("prov-a record must be purged")
	}
	if kv["conn-b"] == "" {
		t.Fatal("prov-b record must survive a prov-a purge")
	}

	// Empty provider purges everything (memory-purge parity).
	InvalidateLiveCatalogPersisted(repo, "")
	kv, err = repo.GetKVScope("liveCatalogs")
	if err != nil {
		t.Fatalf("kv scope after full purge: %v", err)
	}
	if len(kv) != 0 {
		t.Fatalf("full purge left %d records", len(kv))
	}
}
