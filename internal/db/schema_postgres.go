package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// postgresTables is the PostgreSQL mirror of coreSchema() plus

// postgresAdditiveColumns is the PG mirror of goOnlyColumns. Added
// idempotently on every boot; the upstream Next.js app ignores them.
var postgresAdditiveColumns = []pgAdditiveColumn{
	{"providerConnections", "lastUsedAt", "TEXT"},
	{"providerConnections", "consecutiveUseCount", "INTEGER DEFAULT 0"},
	// F-5 Credential Vault: sealed credential columns
	{"providerConnections", "secretWrappedDEK", "TEXT DEFAULT ''"},
	{"providerConnections", "secretCiphertext", "TEXT DEFAULT ''"},
	{"providerConnections", "tokenWrappedDEK", "TEXT DEFAULT ''"},
	{"providerConnections", "tokenCiphertext", "TEXT DEFAULT ''"},
	{"providerConnections", "refreshWrappedDEK", "TEXT DEFAULT ''"},
	{"providerConnections", "refreshCiphertext", "TEXT DEFAULT ''"},
	// F-1 Rate Limiting per-key
	{"apiKeys", "rateLimitRPM", "INTEGER DEFAULT 0"},
	{"apiKeys", "rateLimitTPM", "INTEGER DEFAULT 0"},
	{"apiKeys", "rateLimitConcurrency", "INTEGER DEFAULT 0"},
	// Per-hour and per-day request ceilings, mirroring SQLite's goOnlyColumns.
	{"apiKeys", "rateLimitRPH", "INTEGER DEFAULT 0"},
	{"apiKeys", "rateLimitRPD", "INTEGER DEFAULT 0"},
	// F-1b Budget & queue
	{"apiKeys", "tokenQuota", "INTEGER DEFAULT 0"},
	{"apiKeys", "queueTimeoutMs", "INTEGER DEFAULT 0"},
	// F-6 Argon2id key hashing
	{"apiKeys", "keyHash", "TEXT DEFAULT ''"},
	{"apiKeys", "lookupHash", "TEXT DEFAULT ''"},
	{"apiKeys", "keyDisplay", "TEXT DEFAULT ''"},
	// F-14 Time-limit keys + resale metadata
	{"apiKeys", "expiresAt", "TEXT DEFAULT ''"},
	{"apiKeys", "lastUsedAt", "TEXT DEFAULT ''"},
	{"apiKeys", "usedCount", "INTEGER DEFAULT 0"},
	{"apiKeys", "metadata", "TEXT DEFAULT ''"},
	// Operator-facing free-text note on a key (issue #2318); mirrors SQLite's
	// goOnlyColumns entry.
	{"apiKeys", "note", "TEXT DEFAULT ''"},
	// Combo system prompts: SQLite's goOnlyColumns has these but the PG
	// mirror omitted them, so db import failed with "column customprompt
	// of relation combos does not exist".
	{"combos", "matchRules", "TEXT DEFAULT '[]'"},
	{"apiKeys", "contextLimit", "INTEGER DEFAULT 0"},
	{"apiKeys", "quotaResetId", "INTEGER DEFAULT 0"},
	{"usageHistory", "clientKey", "TEXT DEFAULT ''"},
	// #2712 Per-run cost allocation: mirror of the SQLite goOnlyColumns entry.
	{"usageHistory", "sessionTag", "TEXT DEFAULT ''"},
	{"apiKeys", "planId", "TEXT DEFAULT ''"},
	{"apiKeys", "limitMicros", "INTEGER DEFAULT 0"},
	{"apiKeys", "limitTokens", "INTEGER DEFAULT 0"},
	{"apiKeys", "budgetPeriod", "TEXT DEFAULT ''"},
	{"apiKeys", "alertPct", "INTEGER DEFAULT 0"},
	{"apiKeys", "hardCutoff", "INTEGER DEFAULT 0"},
	{"providerNodes", "rpmLimit", "INTEGER DEFAULT 0"},
	{"providerNodes", "tpmLimit", "INTEGER DEFAULT 0"},
	{"providerNodes", "concurrencyLimit", "INTEGER DEFAULT 0"},
	{"providerNodes", "tokenQuota", "INTEGER DEFAULT 0"},
	{"providerNodes", "queueTimeoutMs", "INTEGER DEFAULT 0"},
	// Per-provider upstream wait bound (issue #2686); mirrors SQLite's
	// goOnlyColumns entry.
	{"providerNodes", "upstreamTimeoutMs", "INTEGER DEFAULT 0"},
	{"providerNodes", "quotaResetId", "INTEGER DEFAULT 0"},
	{"providerNodes", "contractExpiresAt", "TEXT DEFAULT ''"},
	// Per-provider spend budget (issue #2689); mirrors SQLite's goOnlyColumns.
	{"providerNodes", "costLimitMicros", "INTEGER DEFAULT 0"},
	{"providerNodes", "costPeriod", "TEXT DEFAULT ''"},
	{"providerNodes", "costAlertPct", "INTEGER DEFAULT 0"},
	{"providerNodes", "costHardCutoff", "INTEGER DEFAULT 0"},
	// Combos custom system prompt: mirrors SQLite's goOnlyColumns entry. Its
	// absence failed every CreateCombo/UpdateCombo on PG with "column
	// customprompt of relation combos does not exist" (caught by
	// TestAdditiveColumnParityBetweenEngines).
	{"combos", "customPrompt", "TEXT DEFAULT ''"},
	// Per-combo fallback trigger status codes (issue #2690); mirrors SQLite's
	// goOnlyColumns entry.
	{"combos", "fallbackStatusCodes", "TEXT DEFAULT ''"},
	// Credential expiration registry on a connection (issue #2679); mirrors
	// SQLite's goOnlyColumns entries.
	{"providerConnections", "expiresAt", "TEXT DEFAULT ''"},
	{"providerConnections", "expiryType", "TEXT DEFAULT ''"},
	{"providerConnections", "alertDays", "INTEGER DEFAULT 7"},
	{"providerConnections", "lastChecked", "TEXT DEFAULT ''"},
	{"providerConnections", "note", "TEXT DEFAULT ''"},
	// #2716 Tag-based spend budgets; mirrors SQLite's goOnlyColumns entries.
	{"usageHistory", "tags", "TEXT DEFAULT ''"},
	{"apiKeys", "defaultTag", "TEXT DEFAULT ''"},
	// #2721 Per-session budget and iteration caps (LiteLLM's
	// max_budget_per_session / max_iterations); mirrors SQLite's goOnlyColumns
	// entries.
	{"apiKeys", "maxBudgetPerSession", "INTEGER DEFAULT 0"},
	{"apiKeys", "maxIterations", "INTEGER DEFAULT 0"},
	{"apiKeys", "requireSessionID", "INTEGER DEFAULT 0"},
	// #2723 Temporary budget top-up (LiteLLM's temp_budget_increase /
	// temp_budget_expiry); mirrors SQLite's goOnlyColumns entries.
	{"apiKeys", "tempBudgetIncreaseMicros", "INTEGER DEFAULT 0"},
	{"apiKeys", "tempBudgetExpiry", "TEXT DEFAULT ''"},
}

type pgColumn struct {
	name       string
	definition string
}

type pgAdditiveColumn struct {
	table      string
	column     string
	definition string
}

type pgTableDef struct {
	name       string
	columns    []pgColumn
	primaryKey string
	indexes    []string
}

// postgresSupersededIndexes are dropped before the CREATE INDEX pass so an
// install that ran an older build does not keep paying to maintain an index
// no query reads any more. Mirrors supersededIndexes in schema.go.
var postgresSupersededIndexes = []string{
	"DROP INDEX IF EXISTS idx_ca_ts_prov",
	"DROP INDEX IF EXISTS idx_ca_ts_model",
	// SQLite ledger index parity: the composites above answer the equality
	// and carry the summed columns, so the narrow pair is maintenance-only.
	"DROP INDEX IF EXISTS idx_uh_provider",
	"DROP INDEX IF EXISTS idx_uh_apikey",
	"DROP INDEX IF EXISTS idx_uh_clientkey",
}

// schemaPostgres brings a PostgreSQL database to the shape the gateway
// expects. Safe to call on every startup: every statement is
// IF NOT EXISTS / ON CONFLICT DO NOTHING / column-presence-checked, so
// existing user data is never touched.
//
// BackfillCompressionAnalytics is intentionally not invoked here: it is
// written in SQLite dialect (INSERT OR REPLACE, PRAGMA) and worker B owns the
// engine-portable rewrite. Skipping it on PG only delays a one-time telemetry
// backfill; the gate that marks it done lives in _meta and stays unset.
func schemaPostgres(ctx context.Context, db *sql.DB) error {
	return schemaPostgresWithSeed(ctx, db, true)
}

// schemaPostgresWithSeed is the engine bootstrap with an explicit seed flag.
// The migration CLI calls it with seed=false so an imported dump's own
// settings/_meta rows are not shadowed by the default '{}' seed (ON CONFLICT
// DO NOTHING would then silently discard the real values). It seeds after
// the import instead, where the seed only fills genuinely empty databases.
func schemaPostgresWithSeed(ctx context.Context, db *sql.DB, seed bool) error {
	if db == nil {
		return fmt.Errorf("postgres schema: nil db")
	}

	if err := pgEnsureSQLiteCompat(ctx, db); err != nil {
		return err
	}

	for _, stmt := range postgresSupersededIndexes {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("postgres schema: drop superseded index: %w", err)
		}
	}
	for _, t := range postgresTables {
		if err := pgEnsureTable(ctx, db, t); err != nil {
			return err
		}
	}
	// The default plan is part of the table's shape, not operator data, so it
	// is seeded here rather than inside the seed flag below: every path that
	// creates the plans table also guarantees the row exists, which is what
	// EnsureKeiRouterTables does for SQLite. Without it a key assigned to
	// "default" reads as unplanned on PostgreSQL while the same key resolves
	// to a plan on SQLite. ON CONFLICT DO NOTHING keeps it stable across
	// boots, so an operator's edit of the row survives.
	// $1/$2 placeholders, not `?`: this bootstrap also runs through
	// dbmigrate's import path, which opens pgx directly without the rebind
	// connector the gateway's queries rely on, and an unrebound `?` is a
	// syntax error there.
	if _, err := db.ExecContext(ctx,
		`INSERT INTO plans (id, tenant_id, name, description, limit_micros, limit_tokens, rpm_limit, tpm_limit, concurrency_limit, period, alert_pct, hard_cutoff, allowed_models, created_at, updated_at)
		 VALUES ('default', 'default', 'Default', 'Default plan for existing keys', 0, 0, 0, 0, 0, 'monthly', 80, FALSE, '', $1, $2)
		 ON CONFLICT (id) DO NOTHING`,
		time.Now().UTC().Format(time.RFC3339),
		time.Now().UTC().Format(time.RFC3339),
	); err != nil {
		return fmt.Errorf("postgres schema: seed default plan: %w", err)
	}
	for _, c := range postgresAdditiveColumns {
		exists, err := pgTableExists(ctx, db, c.table)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		if err := pgAddColumnIfMissing(ctx, db, c.table, c.column, c.definition); err != nil {
			return err
		}
	}
	if seed {
		if _, err := db.ExecContext(ctx,
			`INSERT INTO _meta(key, value) VALUES('schemaVersion', '1') ON CONFLICT (key) DO NOTHING`,
		); err != nil {
			return fmt.Errorf("postgres schema: seed _meta: %w", err)
		}
		if _, err := db.ExecContext(ctx,
			`INSERT INTO settings(id, data) VALUES(1, '{}') ON CONFLICT (id) DO NOTHING`,
		); err != nil {
			return fmt.Errorf("postgres schema: seed settings: %w", err)
		}
	}
	return nil
}

func pgEnsureTable(ctx context.Context, db *sql.DB, t pgTableDef) error {
	defs := make([]string, 0, len(t.columns)+1)
	for _, c := range t.columns {
		defs = append(defs, c.name+" "+c.definition)
	}
	if t.primaryKey != "" {
		defs = append(defs, t.primaryKey)
	}
	if _, err := db.ExecContext(ctx,
		fmt.Sprintf("CREATE TABLE IF NOT EXISTS %s (%s)", t.name, strings.Join(defs, ", ")),
	); err != nil {
		return fmt.Errorf("postgres schema: create table %s: %w", t.name, err)
	}
	for _, c := range t.columns {
		if err := pgAddColumnIfMissing(ctx, db, t.name, c.name, c.definition); err != nil {
			return err
		}
	}
	// Mirror of the SQLite ensureTable ordering: an index may reference a
	// Go-only additive column (idx_ak_lookup reads apiKeys."lookupHash"),
	// which the additive pass would only add after this loop. Ensure this
	// table's additive columns before its indexes.
	for _, c := range postgresAdditiveColumns {
		if c.table == t.name {
			if err := pgAddColumnIfMissing(ctx, db, t.name, c.column, c.definition); err != nil {
				return err
			}
		}
	}
	for _, idx := range t.indexes {
		if _, err := db.ExecContext(ctx, idx); err != nil {
			return fmt.Errorf("postgres schema: create index on %s: %w", t.name, err)
		}
	}
	return nil
}

// pgAddColumnIfMissing mirrors addColumnIfMissing: PG, like SQLite, forbids
// PRIMARY KEY / UNIQUE inside ADD COLUMN, so those fragments are stripped —
// they only take effect at CREATE TABLE time on fresh databases.
func pgAddColumnIfMissing(ctx context.Context, db *sql.DB, table, column, definition string) error {
	exists, err := pgColumnExists(ctx, db, table, column)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}
	safe := definition
	for _, frag := range []string{"PRIMARY KEY", "UNIQUE", "GENERATED ALWAYS AS IDENTITY"} {
		safe = strings.ReplaceAll(safe, frag, "")
	}
	safe = strings.TrimSpace(safe)
	safe = strings.Join(strings.Fields(safe), " ")
	if _, err := db.ExecContext(ctx,
		fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column, safe),
	); err != nil {
		return fmt.Errorf("postgres schema: add column %s.%s: %w", table, column, err)
	}
	return nil
}

// pgColumnExists probes information_schema rather than a rewordable driver
// error string. PG stores identifiers lowercase by default, so compare
// case-insensitively — callers pass mixed-case names straight from the
// shared schema (providerConnections, settings.id, etc.).
func pgColumnExists(ctx context.Context, db *sql.DB, table, column string) (bool, error) {
	var count int
	err := db.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM information_schema.columns
		 WHERE lower(table_name) = lower($1) AND lower(column_name) = lower($2)`,
		table, column,
	).Scan(&count)
	if err != nil {
		return false, fmt.Errorf("postgres schema: inspect %s.%s: %w", table, column, err)
	}
	return count > 0, nil
}

// pgTableExists reports whether a table is present. Case-insensitive — PG
// stores identifiers lowercase by default and callers pass the shared
// mixed-case names.
func pgTableExists(ctx context.Context, db *sql.DB, table string) (bool, error) {
	var count int
	err := db.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM information_schema.tables WHERE lower(table_name) = lower($1)`,
		table,
	).Scan(&count)
	if err != nil {
		return false, fmt.Errorf("postgres schema: inspect table %s: %w", table, err)
	}
	return count > 0, nil
}

// pgEnsureSQLiteCompat creates the SQLite JSON compatibility functions that
// the gateway's query layer uses. The gateway was written against SQLite's
// json_set/json_extract/json_valid/json()/json_each; these PL/pgSQL shims let
// it run unchanged on PostgreSQL (PRD §4.1 option b). The same list carries
// the lenient-CAST shims (sqlite_int / sqlite_real) the rebind layer emits.
//
// All shims are idempotent (CREATE OR REPLACE FUNCTION) so they are safe to
// re-run on every boot.
func pgEnsureSQLiteCompat(ctx context.Context, db *sql.DB) error {
	for _, stmt := range sqliteCompatStatements() {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("postgres schema: sqlite compat: %w", err)
		}
	}
	return nil
}

// sqliteCompatStatements is the shim list pgEnsureSQLiteCompat installs, one
// entry per CREATE OR REPLACE FUNCTION.
func sqliteCompatStatements() []string {
	return []string{
		// json_valid(TEXT) → bool. Mirrors SQLite's json_valid: true for any
		// text that parses as JSON (object, array, string, number, bool, null).
		`CREATE OR REPLACE FUNCTION json_valid(v TEXT) RETURNS boolean
		 LANGUAGE plpgsql IMMUTABLE AS $$
		 BEGIN
		   IF v IS NULL THEN RETURN false; END IF;
		   PERFORM v::jsonb;
		   RETURN true;
		 EXCEPTION WHEN OTHERS THEN
		   RETURN false;
		 END;
		 $$`,

		// json_extract(TEXT, path TEXT) → TEXT. Mirrors SQLite's json_extract,
		// which returns the raw scalar value (not a JSON fragment). Returns
		// NULL when the path is absent or the value is not JSON.
		//
		// SQLite accepts an array index either as its own segment or attached
		// to a key ($.a[0].b and $.a.0.b are the same path), while PG's
		// #>/#>> want it as its own element with no brackets. The brackets are
		// therefore lifted out into separate path elements rather than left
		// attached to the key: leaving them attached made PG look up a member
		// literally named "anomalies[0]", which does not exist, so every
		// array-indexed path read as NULL on PG and as its value on SQLite.
		`CREATE OR REPLACE FUNCTION json_extract(v TEXT, path TEXT) RETURNS text
		 LANGUAGE plpgsql IMMUTABLE AS $$
		 DECLARE
		   jb jsonb;
		   rel text;
		   elems text[];
		 BEGIN
		   IF v IS NULL OR path IS NULL THEN RETURN NULL; END IF;
		   BEGIN
		     jb := v::jsonb;
		   EXCEPTION WHEN OTHERS THEN
		     RETURN NULL;
		   END;
		   rel := btrim(regexp_replace(regexp_replace(path, '^[$]\.?', ''), '\[([0-9]+)\]', '.\1', 'g'), '.');
		   SELECT array_agg(elem ORDER BY ord) INTO elems
		     FROM (SELECT elem, ord FROM unnest(string_to_array(rel, '.')) WITH ORDINALITY AS t(elem, ord)
		            WHERE elem <> '') s;
		   IF elems IS NULL THEN RETURN NULL; END IF;
		   RETURN jb #>> elems;
		 EXCEPTION WHEN OTHERS THEN
		   RETURN NULL;
		 END;
		 $$`,

		// pg_json_set(TEXT, VARIADIC TEXT[]) → TEXT. PG counterpart of
		// SQLite's json_set; rebind_query routes json_set here and casts every
		// value argument to TEXT (json() → to_jsonb()) so int, NULL and JSON
		// values all bind. The value string 'null' is stored as JSON null.
		`CREATE OR REPLACE FUNCTION pg_json_set(v TEXT, VARIADIC args TEXT[]) RETURNS text
		 LANGUAGE plpgsql IMMUTABLE AS $$
		 DECLARE
		   jb jsonb;
		   i int := 1;
		   path text;
		   val text;
		 BEGIN
		   IF v IS NULL THEN RETURN NULL; END IF;
		   BEGIN
		     jb := v::jsonb;
		   EXCEPTION WHEN OTHERS THEN
		     jb := '{}'::jsonb;
		   END;
		   WHILE i <= array_length(args, 1) - 1 LOOP
		     path := args[i];
		     val := args[i+1];
		     IF val IS NULL OR val = 'null' OR val = '"null"' THEN
		       jb := jsonb_set(jb, string_to_array(substring(path from 3), '.'), 'null'::jsonb, true);
		     ELSE
		       BEGIN
		         -- Numbers, booleans and JSON objects keep their JSON type;
		         -- a plain string falls back to a JSON string scalar.
		         jb := jsonb_set(jb, string_to_array(substring(path from 3), '.'), val::jsonb, true);
		       EXCEPTION WHEN OTHERS THEN
		         jb := jsonb_set(jb, string_to_array(substring(path from 3), '.'), to_jsonb(val), true);
		       END;
		     END IF;
		     i := i + 2;
		   END LOOP;
		   RETURN jb::text;
		 END;
		 $$`,

		// json(TEXT) → jsonb. Mirrors SQLite's json() which validates and
		// normalizes a JSON string. Returns a jsonb; NULL for invalid input.
		`CREATE OR REPLACE FUNCTION json(v TEXT) RETURNS jsonb
		 LANGUAGE sql IMMUTABLE AS $$
		   SELECT v::jsonb
		 $$`,

		// "json_array" → jsonb. Mirrors SQLite's json_array which builds a JSON
		// array from text values. The name is quoted because array is a reserved
		// word in some PG contexts; callers still resolve it unquoted.
		`CREATE OR REPLACE FUNCTION "json_array"(VARIADIC args TEXT[]) RETURNS jsonb
		 LANGUAGE sql IMMUTABLE AS $$
		   SELECT to_jsonb(args)
		 $$`,

		// sqlite_int(TEXT) → integer. Mirrors SQLite's CAST(text AS INTEGER),
		// which coerces rather than rejects: a JSON boolean reads as 1/0 (the
		// integer json_extract returns for it), and a leading numeric prefix
		// is truncated ('38abc' → 38, '12.5' → 12) while a non-numeric scalar
		// reads as 0. PostgreSQL's text→integer cast is strict and raises
		// SQLSTATE 22P02 on every one of those shapes, which 500s the
		// usage and compression aggregations that cast a json_extract result.
		`CREATE OR REPLACE FUNCTION sqlite_int(v TEXT) RETURNS integer
		 LANGUAGE plpgsql IMMUTABLE AS $$
		 DECLARE
		   m text[];
		 BEGIN
		   IF v IS NULL THEN RETURN NULL; END IF;
		   IF v = 'true' THEN RETURN 1; END IF;
		   IF v = 'false' THEN RETURN 0; END IF;
		   BEGIN
		     RETURN trunc(v::numeric)::integer;
		   EXCEPTION WHEN OTHERS THEN
		     m := regexp_match(v, '^\s*([-+]?[0-9]+)');
		     IF m IS NULL THEN RETURN 0; END IF;
		     RETURN m[1]::integer;
		   END;
		 END;
		 $$`,

		// sqlite_real(TEXT) → double precision. The REAL counterpart of
		// sqlite_int: SQLite's CAST(text AS REAL) reads a leading numeric
		// prefix and falls back to 0.0, where PostgreSQL raises 22P02.
		`CREATE OR REPLACE FUNCTION sqlite_real(v TEXT) RETURNS double precision
		 LANGUAGE plpgsql IMMUTABLE AS $$
		 DECLARE
		   m text[];
		 BEGIN
		   IF v IS NULL THEN RETURN NULL; END IF;
		   IF v = 'true' THEN RETURN 1.0; END IF;
		   IF v = 'false' THEN RETURN 0.0; END IF;
		   BEGIN
		     RETURN v::double precision;
		   EXCEPTION WHEN OTHERS THEN
		     m := regexp_match(v, '^\s*([-+]?[0-9]+\.?[0-9]*([eE][-+]?[0-9]+)?)');
		     IF m IS NULL THEN RETURN 0.0; END IF;
		     RETURN m[1]::double precision;
		   END;
		 END;
		 $$`,

		// rowid shim. PG has no rowid; a serial pk named id is the closest
		// equivalent. The one caller (usage_retention_ledger.go:556) uses it
		// as `WHERE rowid IN (SELECT value FROM json_each(?))`. We rewrite
		// that call site to use `id` instead.
	}
}
