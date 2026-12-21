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

	json "encoding/json/v2"

	sqlite "modernc.org/sqlite"
)

// gatedPoolDriver holds the first proxyPools UPDATE back until the test closes
// the gate, so a read-modify-write cycle can be pinned open across another
// writer's whole cycle. That interleaving — the second writer reads before the
// first writer writes — is the one an unserialised RMW loses fields in, and the
// one a database-level lock closes.
type gatedPoolDriver struct {
	inner driver.Driver
	dsn   string

	gate    chan struct{} // every proxyPools UPDATE waits here until closed
	selects chan struct{} // one send per proxyPools row SELECT, buffer 2

	mu         sync.Mutex
	gatedExecs int
}

func (d *gatedPoolDriver) Connect(context.Context) (driver.Conn, error) {
	c, err := d.inner.Open(d.dsn)
	if err != nil {
		return nil, err
	}
	return &gatedPoolConn{Conn: c, d: d}, nil
}

func (d *gatedPoolDriver) Driver() driver.Driver { return d.inner }

type gatedPoolConn struct {
	driver.Conn
	d *gatedPoolDriver
}

func (c *gatedPoolConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "FROM proxyPools WHERE id") {
		select {
		case c.d.selects <- struct{}{}:
		default:
		}
	}
	if q, ok := c.Conn.(driver.QueryerContext); ok {
		return q.QueryContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

func (c *gatedPoolConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if strings.HasPrefix(strings.TrimSpace(query), "UPDATE proxyPools") {
		c.d.mu.Lock()
		c.d.gatedExecs++
		c.d.mu.Unlock()
		<-c.d.gate
	}
	if e, ok := c.Conn.(driver.ExecerContext); ok {
		return e.ExecContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

// openGatedPoolRepo opens a one-table database through the gated driver. The
// writers only touch proxyPools, so no other table is needed. busy_timeout
// lets the two gated writers' UPDATEs serialise instead of failing with
// SQLITE_BUSY — the lost field, not a write error, is what the test asserts.
func openGatedPoolRepo(t *testing.T) (*Repo, *gatedPoolDriver) {
	t.Helper()
	gd := &gatedPoolDriver{
		inner:   &sqlite.Driver{},
		dsn:     "file:" + filepath.Join(t.TempDir(), "pools.sqlite") + "?_pragma=busy_timeout(10000)",
		gate:    make(chan struct{}),
		selects: make(chan struct{}, 2),
	}
	database := sql.OpenDB(gd)
	t.Cleanup(func() { database.Close() })
	if _, err := database.Exec(`CREATE TABLE proxyPools (
		id TEXT PRIMARY KEY,
		isActive INTEGER DEFAULT 1,
		testStatus TEXT,
		data TEXT NOT NULL,
		createdAt TEXT NOT NULL,
		updatedAt TEXT NOT NULL
	);`); err != nil {
		t.Fatalf("create proxyPools: %v", err)
	}
	return NewRepo(database), gd
}

// runTwoWriters pins the interleaving: writer B (started first) reads the row
// and is held inside its cycle with its UPDATE parked on the gate, then writer
// A reads the row B has not written yet, then both write. Under the fix, A
// cannot read until B's gated write commits, so the bounded wait for A's read
// expires and the gate is closed for B instead — no field is lost.
func runTwoWriters(t *testing.T, gd *gatedPoolDriver,
	writerB func() error, writerA func() error) {
	t.Helper()

	bDone := make(chan error, 1)
	go func() { bDone <- writerB() }()
	<-gd.selects // B has read the row

	// Hold B inside its cycle: wait until its UPDATE has reached the gate.
	deadline := time.Now().Add(2 * time.Second)
	for {
		gd.mu.Lock()
		gated := gd.gatedExecs
		gd.mu.Unlock()
		if gated > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Millisecond)
	}

	aDone := make(chan error, 1)
	go func() { aDone <- writerA() }()

	// Bounded: on the fixed code A blocks on the write lock behind B's gated
	// write, so this wait expires; on the unfixed code A's read lands at once.
	select {
	case <-gd.selects:
	case <-time.After(2 * time.Second):
	}
	close(gd.gate)

	if err := <-aDone; err != nil {
		t.Fatalf("writer A: %v", err)
	}
	if err := <-bDone; err != nil {
		t.Fatalf("writer B: %v", err)
	}
}

func readPoolBlob(t *testing.T, repo *Repo, id string) (map[string]any, int, string) {
	t.Helper()
	var data string
	var isActive any
	if err := repo.db.QueryRow(`SELECT data, isActive FROM proxyPools WHERE id = ?`, id).Scan(&data, &isActive); err != nil {
		t.Fatalf("read pool row: %v", err)
	}
	var blob map[string]any
	if err := json.Unmarshal([]byte(data), &blob); err != nil {
		t.Fatalf("parse pool data: %v", err)
	}
	return blob, scanBoolAsInt(isActive), data
}

// The pool test endpoint's status write and the operator's PUT both merge into
// the same JSON data blob. Neither write may erase the other's fields.
func TestProxyPoolStatusWriteKeepsOperatorFields(t *testing.T) {
	repo, gd := openGatedPoolRepo(t)
	created, err := repo.InsertProxyPool(ProxyPoolData{Name: "orig", ProxyURL: "http://172.17.0.1:8001", Type: "http"})
	if err != nil {
		t.Fatalf("insert pool: %v", err)
	}
	id := created["id"].(string)

	runTwoWriters(t, gd,
		func() error { return repo.SetProxyPoolStatus(id, "ok", 5) },
		func() error { return repo.UpdateProxyPool(id, map[string]any{"name": "operator"}) },
	)

	blob, _, _ := readPoolBlob(t, repo, id)
	if blob["name"] != "operator" {
		t.Errorf("data.name = %v, want \"operator\" (lost to the concurrent status write)", blob["name"])
	}
	if lat, _ := blob["latency"].(float64); lat != 5 {
		t.Errorf("data.latency = %v, want 5 (lost to the concurrent operator write)", blob["latency"])
	}
	if s, _ := blob["lastTestedAt"].(string); s == "" {
		t.Error("data.lastTestedAt empty: the status write was dropped")
	}
}

// The health check deactivates a dead pool and records the failure; the
// operator saves an unrelated field at the same time. The flip and the failure
// note must both survive the operator's write.
func TestProxyPoolHealthCheckIsActiveFlipSurvivesOperatorWrite(t *testing.T) {
	repo, gd := openGatedPoolRepo(t)
	created, err := repo.InsertProxyPool(ProxyPoolData{Name: "orig", ProxyURL: "http://172.17.0.1:8001", Type: "http"})
	if err != nil {
		t.Fatalf("insert pool: %v", err)
	}
	id := created["id"].(string)

	runTwoWriters(t, gd,
		func() error {
			return repo.UpdateProxyPool(id, map[string]any{"lastError": "connection refused", "isActive": false})
		},
		func() error { return repo.UpdateProxyPool(id, map[string]any{"name": "operator"}) },
	)

	blob, active, _ := readPoolBlob(t, repo, id)
	if blob["name"] != "operator" {
		t.Errorf("data.name = %v, want \"operator\" (lost to the concurrent health check write)", blob["name"])
	}
	if s, _ := blob["lastError"].(string); s != "connection refused" {
		t.Errorf("data.lastError = %v, want \"connection refused\" (lost to the concurrent operator write)", blob["lastError"])
	}
	if active != 0 {
		t.Errorf("isActive = %d, want 0: the health check's deactivation was reverted by the operator write", active)
	}
}
