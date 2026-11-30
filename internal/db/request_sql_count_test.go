package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	sqlite "modernc.org/sqlite"
)

// queryCountDriver counts how many times each SQL text reaches the driver, so
// a test can turn "was the row read once per request?" into an exact number.
// It sits directly under database/sql (no stmt cache), so every one-shot
// Query/Exec lands here exactly once per logical call.
type queryCountDriver struct {
	inner driver.Driver
	dsn   string
	mu    sync.Mutex
	count map[string]int
}

func newQueryCountDriver(dsn string) *queryCountDriver {
	return &queryCountDriver{inner: &sqlite.Driver{}, dsn: dsn, count: map[string]int{}}
}

func (d *queryCountDriver) Connect(context.Context) (driver.Conn, error) {
	c, err := d.inner.Open(d.dsn)
	if err != nil {
		return nil, err
	}
	return &queryCountConn{Conn: c, d: d}, nil
}

func (d *queryCountDriver) Driver() driver.Driver { return d.inner }

// countFor returns how many executed statements contain substr.
func (d *queryCountDriver) countFor(substr string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for q, c := range d.count {
		if strings.Contains(q, substr) {
			n += c
		}
	}
	return n
}

type queryCountConn struct {
	driver.Conn
	d *queryCountDriver
}

func (c *queryCountConn) record(query string) {
	c.d.mu.Lock()
	c.d.count[query]++
	c.d.mu.Unlock()
}

func (c *queryCountConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.record(query)
	if q, ok := c.Conn.(driver.QueryerContext); ok {
		return q.QueryContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

func (c *queryCountConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.record(query)
	if e, ok := c.Conn.(driver.ExecerContext); ok {
		return e.ExecContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

// openCountingRepo opens a schema-complete database through the counting
// driver and wraps it in a Repo.
func openCountingRepo(t *testing.T) (*Repo, *queryCountDriver) {
	t.Helper()
	cd := newQueryCountDriver(filepath.Join(t.TempDir(), "data.sqlite"))
	database := sql.OpenDB(cd)
	t.Cleanup(func() { database.Close() })
	if err := EnsureCoreSchema(database); err != nil {
		t.Fatalf("EnsureCoreSchema: %v", err)
	}
	return NewRepo(database), cd
}

// TestRequestSettingsHolderReadsRowOncePerRequest pins the whole /v1 chain's
// settings cost to one row read per request: the typed reader, the raw reader,
// the guardrail kill-switch and the rate-limit defaults all draw from the same
// holder, so together they must issue exactly one SELECT on the settings row.
func TestRequestSettingsHolderReadsRowOncePerRequest(t *testing.T) {
	r, cd := openCountingRepo(t)
	if err := r.UpdateSettingsRaw(map[string]any{
		"guardrailsEnabled": false,
		"rateLimitEnabled":  true,
		"defaultRpm":        42,
	}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	cd.count = map[string]int{} // ignore the seed write

	ctx := WithRequestSettings(context.Background())
	// Idempotent install: a second install must keep the same holder.
	if again := WithRequestSettings(ctx); again.Value(requestSettingsKey{}) != ctx.Value(requestSettingsKey{}) {
		t.Fatal("WithRequestSettings is not idempotent: the second install replaced the holder")
	}

	if s := r.SettingsForRequest(ctx); s == nil {
		t.Error("SettingsForRequest returned nil")
	}
	if raw, err := r.SettingsRawForRequest(ctx); err != nil || raw["defaultRpm"] == nil {
		t.Errorf("SettingsRawForRequest = %v, %v", raw, err)
	}
	if r.GuardrailsEnabledForRequest(ctx) {
		t.Error("GuardrailsEnabledForRequest = true, want false from the seeded row")
	}
	if d := r.RateLimitDefaultsForRequest(ctx); !d.Enabled || d.RPM != 42 {
		t.Errorf("RateLimitDefaultsForRequest = %+v, want Enabled with RPM 42", d)
	}

	if n := cd.countFor("FROM settings WHERE id = 1"); n != 1 {
		t.Errorf("settings row read %d times for one request across four readers, want 1", n)
	}

	// A context without a holder keeps the old behaviour: one read per call.
	if _, err := r.SettingsRawForRequest(context.Background()); err != nil {
		t.Fatalf("SettingsRawForRequest without holder: %v", err)
	}
	if n := cd.countFor("FROM settings WHERE id = 1"); n != 2 {
		t.Errorf("holder-less SettingsRawForRequest did not do its own read: count = %d, want 2", n)
	}
}

// TestRecordApiKeyUsageCoalescesWrites proves the auth hot path no longer pays
// one UPDATE per request: counts accumulate in memory, one flush carries the
// whole delta, and the persisted total is exact.
func TestRecordApiKeyUsageCoalescesWrites(t *testing.T) {
	r, cd := openCountingRepo(t)
	if err := r.CreateApiKey("k1", "sk-coalesce-test", "t", ""); err != nil {
		t.Fatalf("CreateApiKey: %v", err)
	}

	old := apiKeyUsageFlushInterval
	apiKeyUsageFlushInterval = time.Hour // nothing flushes on its own in this test
	t.Cleanup(func() { apiKeyUsageFlushInterval = old })

	const updateSQL = "UPDATE apiKeys SET lastUsedAt"
	cd.count = map[string]int{} // ignore setup writes

	for i := 0; i < 5; i++ {
		r.RecordApiKeyUsage("k1")
	}
	if n := cd.countFor(updateSQL); n != 0 {
		t.Fatalf("5 requests within the flush interval produced %d UPDATEs, want 0", n)
	}

	r.FlushApiKeyUsage("k1")
	if n := cd.countFor(updateSQL); n != 1 {
		t.Fatalf("explicit flush produced %d UPDATEs, want 1", n)
	}
	if got := usedCountOf(t, r, "k1"); got != 5 {
		t.Errorf("usedCount = %d after one flushed delta of 5, want 5", got)
	}

	// An elapsed interval flushes on the next record, adding the delta.
	apiKeyUsageFlushInterval = 0
	for i := 0; i < 3; i++ {
		r.RecordApiKeyUsage("k1")
	}
	if n := cd.countFor(updateSQL); n != 4 {
		t.Errorf("3 more records with an elapsed interval produced total %d UPDATEs, want 4", n)
	}
	if got := usedCountOf(t, r, "k1"); got != 8 {
		t.Errorf("usedCount = %d, want 8 (deltas are additive, never lost)", got)
	}

	// Deactivating a key flushes its pending count before the status flips.
	apiKeyUsageFlushInterval = time.Hour
	r.RecordApiKeyUsage("k1")
	r.RecordApiKeyUsage("k1")
	if err := r.SetApiKeyStatus("k1", false); err != nil {
		t.Fatalf("SetApiKeyStatus: %v", err)
	}
	if got := usedCountOf(t, r, "k1"); got != 10 {
		t.Errorf("usedCount = %d after deactivate flush, want 10", got)
	}

	// FlushAll lands everything pending (nothing pending now).
	r.RecordApiKeyUsage("k1")
	r.FlushAllApiKeyUsage()
	if got := usedCountOf(t, r, "k1"); got != 11 {
		t.Errorf("usedCount = %d after FlushAllApiKeyUsage, want 11", got)
	}
}

func usedCountOf(t *testing.T, r *Repo, id string) int {
	t.Helper()
	var used int
	var lastUsed sql.NullString
	if err := r.db.QueryRow(`SELECT COALESCE(usedCount, 0), lastUsedAt FROM apiKeys WHERE id = ?`, id).Scan(&used, &lastUsed); err != nil {
		t.Fatalf("read apiKeys: %v", err)
	}
	if !lastUsed.Valid || lastUsed.String == "" {
		t.Errorf("lastUsedAt is empty after a flushed count, want a timestamp")
	}
	return used
}
