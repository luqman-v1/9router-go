package dashboard

import (
	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"context"
	"database/sql"
	json "encoding/json/v2"
	"time"
)

// headerLimitWarnings reports provider overrides that break the G17 limits.
//
// The header is reported, never trimmed: an override that goes on the wire
// must go on the wire whole, and a silently truncated value would change what
// the upstream receives. The operator decides what to do with the warning.
func headerLimitWarnings(payload map[string]any) []any {
	settings, _ := payload["settings"].(map[string]any)
	overrides, _ := settings["providerOverrides"].(map[string]any)
	warnings := []any{}
	for connID, raw := range overrides {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		headers, _ := entry["headers"].(map[string]any)
		if len(headers) > db.MaxOverrideHeaders {
			warnings = append(warnings, map[string]any{
				"code":         "incompatible_header_limit",
				"connectionId": connID,
				"headerName":   "",
				"length":       len(headers),
				"limit":        db.MaxOverrideHeaders,
				"reason":       "too many headers",
			})
		}
		for name, rawValue := range headers {
			value, ok := rawValue.(string)
			if !ok || len(value) <= db.MaxOverrideHeaderValueSize {
				continue
			}
			warnings = append(warnings, map[string]any{
				"code":         "incompatible_header_limit",
				"connectionId": connID,
				"headerName":   name,
				"length":       len(value),
				"limit":        db.MaxOverrideHeaderValueSize,
				"reason":       "header value too long",
			})
		}
	}
	return warnings
}

// importReport summarizes what a payload carried, counting what was actually
// accepted rather than what was present: a malformed row is skipped by the
// import loops and must not inflate the count.
func importReport(payload map[string]any) map[string]any {
	report := map[string]any{}
	accesses := map[string]int{}
	for _, table := range []string{"providerConnections", "providerNodes", "proxyPools", "apiKeys", "combos", "modelGroups"} {
		items, _ := payload[table].([]any)
		accepted := 0
		for _, item := range items {
			row, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if table == "apiKeys" {
				if id, _ := row["id"].(string); id == "" {
					continue
				}
				models := importAllowlist(row)
				switch {
				case len(models) == 0:
					accesses["unrestricted"]++
				case len(models) == 1 && models[0] == db.SentinelDenyAll:
					accesses["restrictedEmpty"]++
				default:
					accesses["restrictedList"]++
				}
			}
			accepted++
		}
		report[table] = accepted
	}
	report["apiKeyAccess"] = accesses
	return report
}

// writeKVPayload restores kv rows for one scope. keyed scopes store a map of
// key → value; customModels stores a list keyed by providerAlias|id|type.
func writeKVPayload(ctx context.Context, tx *sql.Tx, scope string, value any, keyed bool) error {
	if keyed {
		m, ok := value.(map[string]any)
		if !ok {
			return nil
		}
		for k, v := range m {
			b, err := json.Marshal(v)
			if err != nil {
				continue
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO kv(scope, key, value) VALUES(?, ?, ?) ON CONFLICT(scope, key) DO UPDATE SET value = excluded.value`, scope, k, string(b),
			); err != nil {
				return err
			}
		}
		return nil
	}

	list, ok := value.([]any)
	if !ok {
		return nil
	}
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		key := handlerutil.GetString(m, "providerAlias") + "|" + handlerutil.GetString(m, "id") + "|" +
			stringDefault(m["type"], "llm").(string)
		b, err := json.Marshal(m)
		if err != nil {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO kv(scope, key, value) VALUES(?, ?, ?) ON CONFLICT(scope, key) DO UPDATE SET value = excluded.value`, scope, key, string(b),
		); err != nil {
			return err
		}
	}
	return nil
}

// loadKVScopes fills the kv-derived export sections.
func loadKVScopes(db queryer, out *databaseExport) error {
	rows, err := db.Query(`SELECT scope, key, value FROM kv`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var scope, key, value string
		if err := rows.Scan(&scope, &key, &value); err != nil {
			return err
		}
		switch scope {
		case "modelAliases":
			out.ModelAliases[key] = parseJSONValue(value, value)
		case "mitmAlias":
			out.MitmAlias[key] = parseJSONValue(value, map[string]any{})
		case "pricing":
			out.Pricing[key] = parseJSONValue(value, map[string]any{})
		case "customModels":
			out.CustomModels = append(out.CustomModels, parseJSONValue(value, value))
		}
	}
	return rows.Err()
}

// selectRows runs a query and returns every row as a column → value map, with
// SQLite BLOB values surfaced as strings (they hold JSON columns).
func selectRows(db queryer, query string) ([]map[string]any, error) {
	rows, err := db.Query(query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}

	out := []map[string]any{}
	for rows.Next() {
		values := make([]any, len(columns))
		ptrs := make([]any, len(columns))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		row := make(map[string]any, len(columns))
		for i, col := range columns {
			v := values[i]
			if b, ok := v.([]byte); ok {
				v = string(b)
			}
			row[col] = v
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// mergeDataColumn spreads the JSON `data` blob into the row, keeping the
// explicit columns on top — the same shape Next exports per table.
func mergeDataColumn(row map[string]any, keepColumns ...string) {
	merged := map[string]any{}
	if raw, ok := row["data"].(string); ok && raw != "" {
		if parsed, ok := parseJSONValue(raw, nil).(map[string]any); ok {
			merged = parsed
		}
	}
	for _, col := range keepColumns {
		if v, ok := row[col]; ok {
			merged[col] = v
		}
	}
	for k := range row {
		delete(row, k)
	}
	for k, v := range merged {
		row[k] = v
	}
}

// restData serializes the entry minus the named columns back into the `data`
// JSON blob, mirroring Next's importDb.
func restData(m map[string]any, omit ...string) string {
	skip := make(map[string]bool, len(omit))
	for _, col := range omit {
		skip[col] = true
	}
	rest := make(map[string]any, len(m))
	for k, v := range m {
		if skip[k] {
			continue
		}
		rest[k] = v
	}
	b, err := json.Marshal(rest)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// parseJSONValue decodes a JSON string, returning fallback on failure.
func parseJSONValue(value any, fallback any) any {
	s, ok := value.(string)
	if !ok {
		return value
	}
	var out any
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return fallback
	}
	return out
}

// normalizeBool converts SQLite 0/1 integers to JSON booleans on export.
func normalizeBool(row map[string]any, key string) {
	switch v := row[key].(type) {
	case int64:
		row[key] = v == 1
	case int:
		row[key] = v == 1
	case float64:
		row[key] = v == 1
	}
}

// boolToInt converts a backup value back to 0/1 for columns every engine
// declares INTEGER (apiKeys.hardCutoff). A JSON bool reads as itself; the
// pre-normalizeBool 0/1 integer spelling reads as itself too — boolToInt(0) used
// to answer 1, which silently enabled a disabled row on restore. A missing or
// non-numeric field keeps the historical default of 1.
func boolToInt(v any) int {
	switch x := v.(type) {
	case bool:
		if x {
			return 1
		}
		return 0
	case int64:
		if x != 0 {
			return 1
		}
		return 0
	case int:
		if x != 0 {
			return 1
		}
		return 0
	case float64:
		if x != 0 {
			return 1
		}
		return 0
	}
	return 1
}

// boolValue reads a backup value as a Go bool for the columns PostgreSQL
// declares BOOLEAN (providerConnections.isActive, proxyPools.isActive,
// apiKeys.isActive): binding an int there fails with SQLSTATE 42804, while the
// Go bool stores as 1 on SQLite and TRUE on PostgreSQL.
//
// A JSON boolean reads as itself. A SQLite 0/1 integer reads as 0 != true —
// the spelling backups written before normalizeBool (and the Node-era exporter)
// used — so a disabled row restores disabled instead of silently enabling
// itself. A missing or non-numeric field keeps boolToInt's default of true,
// unchanged from the pre-#2091 behaviour.
func boolValue(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case int64:
		return x != 0
	case int:
		return x != 0
	case float64:
		return x != 0
	}
	return true
}

// stringDefault returns v when it is a non-empty string, otherwise fallback
// (nil stays nil so nullable columns round-trip).
func stringDefault(v any, fallback any) any {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return fallback
}

// nowISO returns a UTC RFC3339 timestamp for rows missing one.
func nowISO() string {
	return time.Now().UTC().Format(time.RFC3339)
}

// accessShape maps a Go allowlist to the Node access object.
//
// An empty list is unrestricted and gets one deny-all sentinel row, so a
// restricted key that allows nothing cannot be mistaken for a key with no
// restriction at all.
func accessShape(models []string) map[string]any {
	if len(models) == 0 {
		return map[string]any{"restricted": false, "allow": []any{}}
	}
	if len(models) == 1 && models[0] == db.SentinelDenyAll {
		return map[string]any{"restricted": true, "allow": []any{}}
	}
	allow := make([]any, 0, len(models))
	for _, m := range models {
		allow = append(allow, m)
	}
	return map[string]any{"restricted": true, "allow": allow}
}

// importAllowlist resolves one backed-up api key to the model patterns to
// restore, following the G05 mapping rules.
//
// A Node backup carries access{restricted,allow} and a Go backup carries
// allowedModels. `access` wins when present: a restricted-empty key has an
// empty allow list, which is indistinguishable from "no restriction" if only
// the empty list is looked at — so the restricted flag has to be read, and it
// has to be read before the empty list is treated as unrestricted.
func importAllowlist(k map[string]any) []string {
	if access, ok := k["access"].(map[string]any); ok {
		restricted, _ := access["restricted"].(bool)
		allow := stringList(access["allow"])
		if !restricted {
			return nil
		}
		if len(allow) == 0 {
			return []string{db.SentinelDenyAll}
		}
		return allow
	}
	models := stringList(k["allowedModels"])
	if len(models) == 0 {
		return nil
	}
	return models
}

// stringList coerces a JSON array to a string slice, dropping empty entries.
func stringList(v any) []string {
	items, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if s, ok := item.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

// intDefault coerces a backup value to a whole non-negative count, returning
// fallback for anything else. JSON has one number type (float64), so a
// hand-edited or older backup can arrive as a float, a string, or nothing at
// all; an unparseable limit restores as its fallback (0 = unlimited) rather
// than failing the whole restore over one column.
func intDefault(v any, fallback int) int {
	switch t := v.(type) {
	case float64:
		if t >= 0 {
			return int(t)
		}
	case int:
		if t >= 0 {
			return t
		}
	case int64:
		if t >= 0 {
			return int(t)
		}
	}
	return fallback
}
