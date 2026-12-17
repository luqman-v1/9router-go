package db

import (
	"context"
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"strings"

	"9router/proxy/internal/models"
)

// providerConnectionColumns is the single column list every connection read
// selects, so a schema addition lands in one place instead of three literals
// that have to stay in step by hand. The expiry registry columns (issue
// #2679) ride the same EnsureAdditiveColumns pass as lastUsedAt, so a
// database that has one has the others.
const providerConnectionColumns = `id, provider, authType, name, email, priority, isActive, data, lastUsedAt, consecutiveUseCount, createdAt, updatedAt, expiresAt, expiryType, alertDays, lastChecked, note`

// connectionSortOrder mirrors the JavaScript ordering: rows with no priority sort
// last, ties break on the most recently updated row.
const connectionSortOrder = `ORDER BY CASE WHEN priority IS NULL THEN 999999 ELSE priority END ASC, updatedAt DESC`

// scanConnection fills a connection from a row shaped like
// providerConnectionColumns. Both *sql.Row and *sql.Rows satisfy it, so the
// single-row and list readers cannot drift apart in column order.
func scanConnection(scan func(dest ...any) error, conn *models.ProviderConnection) error {
	var isActive any
	var expiresAtVal, expiryTypeVal, lastCheckedVal, noteVal sql.NullString
	var alertDaysVal sql.NullInt64
	err := scan(
		&conn.ID, &conn.Provider, &conn.AuthType, &conn.Name, &conn.Email,
		&conn.Priority, &isActive, &conn.Data, &conn.LastUsedAt, &conn.ConsecutiveUseCount,
		&conn.CreatedAt, &conn.UpdatedAt,
		&expiresAtVal, &expiryTypeVal, &alertDaysVal, &lastCheckedVal, &noteVal,
	)
	if err != nil {
		return err
	}
	switch v := isActive.(type) {
	case bool:
		if v {
			conn.IsActive = 1
		} else {
			conn.IsActive = 0
		}
	case int64:
		conn.IsActive = int(v)
	case float64:
		conn.IsActive = int(v)
	case nil:
		conn.IsActive = 0
	}
	applyConnectionExpiryScan(conn, expiresAtVal, expiryTypeVal, alertDaysVal, lastCheckedVal, noteVal)
	return nil
}

// applyConnectionExpiryScan moves the expiry registry columns onto the model.
// An empty string is the column default for "nothing tracked", which stays
// unset on the model so JSON reads it as absent — the unknown status, never
// a faked date.
func applyConnectionExpiryScan(conn *models.ProviderConnection, expiresAtVal, expiryTypeVal sql.NullString, alertDaysVal sql.NullInt64, lastCheckedVal, noteVal sql.NullString) {
	if expiresAtVal.Valid && expiresAtVal.String != "" {
		conn.ExpiresAt = &expiresAtVal.String
	}
	if expiryTypeVal.Valid {
		conn.ExpiryType = expiryTypeVal.String
	}
	if alertDaysVal.Valid {
		days := int(alertDaysVal.Int64)
		conn.AlertDays = &days
	}
	if lastCheckedVal.Valid && lastCheckedVal.String != "" {
		conn.LastChecked = &lastCheckedVal.String
	}
	if noteVal.Valid && noteVal.String != "" {
		conn.Note = &noteVal.String
	}
}

// CreateProviderConnection inserts a new provider connection carrying just an
// API key, the shape OAuth imports and CLI provisioning use.
func (r *Repo) CreateProviderConnection(ctx context.Context, id, provider, authType, name string, apiKey string) error {
	data, err := json.Marshal(map[string]string{"apiKey": apiKey})
	if err != nil {
		return fmt.Errorf("marshal provider connection data: %w", err)
	}
	now := nowUTC()
	if _, err = r.db.ExecContext(ctx,
		`INSERT INTO providerConnections (id, provider, authType, name, isActive, data, createdAt, updatedAt) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		id, provider, authType, name, true, string(data), now, now,
	); err != nil {
		return fmt.Errorf("create provider connection: %w", err)
	}
	// Seal after the insert: the sealed columns are written with one UPDATE per
	// slot, which needs the row to exist.
	sealed, err := r.sealOnWrite(ctx, id, string(data))
	if err != nil {
		return err
	}
	if sealed != string(data) {
		if _, err = r.db.ExecContext(ctx, `UPDATE providerConnections SET data = ? WHERE id = ?`, sealed, id); err != nil {
			return fmt.Errorf("create provider connection: redact data: %w", err)
		}
	}
	return nil
}

// CreateProviderConnectionFull inserts a provider connection with an explicit
// priority and a full data payload (apiKey + providerSpecificData + testStatus
// + proxyPoolId, as the dashboard add-key modal sends them). A nil priority
// falls back to max(existing priority for the provider) + 1, matching upstream
// connectionsRepo when the caller omits priority.
func (r *Repo) CreateProviderConnectionFull(ctx context.Context, id, provider, authType, name string, priority *int, dataJSON string) error {
	if dataJSON == "" {
		dataJSON = "{}"
	}
	priorityVal := 1
	if priority != nil {
		priorityVal = *priority
	} else if next, err := r.NextConnectionPriority(ctx, provider); err == nil && next > 0 {
		priorityVal = next
	}
	now := nowUTC()
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, provider, authType, name, priorityVal, true, dataJSON, now, now,
	)
	if err != nil {
		return fmt.Errorf("create provider connection: %w", err)
	}
	// Seal after the insert so the credentials land in their own columns and
	// the stored payload keeps only what the model resolver must read.
	sealed, err := r.sealOnWrite(ctx, id, dataJSON)
	if err != nil {
		return err
	}
	if sealed == dataJSON {
		return nil
	}
	if _, err = r.db.ExecContext(ctx, `UPDATE providerConnections SET data = ? WHERE id = ?`, sealed, id); err != nil {
		return fmt.Errorf("create provider connection: redact data: %w", err)
	}
	return nil
}

// ResolveDefaultPriority returns the next sequential priority for a provider
// (max(existing priority) + 1), or 1 if no connections exist yet.
func (r *Repo) ResolveDefaultPriority(ctx context.Context, provider string) int {
	if r == nil || r.db == nil {
		return 1
	}
	if next, err := r.NextConnectionPriority(ctx, provider); err == nil && next > 0 {
		return next
	}
	return 1
}

// NextConnectionPriority returns max(priority) + 1 for a provider, or 1 when the
// provider has no connections yet.
func (r *Repo) NextConnectionPriority(ctx context.Context, provider string) (int, error) {
	var maxPriority sql.NullInt64
	if err := r.db.QueryRowContext(ctx,
		`SELECT MAX(priority) FROM providerConnections WHERE provider = ?`, provider,
	).Scan(&maxPriority); err != nil {
		return 0, fmt.Errorf("next connection priority for %s: %w", provider, err)
	}
	if !maxPriority.Valid {
		return 1, nil
	}
	return int(maxPriority.Int64) + 1, nil
}

// GetProviderConnectionByName returns the apikey connection carrying this
// (provider, authType, name), or nil when the name is free. Apikey connections
// are the ones deduped by name: oauth and access_token rows are identified by
// their account, and the user manages their duplicates by hand.
func (r *Repo) GetProviderConnectionByName(provider, authType, name string) (*models.ProviderConnection, error) {
	if name == "" {
		return nil, nil
	}
	var conn models.ProviderConnection
	err := scanConnection(r.db.QueryRowContext(context.Background(),
		`SELECT `+providerConnectionColumns+` FROM providerConnections
		 WHERE provider = ? AND authType = ? AND name = ? LIMIT 1`,
		provider, authType, name,
	).Scan, &conn)
	if isNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get provider connection by name for %s: %w", provider, err)
	}
	r.hydrate(&conn)
	return &conn, nil
}

// GetProviderConnectionByID retrieves a single provider connection by primary
// key. Returns nil, nil when no row matches.
func (r *Repo) GetProviderConnectionByID(id string) (*models.ProviderConnection, error) {
	var conn models.ProviderConnection
	err := scanConnection(r.db.QueryRow(
		`SELECT `+providerConnectionColumns+` FROM providerConnections WHERE id = ? LIMIT 1`,
		id,
	).Scan, &conn)
	if isNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r.hydrate(&conn)
	return &conn, nil
}

// ResolveConnectionRoutingByPrefix looks up an active provider connection by primary key (id)
// or name (case-insensitive and space/dash normalized) returning (provider, id, ok).
// It does not select data or perform vault decryption / hydration, keeping resolution fast.
func (r *Repo) ResolveConnectionRoutingByPrefix(prefix string) (provider string, connID string, ok bool) {
	if r == nil || r.db == nil || prefix == "" {
		return "", "", false
	}
	normPrefix := strings.ToLower(strings.ReplaceAll(prefix, " ", "-"))
	var p, id string
	// 1. Direct ID lookup
	err := r.db.QueryRowContext(
		context.Background(),
		`SELECT provider, id FROM providerConnections WHERE id = ? AND isActive = TRUE LIMIT 1`,
		prefix,
	).Scan(&p, &id)
	if err == nil && id != "" {
		return p, id, true
	}
	// 2. Name lookup (case-insensitive, exact or space-to-dash normalized)
	// lower() on both sides rather than SQLite's `COLLATE NOCASE`: PostgreSQL
	// has no nocase collation (SQLSTATE 42704), so name routing silently
	// returned ok=false there. lower() exists on both engines and compares
	// case-insensitively on each.
	err = r.db.QueryRowContext(
		context.Background(),
		`SELECT provider, id FROM providerConnections
		 WHERE isActive = TRUE AND (lower(name) = lower(?) OR lower(replace(name, ' ', '-')) = lower(?))
		 LIMIT 1`,
		prefix, normPrefix,
	).Scan(&p, &id)
	if err == nil && id != "" {
		return p, id, true
	}
	return "", "", false
}

// ReplaceProviderConnectionPayload rewrites an existing connection's name and
// data in place, keeping its id and position in the rotation. This is what an
// explicit overwrite does: the caller asked to change the key behind a name
// they already own, not to add a second row with the same name.
func (r *Repo) ReplaceProviderConnectionPayload(ctx context.Context, id, name, dataJSON string) error {
	// Seal first: this is the dashboard's overwrite path, so the new key must
	// never land in `data` in the clear even for the moment between the two
	// statements.
	sealed, err := r.sealOnWrite(ctx, id, dataJSON)
	if err != nil {
		return err
	}
	now := nowUTC()
	res, err := r.db.ExecContext(ctx,
		`UPDATE providerConnections SET name = ?, data = ?, updatedAt = ? WHERE id = ?`,
		name, sealed, now, id,
	)
	if err != nil {
		return fmt.Errorf("replace provider connection %s: %w", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("replace provider connection %s: no such connection", id)
	}
	return nil
}

// MergeReconnectOAuthData persists an OAuth reconnect's refreshed credentials
// in one guarded statement. It re-reads the row at write time (never the
// snapshot taken when the popup opened), merges the OAuth-owned fields into
// the fresh payload, seals the credentials without writing anything, and
// persists the redacted JSON plus the sealed columns together. The UPDATE pins
// provider, authType, the stored account email and the exact data and sealed
// column values the merge was prepared against, so a concurrent operator edit
// that lands between the read and the write matches zero rows and the merge is
// rejected with an error instead of silently clobbering the row.
//
// fields carries only the OAuth-owned values; a nil value leaves the stored
// field untouched, so an omitted refresh token is preserved. identity is the
// stored account identity the flow was authorized against.
func (r *Repo) MergeReconnectOAuthData(ctx context.Context, id, provider, authType, identity string, fields map[string]any) error {
	snapshot, snapshotPair, err := r.rawConnectionSnapshot(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("connection %s no longer exists", id)
		}
		return fmt.Errorf("merge reconnect %s: snapshot: %w", id, err)
	}
	data := make(map[string]any)
	if err := json.Unmarshal([]byte(snapshot), &data); err != nil {
		return fmt.Errorf("merge reconnect %s: decode data: %w", id, err)
	}
	for _, name := range []string{"email", "accessToken", "apiKey", "idToken", "expiresAt", "refreshToken"} {
		if value, ok := fields[name]; ok && value != nil {
			data[name] = value
		}
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("merge reconnect %s: marshal: %w", id, err)
	}
	// prepareSeal performs no writes: the plaintext merged payload never
	// reaches the database before the guarded statement runs.
	prepared, err := r.prepareSeal(id, string(encoded))
	if err != nil {
		return err
	}
	pair := prepared.sealedPair
	res, err := r.db.ExecContext(ctx,
		`UPDATE providerConnections SET data = ?, `+sealedColumnsUpdate+`, updatedAt = ?
			WHERE id = ? AND data = ? AND lower(trim(json_extract(data, '$.email'))) = ?
			  AND provider = ? AND authType = ?
			  AND COALESCE(secretWrappedDEK, '') = ? AND COALESCE(secretCiphertext, '') = ?
			  AND COALESCE(tokenWrappedDEK, '') = ? AND COALESCE(tokenCiphertext, '') = ?
			  AND COALESCE(refreshWrappedDEK, '') = ? AND COALESCE(refreshCiphertext, '') = ?`,
		prepared.data, pair[0], pair[1], pair[2], pair[3], pair[4], pair[5],
		nowUTC(), id, snapshot, strings.ToLower(strings.TrimSpace(identity)), provider, authType,
		snapshotPair[0], snapshotPair[1], snapshotPair[2], snapshotPair[3], snapshotPair[4], snapshotPair[5],
	)
	if err != nil {
		return fmt.Errorf("merge reconnect %s: %w", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("connection %s changed while signing in (or its account no longer matches); nothing was written", id)
	}
	return nil
}

// GetConnectedProviders returns the set of provider ids that have at least one
// connection row. Used to seed the auto free-tier combo with models that are
// actually reachable from the user's configured providers.
func (r *Repo) GetConnectedProviders(ctx context.Context) (map[string]struct{}, error) {
	rows, err := r.db.QueryContext(ctx, "SELECT DISTINCT provider FROM providerConnections")
	if err != nil {
		return nil, fmt.Errorf("get connected providers: %w", err)
	}
	defer rows.Close()

	out := make(map[string]struct{})
	for rows.Next() {
		var provider string
		if err := rows.Scan(&provider); err != nil {
			return nil, fmt.Errorf("get connected providers: scan: %w", err)
		}
		if provider != "" {
			out[provider] = struct{}{}
		}
	}
	return out, rows.Err()
}

// GetProviderConnections retrieves provider connections. If activeOnly is true, only returns active ones.
func (r *Repo) GetProviderConnections(provider string, activeOnly bool) ([]*models.ProviderConnection, error) {
	query := "SELECT " + providerConnectionColumns + " FROM providerConnections "
	var args []any

	switch {
	case provider != "" && activeOnly:
		query += "WHERE provider = ? AND isActive = TRUE "
		args = append(args, provider)
	case provider != "":
		query += "WHERE provider = ? "
		args = append(args, provider)
	case activeOnly:
		query += "WHERE isActive = TRUE "
	}
	query += connectionSortOrder

	connections, err := r.listProviderConnections(query, args)
	if err != nil {
		return nil, err
	}

	// A sealed credential is not in the data column, so each row is
	// hydrated here the way the single-row readers do it. Without this
	// the list carried a data blob with no apiKey, and every caller that
	// reads the credential from it — the chat path, the dashboard's
	// credential check, the Gemini Web rotation loop — saw an empty
	// credential while the row itself was perfectly usable.
	// Hydration runs only after listProviderConnections has closed its
	// rows: hydrate performs nested queries (sealedPairFor) that need
	// their own pool connection, and doing that while the result set is
	// still open can deadlock the pool.
	for _, conn := range connections {
		r.hydrate(conn)
	}

	return connections, nil
}

// listProviderConnections drains a providerConnections query and closes
// its rows before returning. Callers that hydrate or write per row must
// go through a drain-first helper like this one: a nested pool checkout
// while the SELECT rows are still open can deadlock the whole pool once
// four concurrent callers pile up (MaxOpenConns is 4).
func (r *Repo) listProviderConnections(query string, args []any) ([]*models.ProviderConnection, error) {
	rows, err := r.db.QueryContext(context.Background(), query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var connections []*models.ProviderConnection
	for rows.Next() {
		var conn models.ProviderConnection
		if err := scanConnection(rows.Scan, &conn); err != nil {
			return nil, err
		}
		connections = append(connections, &conn)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return connections, nil
}

// IsConnectionMediaActive reports whether a connection payload permits media routing.
// When serviceKind is provided, it also checks against disabledKinds.
func IsConnectionMediaActive(dataJSON string, serviceKind ...string) bool {
	return models.IsConnectionMediaActive(dataJSON, serviceKind...)
}

// SetConnectionMediaEnabled updates the mediaEnabled flag in the connection's data JSON blob.
func (r *Repo) SetConnectionMediaEnabled(id string, mediaEnabled bool) error {
	conn, err := r.GetProviderConnectionByID(id)
	if err != nil {
		return err
	}
	if conn == nil {
		return fmt.Errorf("connection %s not found", id)
	}
	dataMap := make(map[string]any)
	if conn.Data != "" {
		_ = json.Unmarshal([]byte(conn.Data), &dataMap)
	}
	dataMap["mediaEnabled"] = mediaEnabled
	dataMap["isMediaActive"] = mediaEnabled
	encoded, err := json.Marshal(dataMap)
	if err != nil {
		return fmt.Errorf("marshal connection data: %w", err)
	}
	now := nowUTC()
	_, err = r.db.ExecContext(context.Background(), `UPDATE providerConnections SET data = ?, updatedAt = ? WHERE id = ?`, string(encoded), now, id)
	return err
}

// SetConnectionDisabledKinds updates providerSpecificData.disabledKinds in the connection's data JSON blob.
func (r *Repo) SetConnectionDisabledKinds(id string, disabledKinds []string) error {
	conn, err := r.GetProviderConnectionByID(id)
	if err != nil {
		return err
	}
	if conn == nil {
		return fmt.Errorf("connection %s not found", id)
	}
	dataMap := make(map[string]any)
	if conn.Data != "" {
		_ = json.Unmarshal([]byte(conn.Data), &dataMap)
	}
	psd := make(map[string]any)
	if existingPSD, ok := dataMap["providerSpecificData"].(map[string]any); ok && existingPSD != nil {
		psd = existingPSD
	}
	psd["disabledKinds"] = disabledKinds
	dataMap["providerSpecificData"] = psd
	encoded, err := json.Marshal(dataMap)
	if err != nil {
		return fmt.Errorf("marshal connection data: %w", err)
	}
	now := nowUTC()
	_, err = r.db.ExecContext(context.Background(), `UPDATE providerConnections SET data = ?, updatedAt = ? WHERE id = ?`, string(encoded), now, id)
	return err
}

// GetMediaConnections retrieves provider connections eligible for media requests.
func (r *Repo) GetMediaConnections(provider string, activeOnly bool, serviceKind ...string) ([]*models.ProviderConnection, error) {
	conns, err := r.GetProviderConnections(provider, activeOnly)
	if err != nil {
		return nil, err
	}
	var eligible []*models.ProviderConnection
	for _, c := range conns {
		if c != nil && c.IsMediaActive(serviceKind...) {
			eligible = append(eligible, c)
		}
	}
	return eligible, nil
}
