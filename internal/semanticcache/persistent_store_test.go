package semanticcache

import (
	"context"
	"database/sql"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"9router/proxy/internal/translator"
)

func setupTestSQLite(t *testing.T) (*sql.DB, func()) {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}

	createSQL := `
CREATE TABLE IF NOT EXISTS semanticCacheEntries (
	key TEXT PRIMARY KEY,
	model TEXT NOT NULL,
	responseBody BLOB NOT NULL,
	contentType TEXT,
	storedAt TEXT NOT NULL,
	hitCount INTEGER DEFAULT 0,
	tokensSaved INTEGER DEFAULT 0,
	ttlMs INTEGER
);`
	if _, err := db.Exec(createSQL); err != nil {
		db.Close()
		t.Fatalf("create table: %v", err)
	}

	return db, func() { db.Close() }
}

func TestPersistentLRUStore_WriteThroughAndHydrate(t *testing.T) {
	db, cleanup := setupTestSQLite(t)
	defer cleanup()

	ctx := context.Background()
	store1 := NewPersistentStore(db, 10, 1*time.Hour)

	entry1 := Entry{
		Key:          "key-1",
		Model:        "gpt-4o",
		ResponseBody: []byte(`{"id":"chatcmpl-1"}`),
		ContentType:  "application/json",
		StoredAt:     time.Now(),
	}
	entry2 := Entry{
		Key:          "key-2",
		Model:        "claude-3-5",
		ResponseBody: []byte(`{"id":"chatcmpl-2"}`),
		ContentType:  "application/json",
		StoredAt:     time.Now(),
	}

	if err := store1.Put(ctx, "key-1", entry1); err != nil {
		t.Fatalf("put entry1: %v", err)
	}
	if err := store1.Put(ctx, "key-2", entry2); err != nil {
		t.Fatalf("put entry2: %v", err)
	}

	if store1.Len() != 2 {
		t.Errorf("store1.Len() = %d, want 2", store1.Len())
	}
	if store1.DBLen() != 2 {
		t.Errorf("store1.DBLen() = %d, want 2", store1.DBLen())
	}

	// Record hit
	store1.RecordHit(ctx, "key-1", 50)
	got, ok := store1.Get(ctx, "key-1")
	if !ok || got.HitCount != 1 || got.TokensSaved != 50 {
		t.Errorf("expected hit updated in RAM: %+v", got)
	}

	// Verify hit persisted to SQLite
	var dbHits, dbSaved int64
	_ = db.QueryRow(`SELECT hitCount, tokensSaved FROM semanticCacheEntries WHERE key = 'key-1'`).Scan(&dbHits, &dbSaved)
	if dbHits != 1 || dbSaved != 50 {
		t.Errorf("expected hit in DB: hits=%d, saved=%d", dbHits, dbSaved)
	}

	// Create new store instance on same DB -> must hydrate from disk
	store2 := NewPersistentStore(db, 10, 1*time.Hour)
	if store2.Len() != 2 {
		t.Errorf("hydrated store2.Len() = %d, want 2", store2.Len())
	}
	hydratedEntry, ok := store2.Get(ctx, "key-1")
	if !ok {
		t.Fatal("expected key-1 present in store2 after hydration")
	}
	if hydratedEntry.Model != "gpt-4o" || hydratedEntry.HitCount != 1 {
		t.Errorf("hydratedEntry = %+v, want gpt-4o with hitCount 1", hydratedEntry)
	}

	// Delete from store2 -> must delete in DB
	deleted := store2.Delete(ctx, "key-1")
	if !deleted {
		t.Fatal("expected Delete to return true")
	}
	if store2.DBLen() != 1 {
		t.Errorf("store2.DBLen() after delete = %d, want 1", store2.DBLen())
	}

	// Clear -> must clear DB
	store2.Clear()
	if store2.Len() != 0 || store2.DBLen() != 0 {
		t.Errorf("after Clear(): len=%d, dbLen=%d, want 0", store2.Len(), store2.DBLen())
	}
}

func TestPersistentLRUStore_Janitor(t *testing.T) {
	db, cleanup := setupTestSQLite(t)
	defer cleanup()

	ctx := context.Background()
	ttl := 20 * time.Millisecond
	store := &PersistentLRUStore{
		lru:         NewLRUStore(10, ttl),
		db:          db,
		ttl:         ttl,
		stopJanitor: make(chan struct{}),
	}

	// Insert entry that is already expired
	oldEntry := Entry{
		Key:          "expired-key",
		Model:        "gpt-4o",
		ResponseBody: []byte(`{}`),
		ContentType:  "application/json",
		StoredAt:     time.Now().Add(-50 * time.Millisecond),
	}
	if err := store.Put(ctx, "expired-key", oldEntry); err != nil {
		t.Fatalf("put oldEntry: %v", err)
	}

	// Start janitor with 10ms interval
	store.startJanitor(10 * time.Millisecond)
	defer store.Close()

	// Wait for janitor tick
	time.Sleep(30 * time.Millisecond)

	if store.DBLen() != 0 {
		t.Errorf("expected janitor to prune expired DB entries, got %d", store.DBLen())
	}
}

func TestPersistentLRUStore_InvalidateByModelAndPrefix_PrefixOnlyRealDB(t *testing.T) {
	db, cleanup := setupTestSQLite(t)
	defer cleanup()

	ctx := context.Background()
	store := NewPersistentStore(db, 10, 1*time.Hour)

	entries := []Entry{
		{Key: "prefixA-model1", Model: "model-1", ResponseBody: []byte(`{}`), ContentType: "application/json", StoredAt: time.Now()},
		{Key: "prefixA-model2", Model: "model-2", ResponseBody: []byte(`{}`), ContentType: "application/json", StoredAt: time.Now()},
		{Key: "prefixB-model1", Model: "model-1", ResponseBody: []byte(`{}`), ContentType: "application/json", StoredAt: time.Now()},
	}
	for _, e := range entries {
		if err := store.Put(ctx, e.Key, e); err != nil {
			t.Fatalf("put %q: %v", e.Key, err)
		}
	}

	if got := store.DBLen(); got != 3 {
		t.Fatalf("DBLen() = %d, want 3", got)
	}

	count := store.InvalidateByModelAndPrefix(ctx, "", "prefixA")
	if count != 2 {
		t.Errorf("invalidated = %d, want 2", count)
	}

	if got := store.Len(); got != 1 {
		t.Errorf("memory Len() = %d, want 1", got)
	}
	if got := store.DBLen(); got != 1 {
		t.Errorf("DBLen() = %d, want 1", got)
	}

	var dbKeys []string
	rows, err := db.QueryContext(ctx, `SELECT key FROM semanticCacheEntries`)
	if err != nil {
		t.Fatalf("query remaining rows: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			t.Fatalf("scan: %v", err)
		}
		dbKeys = append(dbKeys, k)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows iteration: %v", err)
	}
	if len(dbKeys) != 1 || dbKeys[0] != "prefixB-model1" {
		t.Errorf("DB rows = %v, want [prefixB-model1]", dbKeys)
	}

	store2 := NewPersistentStore(db, 10, 1*time.Hour)
	defer store2.Close()
	if _, ok := store2.Get(ctx, "prefixA-model1"); ok {
		t.Error("prefixA-model1 reappeared after hydration")
	}
	if _, ok := store2.Get(ctx, "prefixB-model1"); !ok {
		t.Error("prefixB-model1 missing after hydration")
	}
}

// The in-memory filter compares model names case-insensitively, so the
// SQLite delete has to as well: an operator asking the dashboard's spelling
// would otherwise see one removed while the disk row survives Hydrate and
// resurrects the invalidated entry on the next boot.
func TestPersistentLRUStore_InvalidateByModelAndPrefix_CaseInsensitiveRealDB(t *testing.T) {
	db, cleanup := setupTestSQLite(t)
	defer cleanup()

	ctx := context.Background()
	store := NewPersistentStore(db, 10, 1*time.Hour)
	defer store.Close()

	entries := []Entry{
		{Key: "caseA", Model: "GPT-4o", ResponseBody: []byte(`{}`), ContentType: "application/json", StoredAt: time.Now()},
		{Key: "caseB", Model: "gpt-4o-mini", ResponseBody: []byte(`{}`), ContentType: "application/json", StoredAt: time.Now()},
	}
	for _, e := range entries {
		if err := store.Put(ctx, e.Key, e); err != nil {
			t.Fatalf("put %q: %v", e.Key, err)
		}
	}

	if got := store.InvalidateByModelAndPrefix(ctx, "gpt-4o", ""); got != 1 {
		t.Fatalf("invalidated = %d, want 1", got)
	}
	if got := store.Len(); got != 1 {
		t.Errorf("memory Len() = %d, want 1", got)
	}
	if got := store.DBLen(); got != 1 {
		t.Errorf("DBLen() = %d, want 1", got)
	}

	store2 := NewPersistentStore(db, 10, 1*time.Hour)
	defer store2.Close()
	if _, ok := store2.Get(ctx, "caseA"); ok {
		t.Error("the invalidated case-mismatched row reappeared after hydration")
	}
	if _, ok := store2.Get(ctx, "caseB"); !ok {
		t.Error("the unrelated row disappeared")
	}
}

// TestPersistentLRUStore_HydrateSurfacesScanError pins that a row which cannot
// be read is reported rather than skipped. Hydrate used to ignore the Scan
// error and never read rows.Err(), so one corrupt row ended the loop early and
// returned nil: the gateway booted with whatever prefix had loaded and no
// indication that the rest of the cache was never read, which reads as a cache
// that simply misses a lot.
//
// A non-numeric hitCount is the deterministic trigger. The column is declared
// INTEGER, but SQLite's permissive affinity keeps a non-numeric string as TEXT,
// so the row is stored and only fails when it is scanned into an int64.
func TestPersistentLRUStore_HydrateSurfacesScanError(t *testing.T) {
	db, cleanup := setupTestSQLite(t)
	defer cleanup()

	ctx := context.Background()

	// A healthy row first, so hydration reads at least one entry before it
	// reaches the corrupt one.
	store := NewPersistentStore(db, 10, time.Hour)
	defer store.Close()
	if err := store.Put(ctx, "healthy", Entry{
		Key:          "healthy",
		Model:        "gpt-4o",
		ResponseBody: []byte(`{"id":"ok"}`),
		ContentType:  "application/json",
		StoredAt:     time.Now(),
	}); err != nil {
		t.Fatalf("put healthy entry: %v", err)
	}

	if _, err := db.Exec(`INSERT INTO semanticCacheEntries
		(key, model, responseBody, contentType, storedAt, hitCount, tokensSaved)
		VALUES ('corrupt', 'gpt-4o', x'7b7d', 'application/json', ?, 'not-a-number', 0)`,
		formatStoredAt(time.Now()),
	); err != nil {
		t.Fatalf("insert corrupt row: %v", err)
	}

	fresh := NewPersistentStore(db, 10, time.Hour)
	defer fresh.Close()
	if err := fresh.Hydrate(ctx); err == nil {
		t.Fatal("Hydrate() error = nil, want an error from the unreadable row; a nil error here means the cache silently dropped every entry after the corrupt one")
	}
}

// A per-entry TTL override (#2687) exists to stop exactly this: a client that
// narrowed its cache lifetime to 1m must not get the global 24h replay after
// the gateway reboots. The override rides the entry into SQLite and back out
// of Hydrate; the 2-minute age is baked into StoredAt so the test needs no
// sleep.
func TestPersistentLRUStore_PersistsEntryTTL(t *testing.T) {
	db, cleanup := setupTestSQLite(t)
	defer cleanup()

	ctx := context.Background()
	req := &translator.OpenAIRequest{
		Model:    "gpt-4o",
		Messages: []translator.OpenAIMessage{{Role: "user", Content: "hello"}},
	}
	key := BuildCacheKey("", req, nil, "")

	store1 := NewPersistentStore(db, 10, 24*time.Hour)
	if err := store1.Put(ctx, key, Entry{
		Key:          key,
		Model:        "gpt-4o",
		ResponseBody: []byte(`{"id":"chatcmpl-1"}`),
		ContentType:  "application/json",
		StoredAt:     time.Now().Add(-2 * time.Minute),
		TTL:          1 * time.Minute,
	}); err != nil {
		t.Fatalf("put: %v", err)
	}
	store1.Close()

	cache := New(Config{Enabled: true, TTL: 24 * time.Hour, MaxEntries: 10},
		NewPersistentStore(db, 10, 24*time.Hour))
	defer cache.Close()
	if _, _, hit := cache.Lookup(ctx, req); hit {
		t.Fatal("a 1-minute-TTL entry survived a restart and was served after 2 minutes; the persisted TTL never reached Lookup")
	}
}

// Rows written before the ttlMs column existed carry NULL and must keep the
// historical behaviour: rehydrated with a zero override, served until the
// global TTL.
func TestPersistentLRUStore_NullTTLHydratesAsGlobal(t *testing.T) {
	db, cleanup := setupTestSQLite(t)
	defer cleanup()

	ctx := context.Background()
	req := &translator.OpenAIRequest{
		Model:    "gpt-4o",
		Messages: []translator.OpenAIMessage{{Role: "user", Content: "hello"}},
	}
	key := BuildCacheKey("", req, nil, "")

	if _, err := db.Exec(`INSERT INTO semanticCacheEntries
		(key, model, responseBody, contentType, storedAt, hitCount, tokensSaved)
		VALUES (?, 'gpt-4o', x'7b7d', 'application/json', ?, 0, 0)`,
		key, formatStoredAt(time.Now()),
	); err != nil {
		t.Fatalf("seed legacy row: %v", err)
	}

	cache := New(Config{Enabled: true, TTL: 24 * time.Hour, MaxEntries: 10},
		NewPersistentStore(db, 10, 24*time.Hour))
	defer cache.Close()
	if _, _, hit := cache.Lookup(ctx, req); !hit {
		t.Fatal("a legacy NULL-TTL row must hydrate as global-TTL and keep hitting")
	}
}
