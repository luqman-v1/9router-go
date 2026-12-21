package db

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// openPoolCountingRepo opens a one-table database through the counting driver,
// so "did this call read the row?" becomes an exact number. proxyPools is not
// part of coreSchema, so the test creates the table itself.
func openPoolCountingRepo(t *testing.T) (*Repo, *queryCountDriver) {
	t.Helper()
	cd := newQueryCountDriver(filepath.Join(t.TempDir(), "data.sqlite"))
	database := sql.OpenDB(cd)
	t.Cleanup(func() { database.Close() })
	if _, err := database.Exec(`CREATE TABLE IF NOT EXISTS proxyPools (
		id TEXT PRIMARY KEY,
		isActive INTEGER DEFAULT 1,
		testStatus TEXT,
		data TEXT NOT NULL,
		createdAt TEXT NOT NULL,
		updatedAt TEXT NOT NULL
	);`); err != nil {
		t.Fatalf("create proxyPools: %v", err)
	}
	return NewRepo(database), cd
}

// GetProxyPool runs on the request forwarding path, so a cache hit must cost
// no SQL at all. The invalidation discipline (every write path deletes the
// cache entry) is what makes cache-first safe: a hit can never be stale, and a
// deleted or rewritten pool always forces a fresh query.
func TestGetProxyPoolCacheHitPerformsNoSQL(t *testing.T) {
	repo, cd := openPoolCountingRepo(t)
	created, err := repo.InsertProxyPool(ProxyPoolData{Name: "p", ProxyURL: "http://172.17.0.1:8001", Type: "http"})
	if err != nil {
		t.Fatalf("insert pool: %v", err)
	}
	id := created["id"].(string)

	if _, err := repo.GetProxyPool(id); err != nil {
		t.Fatalf("first GetProxyPool: %v", err)
	}
	cd.count = map[string]int{}

	cached, err := repo.GetProxyPool(id)
	if err != nil {
		t.Fatalf("second GetProxyPool: %v", err)
	}
	if n := cd.countFor("FROM proxyPools WHERE id"); n != 0 {
		t.Errorf("cache-hit GetProxyPool read the row %d times, want 0", n)
	}
	if again, err := repo.GetProxyPool(id); err != nil || again != cached {
		t.Errorf("repeat call returned a different *ProxyPool pointer (err=%v)", err)
	}

	// A write invalidates: the next read hits the row exactly once and sees
	// the new value, not the cached pool.
	if err := repo.UpdateProxyPool(id, map[string]any{"name": "renamed"}); err != nil {
		t.Fatalf("update pool: %v", err)
	}
	cd.count = map[string]int{}
	fresh, err := repo.GetProxyPool(id)
	if err != nil {
		t.Fatalf("GetProxyPool after update: %v", err)
	}
	if fresh.Name != "renamed" {
		t.Errorf("GetProxyPool after update returned name %q, want %q", fresh.Name, "renamed")
	}
	if n := cd.countFor("FROM proxyPools WHERE id"); n != 1 {
		t.Errorf("GetProxyPool after a write queried %d times, want 1", n)
	}

	// Deletion must also force the fresh query — the cached pointer for a
	// deleted pool must never be served.
	if err := repo.DeleteProxyPool(id); err != nil {
		t.Fatalf("delete pool: %v", err)
	}
	cd.count = map[string]int{}
	if _, err := repo.GetProxyPool(id); err == nil {
		t.Error("GetProxyPool served a deleted pool")
	}
	if n := cd.countFor("FROM proxyPools WHERE id"); n != 1 {
		t.Errorf("GetProxyPool after DeleteProxyPool queried %d times, want 1", n)
	}
}
