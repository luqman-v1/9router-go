package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// ConnectionImport keeps the duplicate snapshot and its inserts in the same
// transaction. Only successfully committed rows may be reported as created.
// fn must write only through the ConnectionImport: pool-based writes would
// run outside (and on SQLite block against) the import transaction.
type ConnectionImport struct {
	repo  *Repo
	conn  *sql.Conn
	fatal error
}

func (r *Repo) WithConnectionImport(ctx context.Context, fn func(*ConnectionImport) error) error {
	conn, err := r.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	// Take the writer lock before reading the duplicate snapshot, even when
	// the provider has no rows yet. Readers can still use the old snapshot.
	postgres := r.Engine() == EnginePostgres
	begin := "BEGIN IMMEDIATE"
	if postgres {
		begin = "BEGIN"
	}
	if _, err := conn.ExecContext(ctx, begin); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	if postgres {
		if _, err := conn.ExecContext(ctx, `LOCK TABLE providerConnections IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return err
		}
	}
	batch := &ConnectionImport{repo: r, conn: conn}
	if err := fn(batch); err != nil {
		return err
	}
	if batch.fatal != nil {
		return batch.fatal
	}
	_, err = conn.ExecContext(ctx, "COMMIT")
	committed = err == nil
	return err
}

// Existing reads sealed slots with their rows, never through a second pool
// connection. The provider index also covers aliases supplied by the caller.
// visit must be a pure collector: rows are still open on the pinned
// connection, so it must not issue database calls of its own.
func (b *ConnectionImport) Existing(ctx context.Context, providers []string, visit func(provider, authType, name string, priority int, data map[string]any)) error {
	if len(providers) == 0 {
		return nil
	}
	args := make([]any, len(providers))
	for i, provider := range providers {
		args[i] = provider
	}
	params := strings.Repeat("?,", len(args)-1) + "?"
	rows, err := b.conn.QueryContext(ctx, `SELECT provider, authType, COALESCE(name, ''), COALESCE(priority, 0), data,
		COALESCE(secretWrappedDEK, ''), COALESCE(secretCiphertext, ''), COALESCE(tokenWrappedDEK, ''), COALESCE(tokenCiphertext, '')
		FROM providerConnections WHERE provider IN (`+params+`)`, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var provider, authType, name, data string
		var priority int
		var sealed [4]string
		if err := rows.Scan(&provider, &authType, &name, &priority, &data, &sealed[0], &sealed[1], &sealed[2], &sealed[3]); err != nil {
			return err
		}
		fields, err := b.identityFields(data, sealed)
		if err != nil {
			return err
		}
		visit(provider, authType, name, priority, fields)
	}
	return rows.Err()
}

// Import only needs the identity fields, not refresh tokens or nested secrets.
// Unlike the best-effort display path, fail closed on unreadable credentials.
func (b *ConnectionImport) identityFields(data string, sealed [4]string) (map[string]any, error) {
	fields, _ := decodeObject(data)
	for i := 0; i < len(sealed); i += 2 {
		if sealed[i] == "" && sealed[i+1] == "" {
			continue
		}
		if sealed[i] == "" || sealed[i+1] == "" {
			return nil, errors.New("incomplete sealed connection")
		}
		plain, err := b.repo.Vault().Open(sealed[i], sealed[i+1])
		if err != nil {
			return nil, err
		}
		payload, ok := decodeObject(plain)
		if !ok || fields == nil {
			return nil, errors.New("invalid sealed connection")
		}
		for _, key := range []string{"apiKey", "accessToken", "authToken"} {
			if value, ok := payload[key]; ok {
				fields[key] = value
			}
		}
	}
	return fields, nil
}

// InsertAPIKey seals before the single INSERT. A rejected row must not abort
// the rest of the import on PostgreSQL, where a statement error poisons a tx.
func (b *ConnectionImport) InsertAPIKey(ctx context.Context, id, provider, name string, priority int, data string) error {
	if b.fatal != nil {
		return b.fatal
	}
	prepared, err := b.repo.prepareConnectionSeal(id, data, false)
	if err != nil {
		return err
	}
	pair := prepared.sealedPair
	if _, b.fatal = b.conn.ExecContext(ctx, "SAVEPOINT connection_row"); b.fatal != nil {
		return b.fatal
	}
	now := nowUTC()
	result, err := b.conn.ExecContext(ctx, `INSERT INTO providerConnections
		(id, provider, authType, name, priority, isActive, data, createdAt, updatedAt, `+sealedColumns+`)
		VALUES (?, ?, 'apikey', ?, ?, TRUE, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, provider, name, priority, prepared.data, now, now, pair[0], pair[1], pair[2], pair[3], pair[4], pair[5])
	if err == nil {
		if n, countErr := result.RowsAffected(); countErr != nil || n != 1 {
			err = errors.New("connection not inserted")
		}
	}
	if err != nil {
		if _, b.fatal = b.conn.ExecContext(ctx, "ROLLBACK TO SAVEPOINT connection_row"); b.fatal != nil {
			return b.fatal
		}
	}
	if _, b.fatal = b.conn.ExecContext(ctx, "RELEASE SAVEPOINT connection_row"); b.fatal != nil {
		return b.fatal
	}
	return err
}
