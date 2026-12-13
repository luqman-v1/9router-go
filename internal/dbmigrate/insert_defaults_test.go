package dbmigrate

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"reflect"
	"strconv"
	"testing"
)

// The importer must ask PostgreSQL for the column default when a JSONL record
// omits a key, and it must not emit a bind placeholder for that column. The
// placeholder is written before the existence check, so a missing key used to
// produce `$2DEFAULT` — one placeholder more than the argument list has, which
// PostgreSQL rejects instead of applying the default.
func TestInsertChunkSQLDefaults(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(strconv.FormatBool(legacy), func(t *testing.T) {
			capture := &captureDriver{}
			db := sql.OpenDB(captureConnector{capture})
			defer db.Close()
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()

			rows := []map[string]any{{"a": "one", "c": nil}, {"b": "two", "c": "three"}, {"a": "four"}}
			if err := insertChunk(context.Background(), tx, "items", []string{"a", "b", "c"}, rows, legacy); err != nil {
				t.Fatal(err)
			}

			want := `INSERT INTO "items" ("a", "b", "c") VALUES ($1, DEFAULT, $2), (DEFAULT, $3, $4), ($5, DEFAULT, DEFAULT) ON CONFLICT DO NOTHING`
			values := []any{"one", nil, "two", "three", "four"}
			if legacy {
				want = `INSERT INTO "items" ("a", "b", "c") VALUES ($1::jsonb, DEFAULT, $2::jsonb), (DEFAULT, $3::jsonb, $4::jsonb), ($5::jsonb, DEFAULT, DEFAULT) ON CONFLICT DO NOTHING`
				values = []any{`"one"`, `null`, `"two"`, `"three"`, `"four"`}
			}
			if capture.query != want {
				t.Errorf("SQL = %q, want %q", capture.query, want)
			}
			var got []any
			for _, arg := range capture.args {
				got = append(got, arg.Value)
			}
			if !reflect.DeepEqual(got, values) {
				t.Errorf("args = %#v, want %#v", got, values)
			}
		})
	}
}

type captureDriver struct {
	query string
	args  []driver.NamedValue
}
type captureConn struct{ capture *captureDriver }
type captureTx struct{}
type emptyRows struct{}

func (d *captureDriver) Open(string) (driver.Conn, error)  { return &captureConn{d}, nil }
func (c *captureConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (c *captureConn) Close() error                        { return nil }
func (c *captureConn) Begin() (driver.Tx, error)           { return captureTx{}, nil }
func (c *captureConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return emptyRows{}, nil
}
func (c *captureConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.capture.query, c.capture.args = query, args
	return driver.RowsAffected(1), nil
}
func (captureTx) Commit() error             { return nil }
func (captureTx) Rollback() error           { return nil }
func (emptyRows) Columns() []string         { return []string{"data_type"} }
func (emptyRows) Close() error              { return nil }
func (emptyRows) Next([]driver.Value) error { return io.EOF }

type captureConnector struct{ driver *captureDriver }

func (c captureConnector) Connect(context.Context) (driver.Conn, error) { return c.driver.Open("") }
func (c captureConnector) Driver() driver.Driver                        { return c.driver }
