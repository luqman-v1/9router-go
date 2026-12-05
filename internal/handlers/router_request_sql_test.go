package handlers

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	sqlite "modernc.org/sqlite"

	"9router/proxy/internal/db"
	"9router/proxy/internal/guardrails"
	"9router/proxy/internal/middleware"
)

// sqlCountDriver counts executed statements containing a substring, so a test
// can assert exactly how much SQLite work one request costs. It sits directly
// under database/sql (no stmt cache), so each logical call lands here once.
type sqlCountDriver struct {
	inner driver.Driver
	dsn   string
	mu    sync.Mutex
	count map[string]int
}

func (d *sqlCountDriver) Connect(context.Context) (driver.Conn, error) {
	c, err := d.inner.Open(d.dsn)
	if err != nil {
		return nil, err
	}
	return &sqlCountConn{Conn: c, d: d}, nil
}

func (d *sqlCountDriver) Driver() driver.Driver { return d.inner }

func (d *sqlCountDriver) countFor(substr string) int {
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

func (d *sqlCountDriver) reset() {
	d.mu.Lock()
	d.count = map[string]int{}
	d.mu.Unlock()
}

type sqlCountConn struct {
	driver.Conn
	d *sqlCountDriver
}

func (c *sqlCountConn) record(query string) {
	c.d.mu.Lock()
	c.d.count[query]++
	c.d.mu.Unlock()
}

func (c *sqlCountConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.record(query)
	if q, ok := c.Conn.(driver.QueryerContext); ok {
		return q.QueryContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

func (c *sqlCountConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.record(query)
	if e, ok := c.Conn.(driver.ExecerContext); ok {
		return e.ExecContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

// TestV1ChainReadsSettingsOnceAndSkipsPerRequestKeyWrite drives one request
// through the same middleware stack router.go mounts (holders, RequireApiKey,
// RequireRateLimit, guardrails.Inbound) and counts the SQLite work: one
// settings-row read for the whole chain, one guardrail policy read per request
// (#1840 answers the whole scope chain from a single bulk statement instead of
// one SELECT per link), and zero apiKeys usage UPDATEs inside the flush interval.
func TestV1ChainReadsSettingsOnceAndSkipsPerRequestKeyWrite(t *testing.T) {
	cd := &sqlCountDriver{inner: &sqlite.Driver{}, dsn: filepath.Join(t.TempDir(), "data.sqlite"), count: map[string]int{}}
	conn := sql.OpenDB(cd)
	t.Cleanup(func() { conn.Close() })
	if err := db.EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema: %v", err)
	}
	repo := db.NewRepo(conn)
	if _, err := conn.Exec(`INSERT INTO apiKeys (id, key, name, machineId, isActive, createdAt) VALUES
		('k1', 'sk-chain-test', 't', 'm', 1, '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("seed apiKeys: %v", err)
	}

	window := time.Duration(repo.GetRateLimitDefaults().WindowSeconds) * time.Second
	cd.reset() // ignore setup statements
	rl := middleware.NewRateLimiter(window)
	defaults := func(ctx context.Context) middleware.Limits {
		d := repo.RateLimitDefaultsForRequest(ctx)
		if !d.Enabled {
			return middleware.Limits{}
		}
		return middleware.Limits{RPM: d.RPM, TPM: d.TPM, Concurrency: d.Concurrency}
	}
	store := guardrails.NewStore(repo.RawDB())
	sw := guardrails.Switch(func(ctx context.Context) bool { return repo.GuardrailsEnabledForRequest(ctx) })

	r := chi.NewRouter()
	r.Group(func(r chi.Router) {
		// Same holder install as router.go.
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ctx := db.WithRequestSettings(r.Context())
				ctx = guardrails.WithResolveMemo(ctx)
				next.ServeHTTP(w, r.WithContext(ctx))
			})
		})
		r.Use(middleware.RequireApiKey(repo))
		r.Use(middleware.RequireRateLimit(rl, defaults, repo))
		r.Use(guardrails.Inbound(store, guardrailAudit(repo), sw))
		r.Post("/v1/chat/completions", func(w http.ResponseWriter, req *http.Request) {
			w.WriteHeader(http.StatusOK)
		})
	})

	// Fire several requests: each is one request, and none may pay a settings
	// re-read or a key-usage write.
	for i := range 3 {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
			strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer sk-chain-test")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		before := cd.countFor("FROM guardrail_policies")
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d: status = %d, want 200 (body %s)", i, rec.Code, rec.Body.String())
		}
		// One statement answers the whole scope chain. A per-scope regression
		// shows up here as one query per link in the chain, not as one.
		if n := cd.countFor("FROM guardrail_policies") - before; n != 1 {
			t.Errorf("request %d ran %d guardrail policy queries, want 1 (one bulk read answers the scope chain)", i, n)
		}
	}

	if n := cd.countFor("FROM settings WHERE id = 1"); n != 3 {
		t.Errorf("3 requests read the settings row %d times, want 3 (one per request)", n)
	}
	if n := cd.countFor("FROM guardrail_policies"); n != 3 {
		t.Errorf("3 requests ran %d guardrail policy queries, want 3 (one bulk read per request, memoized)", n)
	}
	if n := cd.countFor("UPDATE apiKeys SET lastUsedAt"); n != 0 {
		t.Errorf("3 authenticated requests produced %d usage UPDATEs, want 0 inside the flush interval", n)
	}

	// One flush carries all three counts.
	repo.FlushAllApiKeyUsage()
	if n := cd.countFor("UPDATE apiKeys SET lastUsedAt"); n != 1 {
		t.Errorf("flush after 3 requests produced %d UPDATEs, want 1", n)
	}
	var used int
	if err := conn.QueryRow(`SELECT COALESCE(usedCount,0) FROM apiKeys WHERE id = 'k1'`).Scan(&used); err != nil {
		t.Fatalf("read usedCount: %v", err)
	}
	if used != 3 {
		t.Errorf("usedCount = %d, want 3 (deltas additive)", used)
	}
}
