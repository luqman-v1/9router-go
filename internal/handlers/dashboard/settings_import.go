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

func stringDefault(v any, fallback any) any {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return fallback
}

func nowISO() string {
	return time.Now().UTC().Format(time.RFC3339)
}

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
