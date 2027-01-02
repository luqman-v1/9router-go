package db

import (
	"context"
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"9router/proxy/internal/models"
)

const providerConnectionColumns = `id, provider, authType, name, email, priority, isActive, data, lastUsedAt, consecutiveUseCount, createdAt, updatedAt, expiresAt, expiryType, alertDays, lastChecked, note`

const connectionSortOrder = `ORDER BY CASE WHEN priority IS NULL THEN 999999 ELSE priority END ASC, updatedAt DESC`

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

func (r *Repo) ResolveDefaultPriority(ctx context.Context, provider string) int {
	if r == nil || r.db == nil {
		return 1
	}
	if next, err := r.NextConnectionPriority(ctx, provider); err == nil && next > 0 {
		return next
	}
	return 1
}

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
	if data == nil {
		return fmt.Errorf("merge reconnect %s: expected an object", id)
	}
	// A fresh grant sheds the old grant's quarantine (GHSA-gchx-v9mh-5rg8):
	// the reconnect owns the credential now, so a park recorded against the
	// previous grant must not follow it. Unrelated locks/status stay.
	ClearOAuthQuarantine(data)
	for _, name := range []string{"email", "accessToken", "apiKey", "idToken", "expiresAt", "refreshToken"} {
		if value, ok := fields[name]; ok && value != nil {
			data[name] = value
		}
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("merge reconnect %s: marshal: %w", id, err)
	}
	if err := r.writeOAuthSnapshot(ctx, id, provider, authType, &identity, nil, snapshot, snapshotPair, string(encoded)); err != nil {
		return fmt.Errorf("merge reconnect %s: %w", id, err)
	}
	return nil
}

// UpdateOAuthDataIfUnchanged writes rotated OAuth data only when the row still
// matches the pre-exchange snapshot — same id/provider/authType/isActive and
// the exact stored bytes plus sealed material. A reconnect (or any other
// writer) landing mid-exchange wins; the stale result is dropped instead of
// overwriting the newer grant (GHSA-gchx-v9mh-5rg8).
func (r *Repo) UpdateOAuthDataIfUnchanged(ctx context.Context, before *models.ProviderConnection, data string) error {
	if before == nil || before.ID == "" {
		return fmt.Errorf("refresh connection: missing snapshot")
	}
	snapshot, pair, err := r.rawConnectionSnapshot(ctx, before.ID)
	if err != nil {
		return fmt.Errorf("refresh connection %s: snapshot: %w", before.ID, err)
	}
	original, valid := decodeObject(before.Data)
	current, ok := decodeObject(r.openConnectionData(before.ID, snapshot, pair))
	if !valid || !ok || !reflect.DeepEqual(original, current) {
		return fmt.Errorf("connection %s changed during OAuth refresh", before.ID)
	}
	active := before.IsActive != 0
	return r.writeOAuthSnapshot(ctx, before.ID, before.Provider, before.AuthType, nil, &active, snapshot, pair, data)
}

// writeOAuthSnapshot performs the single guarded UPDATE behind both the
// reconnect merge and the refresh CAS. prepareSeal performs no writes: the
// plaintext payload never reaches the database before the guarded statement
// runs. A nil identity skips the email guard (email-less grants); a nil
// isActive skips the active guard (reconnect may legitimately rebind it).
func (r *Repo) writeOAuthSnapshot(ctx context.Context, id, provider, authType string, identity *string, isActive *bool, snapshot string, snapshotPair [6]string, data string) error {
	prepared, err := r.prepareSeal(id, data)
	if err != nil {
		return err
	}
	pair := prepared.sealedPair
	where := `WHERE id = ? AND data = ?`
	args := []any{prepared.data, pair[0], pair[1], pair[2], pair[3], pair[4], pair[5], nowUTC(), id, snapshot}
	if identity != nil {
		where += ` AND lower(trim(json_extract(data, '$.email'))) = ?`
		args = append(args, strings.ToLower(strings.TrimSpace(*identity)))
	}
	where += ` AND provider = ? AND authType = ?`
	args = append(args, provider, authType)
	if isActive != nil {
		where += ` AND isActive = ?`
		args = append(args, *isActive)
	}
	where += ` AND COALESCE(secretWrappedDEK, '') = ? AND COALESCE(secretCiphertext, '') = ?
			  AND COALESCE(tokenWrappedDEK, '') = ? AND COALESCE(tokenCiphertext, '') = ?
			  AND COALESCE(refreshWrappedDEK, '') = ? AND COALESCE(refreshCiphertext, '') = ?`
	args = append(args, snapshotPair[0], snapshotPair[1], snapshotPair[2], snapshotPair[3], snapshotPair[4], snapshotPair[5])
	res, err := r.db.ExecContext(ctx,
		`UPDATE providerConnections SET data = ?, `+sealedColumnsUpdate+`, updatedAt = ? `+where, args...)
	if err != nil {
		return fmt.Errorf("write connection %s: %w", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("connection %s changed while signing in (or its account no longer matches); nothing was written", id)
	}
	return nil
}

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
