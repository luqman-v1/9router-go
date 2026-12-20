package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// #2810: the settings read-merge-write cycle was guarded only by the
// process-local settingsWriteMu, so two processes sharing one database read
// the same blob and each wrote back only its own keys — the other writer's
// keys were dropped. The cycle now runs inside one DB transaction that takes
// the write lock before the read, so the second writer re-reads after the
// first commits.
//
// The interleave is deterministic, not a timing race: the merge callback runs
// exactly between the first writer's read and its write, and in there a
// second "process" (a raw handle on the same database, bypassing the Go
// mutex) attempts to take the settings write lock — BEGIN IMMEDIATE on
// SQLite, LOCK TABLE on PostgreSQL, each with a bounded wait. On the fixed
// code that attempt is rejected, which is the serialization proof; on the
// unfixed code it lands, the second process completes a whole write cycle
// mid-flight, and the first writer's write-back then drops its key.
type secondWriteExecutor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// secondWriterProbe is the mid-flight attempt of the second process: take the
// settings write lock and, when it lands, complete the whole cycle. tookLock
// reports whether the lock was taken — on the fixed code it never is.
func secondWriterProbe(t *testing.T, db *sql.DB, engine Engine, ctx context.Context, key string) (tookLock bool, err error) {
	t.Helper()
	if engine == EnginePostgres {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return false, err
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.ExecContext(ctx, `LOCK TABLE settings IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return false, err
		}
		if err := writeSecondKey(tx, key); err != nil {
			return true, err
		}
		return true, tx.Commit()
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return false, err
	}
	if err := writeSecondKey(conn, key); err != nil {
		_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		return true, err
	}
	if _, err := conn.ExecContext(context.Background(), "COMMIT"); err != nil {
		return true, err
	}
	return true, nil
}

// secondWriterCycle is one whole write cycle of the second process after the
// first cycle committed: take the database write lock, read the blob, merge
// its key, write, commit. This is the shape every writer has after the fix.
func secondWriterCycle(t *testing.T, db *sql.DB, engine Engine, ctx context.Context, key string) error {
	t.Helper()
	if engine == EnginePostgres {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.ExecContext(ctx, `LOCK TABLE settings IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return err
		}
		if err := writeSecondKey(tx, key); err != nil {
			return err
		}
		return tx.Commit()
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	if err := writeSecondKey(conn, key); err != nil {
		_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		return err
	}
	if _, err := conn.ExecContext(context.Background(), "COMMIT"); err != nil {
		return err
	}
	return nil
}

// writeSecondKey finishes the second process's write on an executor that
// holds the write lock: read the blob, merge its key, write it back. The
// caller owns the transaction around it and the commit.
func writeSecondKey(w secondWriteExecutor, key string) error {
	var raw string
	err := w.QueryRowContext(context.Background(), `SELECT data FROM settings WHERE id = 1`).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	merged, err := mergeSettingsKey(raw, key)
	if err != nil {
		return err
	}
	if _, err := w.ExecContext(context.Background(),
		`INSERT INTO settings (id, data) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET data = excluded.data`,
		merged,
	); err != nil {
		return err
	}
	return nil
}

// mergeSettingsKey does the second process's merge: parse the blob it read,
// add its key, marshal. The two processes write different keys and each must
// keep the other's.
func mergeSettingsKey(raw, key string) (string, error) {
	existing := map[string]any{}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &existing); err != nil {
			return "", err
		}
	}
	existing[key] = map[string]any{"writer": key}
	b, err := json.Marshal(existing)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func TestUpdateSettingsCrossProcessWritesMerge(t *testing.T) {
	run := func(t *testing.T, r *Repo, second *sql.DB, engine Engine, probeCtx context.Context) {
		// The probe runs while the first writer's cycle is mid-flight (the
		// merge callback sits between its read and its write).
		tookLock := false
		if err := r.updateSettings(func(existing map[string]any) error {
			existing["providerStrategies"] = map[string]any{"writer": "first"}
			tookLock, _ = secondWriterProbe(t, second, engine, probeCtx, "comboStrategies")
			return nil
		}); err != nil {
			t.Fatalf("update settings: %v", err)
		}
		if tookLock {
			t.Fatal("a second process took the settings write lock while the first writer's read-merge-write was mid-flight: no database-level guard")
		}

		// After the first cycle committed, a guarded second writer must
		// re-read and keep the first writer's key.
		if err := secondWriterCycle(t, second, engine, context.Background(), "comboStrategies"); err != nil {
			t.Fatalf("second process cycle after commit: %v", err)
		}
		raw, err := r.GetSettingsRaw()
		if err != nil {
			t.Fatalf("read back: %v", err)
		}
		if _, ok := raw["providerStrategies"]; !ok {
			t.Errorf("providerStrategies was lost: %v", raw)
		}
		if _, ok := raw["comboStrategies"]; !ok {
			t.Errorf("comboStrategies written by the other process was lost: %v", raw)
		}
	}

	t.Run("sqlite", func(t *testing.T) {
		path := t.TempDir() + "/settings-rmw.sqlite"
		database, cleanup := openAt(t, path)
		defer cleanup()
		r := NewRepo(database)

		second, cleanup2 := openAt(t, path)
		defer cleanup2()

		run(t, r, second, EngineSQLite, context.Background())
	})

	t.Run("postgres", func(t *testing.T) {
		r := pgProbeRepo(t)
		second := pgProbeRepo(t)
		// The differential tests share one live server and one settings row:
		// save it and put it back when this test is done.
		var original string
		hadOriginal := true
		if err := r.db.QueryRow(`SELECT data FROM settings WHERE id = 1`).Scan(&original); err != nil {
			if !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("read original settings row: %v", err)
			}
			hadOriginal = false
		}
		pgProbeCleanup(t, r, `DELETE FROM settings WHERE id = 1`)
		t.Cleanup(func() {
			if hadOriginal {
				mustExec(t, r.db,
					`INSERT INTO settings (id, data) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET data = excluded.data`, original)
			}
		})

		probeCtx, cancelProbe := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancelProbe()
		run(t, r, second.db, EnginePostgres, probeCtx)
	})
}
