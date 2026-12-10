package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	sqlite "modernc.org/sqlite"
)

// boolBindCase is one production write that lands a Go bool in a column
// PostgreSQL declares BOOLEAN. Both tests below run this table: the always-on
// SQLite test asserts the placeholder receives a bool, and the differential
// test asserts both engines store the same truth value.
//
// A stored value read cannot tell a bound true from a bound 1: SQLite stores 1
// for both, and PostgreSQL is the engine that rejects the integer
// (SQLSTATE 42804 / "unable to encode 1 into binary format for bool (OID 16)").
// That is why the SQLite-side assertion has to read the bind itself.
type boolBindCase struct {
	name   string
	stmt   string // substring of the statement that must bind the bool
	table  string
	column string
	want   bool
	// write performs the production write and returns the id of the row it
	// landed, which is not always the id it was handed (InsertProxyPool
	// generates one).
	write func(t *testing.T, r *Repo, id string) string
}

func boolBindCases() []boolBindCase {
	ctx := context.Background()
	return []boolBindCase{
		{
			name: "CreateProviderConnection", stmt: "INSERT INTO providerConnections",
			table: "providerConnections", column: "isActive", want: true,
			write: func(t *testing.T, r *Repo, id string) string {
				if err := r.CreateProviderConnection(ctx, id, "openai", "apikey", "conn", "sk-"+id); err != nil {
					t.Fatalf("CreateProviderConnection: %v", err)
				}
				return id
			},
		},
		{
			name: "CreateProviderConnectionFull", stmt: "INSERT INTO providerConnections",
			table: "providerConnections", column: "isActive", want: true,
			write: func(t *testing.T, r *Repo, id string) string {
				priority := 2
				if err := r.CreateProviderConnectionFull(ctx, id, "openai", "apikey", "conn", &priority, `{"apiKey":"x"}`); err != nil {
					t.Fatalf("CreateProviderConnectionFull: %v", err)
				}
				return id
			},
		},
		{
			name: "UpdateProviderConnection", stmt: "UPDATE providerConnections SET name",
			table: "providerConnections", column: "isActive", want: false,
			write: func(t *testing.T, r *Repo, id string) string {
				if err := r.CreateProviderConnection(ctx, id, "openai", "apikey", "conn", "sk-"+id); err != nil {
					t.Fatalf("create: %v", err)
				}
				if err := r.UpdateProviderConnection(id, "renamed", nil, false, `{"apiKey":"x"}`); err != nil {
					t.Fatalf("UpdateProviderConnection: %v", err)
				}
				return id
			},
		},
		{
			name: "SetConnectionStatus", stmt: "UPDATE providerConnections SET isActive",
			table: "providerConnections", column: "isActive", want: false,
			write: func(t *testing.T, r *Repo, id string) string {
				if err := r.CreateProviderConnection(ctx, id, "openai", "apikey", "conn", "sk-"+id); err != nil {
					t.Fatalf("create: %v", err)
				}
				if err := r.SetConnectionStatus(id, false); err != nil {
					t.Fatalf("SetConnectionStatus: %v", err)
				}
				return id
			},
		},
		{
			name: "CreateApiKey", stmt: "INSERT INTO apiKeys",
			table: "apiKeys", column: "isActive", want: true,
			write: func(t *testing.T, r *Repo, id string) string {
				if err := r.CreateApiKey(id, "sk-"+id, "key", "machine"); err != nil {
					t.Fatalf("CreateApiKey: %v", err)
				}
				return id
			},
		},
		{
			name: "SetApiKeyStatus", stmt: "UPDATE apiKeys SET isActive",
			table: "apiKeys", column: "isActive", want: false,
			write: func(t *testing.T, r *Repo, id string) string {
				if err := r.CreateApiKey(id, "sk-"+id, "key", "machine"); err != nil {
					t.Fatalf("create: %v", err)
				}
				if err := r.SetApiKeyStatus(id, false); err != nil {
					t.Fatalf("SetApiKeyStatus: %v", err)
				}
				return id
			},
		},
		{
			name: "InsertProxyPool", stmt: "INSERT INTO proxyPools",
			table: "proxyPools", column: "isActive", want: false,
			write: func(t *testing.T, r *Repo, id string) string {
				inactive := false
				pool := ProxyPoolData{
					Name:     "pool-" + id,
					ProxyURL: "http://127.0.0.1:1",
					Type:     "http",
					IsActive: &inactive,
				}
				created, err := r.InsertProxyPool(pool)
				if err != nil {
					t.Fatalf("InsertProxyPool: %v", err)
				}
				rowID, _ := created["id"].(string)
				return rowID
			},
		},
		{
			name: "CreatePlan", stmt: "INSERT INTO plans",
			table: "plans", column: "hard_cutoff", want: false,
			write: func(t *testing.T, r *Repo, id string) string {
				if err := r.CreatePlan(Plan{ID: id, TenantID: "default", Name: "plan", Period: PlanPeriodMonthly}); err != nil {
					t.Fatalf("CreatePlan: %v", err)
				}
				return id
			},
		},
		{
			name: "UpdatePlan", stmt: "UPDATE plans SET name",
			table: "plans", column: "hard_cutoff", want: false,
			write: func(t *testing.T, r *Repo, id string) string {
				if err := r.CreatePlan(Plan{ID: id, TenantID: "default", Name: "plan", Period: PlanPeriodMonthly, HardCutoff: true}); err != nil {
					t.Fatalf("create: %v", err)
				}
				plan, err := r.GetPlan(id)
				if err != nil {
					t.Fatalf("GetPlan: %v", err)
				}
				plan.HardCutoff = false
				if err := r.UpdatePlan(plan); err != nil {
					t.Fatalf("UpdatePlan: %v", err)
				}
				return id
			},
		},
	}
}

// boolBindID names the row one case writes, so repeated runs on a shared
// PostgreSQL database do not collide with each other.
func boolBindID(name string) string {
	return "boolbind-" + strings.ToLower(strings.ReplaceAll(name, " ", "-"))
}

// storedBool normalizes a BOOLEAN column read through any: PostgreSQL hands
// back a bool, SQLite an int64.
func storedBool(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case int64:
		return t != 0
	case int:
		return t != 0
	case float64:
		return t != 0
	}
	return false
}

// assertBoolColumnStored reads the boolean column back and fails when the
// engine did not store the value the caller wrote.
func assertBoolColumnStored(t *testing.T, r *Repo, table, column, id string, want bool) {
	t.Helper()
	var stored any
	query := `SELECT ` + column + ` FROM ` + table + ` WHERE id = ?`
	if err := r.db.QueryRow(query, id).Scan(&stored); err != nil {
		t.Fatalf("read back %s.%s: %v", table, column, err)
	}
	if got := storedBool(stored); got != want {
		t.Errorf("%s.%s = %v (%T), want %v", table, column, got, stored, want)
	}
}

func deleteBoolBindRow(t *testing.T, r *Repo, table, id string) {
	t.Helper()
	if _, err := r.db.Exec(`DELETE FROM `+table+` WHERE id = ?`, id); err != nil {
		t.Logf("cleanup %s %s: %v", table, id, err)
	}
}

// TestBoolColumnBindingsAreBoolOnSQLite is the always-on regression test: it
// asserts every one of the statements named in boolBindCases hands the driver
// a Go bool for the boolean column, and that SQLite still stores the value.
func TestBoolColumnBindingsAreBoolOnSQLite(t *testing.T) {
	for _, tc := range boolBindCases() {
		t.Run(tc.name, func(t *testing.T) {
			repo, rec := openRecordingSQLite(t)
			id := boolBindID(tc.name)
			rowID := tc.write(t, repo, id)

			call, ok := rec.last(tc.stmt)
			if !ok {
				t.Fatalf("no recorded statement matching %q", tc.stmt)
			}
			bools := 0
			for _, arg := range call.args {
				if _, isBool := arg.(bool); isBool {
					bools++
				}
			}
			if bools != 1 {
				t.Errorf("%q bound %d bool args, want exactly 1: args = %v", tc.stmt, bools, call.args)
			}
			assertBoolColumnStored(t, repo, tc.table, tc.column, rowID, tc.want)
		})
	}
}

// TestBoolColumnBindsPGDifferential is the §4.H.4 differential test: the same
// production writes run on SQLite and on PostgreSQL 16 and both engines must
// store the same truth value. Skipped without TEST_PG_DSN so runners without a
// database stay green; no repo test exercised the PG path before this one.
func TestBoolColumnBindsPGDifferential(t *testing.T) {
	pgDSN := os.Getenv("TEST_PG_DSN")
	if pgDSN == "" {
		t.Skip("TEST_PG_DSN not set; skipping PG differential")
	}
	for _, tc := range boolBindCases() {
		t.Run(tc.name+"/sqlite", func(t *testing.T) {
			repo := openEphemeralSchemaDB(t)
			id := boolBindID(tc.name)
			rowID := tc.write(t, repo, id)
			assertBoolColumnStored(t, repo, tc.table, tc.column, rowID, tc.want)
		})
		t.Run(tc.name+"/postgres", func(t *testing.T) {
			conn, err := OpenDatabase(pgDSN)
			if err != nil {
				t.Fatalf("open pg: %v", err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			if err := EnsureCoreSchema(conn); err != nil {
				t.Fatalf("pg schema: %v", err)
			}
			repo := NewRepo(conn)
			id := boolBindID(tc.name)
			rowID := tc.write(t, repo, id)
			t.Cleanup(func() { deleteBoolBindRow(t, repo, tc.table, rowID) })
			assertBoolColumnStored(t, repo, tc.table, tc.column, rowID, tc.want)
		})
	}
}

// recordedExec is one statement the recorder saw.
type recordedExec struct {
	query string
	args  []driver.Value
}

// boolBindRecorder keeps the args of every Exec a Repo issues.
type boolBindRecorder struct {
	mu    sync.Mutex
	calls []recordedExec
}

func (r *boolBindRecorder) record(query string, args []driver.Value) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, recordedExec{query: query, args: args})
}

// last returns the most recent recorded statement whose SQL contains sub.
func (r *boolBindRecorder) last(sub string) (recordedExec, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.calls) - 1; i >= 0; i-- {
		if strings.Contains(r.calls[i].query, sub) {
			return r.calls[i], true
		}
	}
	return recordedExec{}, false
}

// recordingConnector wraps the real SQLite connector so the recorder sees every
// Exec without changing what the database does (the same wrapper shape
// stmtCacheConnector uses).
type recordingConnector struct {
	inner driver.Connector
	rec   *boolBindRecorder
}

func (c *recordingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &recordingConn{conn: conn, rec: c.rec}, nil
}

func (c *recordingConnector) Driver() driver.Driver { return c.inner.Driver() }

type recordingConn struct {
	conn driver.Conn
	rec  *boolBindRecorder
}

func (c *recordingConn) Prepare(query string) (driver.Stmt, error) { return c.conn.Prepare(query) }

func (c *recordingConn) Close() error { return c.conn.Close() }

//nolint:staticcheck
func (c *recordingConn) Begin() (driver.Tx, error) { return c.conn.Begin() }

// ExecContext is the only path database/sql uses against this driver: the
// wrapped stmtCacheConn implements ExecerContext, so there is no deprecated
// fallback to carry.
func (c *recordingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.rec.record(query, namedToValues(args))
	ec, ok := c.conn.(driver.ExecerContext)
	if !ok {
		return nil, fmt.Errorf("recording connector: %T does not implement driver.ExecerContext", c.conn)
	}
	return ec.ExecContext(ctx, query, args)
}

// openRecordingSQLite opens a real SQLite database whose every Exec is
// recorded, schema included.
func openRecordingSQLite(t *testing.T) (*Repo, *boolBindRecorder) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "boolbinds.sqlite")
	rec := &boolBindRecorder{}
	conn := sql.OpenDB(&recordingConnector{
		inner: &stmtCacheConnector{inner: &sqlite.Driver{}, dsn: sqliteDSN(path)},
		rec:   rec,
	})
	t.Cleanup(func() { _ = conn.Close() })
	if err := EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema: %v", err)
	}
	return NewRepo(conn), rec
}
