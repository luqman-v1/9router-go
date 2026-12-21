package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// tableDef mirrors one entry of upstream schema.js TABLES: the declarative
// current schema consumed by syncSchemaFromTables(). Column definitions are
// kept verbatim so a Go-bootstrapped database stays readable/writable by the
// upstream Next.js application and vice versa.
type tableDef struct {
	name       string
	columns    [][2]string // {name, definition}
	primaryKey string      // extra table-level constraint, e.g. PRIMARY KEY (scope, key)
	indexes    []string
}

// EnsureLedgerTables creates the Go-only tables the ledger retention needs.
// Exported for the same reason as EnsureKeiRouterTables: a test fixture that
// builds only the upstream core schema still gets the shape the runtime queries.
func EnsureLedgerTables(db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("usage ledger tables: nil db")
	}
	for _, t := range usageLedgerTables {
		if err := ensureTable(db, t); err != nil {
			return err
		}
	}
	return nil
}

// EnsureCoreSchema brings the database the gateway opened to the shape the
// runtime expects. The engine is derived from db's own driver so a handle
// opened outside InitGlobalDatabase (the dbmigrate CLI, ad-hoc tests) picks
// the right path too.
func EnsureCoreSchema(db *sql.DB) error {
	return ensureSchema(db, engineOfHandle(db))
}

// engineOfHandle inspects db's concrete driver type to pick an engine. The
// process-wide handle opened by InitGlobalDatabase already records its engine
// in CurrentEngine, but a handle opened directly (dbmigrate, tests) does not,
// so we sniff the driver. pgx/stdlib registers *stdlib.Driver; modernc
// registers *sqlite.Driver.
func engineOfHandle(db *sql.DB) Engine {
	if db == nil {
		return EngineSQLite
	}
	drv := db.Driver()
	if drv == nil {
		return EngineSQLite
	}
	typeStr := fmt.Sprintf("%T", drv)
	if strings.Contains(typeStr, "stdlib") || strings.Contains(typeStr, "pgx") {
		return EnginePostgres
	}
	return EngineSQLite
}

// ensureSchema is the single engine dispatch point for schema bootstrap.
// SQLite keeps the EnsureCoreSchemaSQLite path unchanged; PostgreSQL uses the
// mirror DDL in schema_postgres.go.
func ensureSchema(db *sql.DB, engine Engine) error {
	if engine == EnginePostgres {
		return schemaPostgres(context.Background(), db)
	}
	return ensureSchemaSQLite(db)
}

// ensureSchemaSQLite is the historical SQLite bootstrap, byte-for-byte what
// EnsureCoreSchema did before PostgreSQL became a supported engine.
func ensureSchemaSQLite(db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("core schema: nil db")
	}
	for _, t := range coreSchema() {
		if err := ensureTable(db, t); err != nil {
			return err
		}
	}

	// Indexes that a measured plan replaced. This is the one destructive
	// statement in the bootstrap, and it is here because leaving them costs
	// every insert to maintain an index SQLite never reads: against a 300k-run
	// ledger the timestamp-led composites were not chosen for any analytics
	// statement, while each of them still had to be updated on every write.
	//
	// It drops only indexes this build created and no query references any
	// more. A user's rows, columns and every other index are untouched — this
	// is a schema object, not data.
	for _, superseded := range supersededIndexes {
		if _, err := db.Exec(superseded); err != nil {
			return fmt.Errorf("core schema: drop superseded index: %w", err)
		}
	}
	if err := EnsureKeiRouterTables(db); err != nil {
		return err
	}
	if err := EnsureLedgerTables(db); err != nil {
		return err
	}
	if err := EnsureTeamTables(db); err != nil {
		return err
	}
	if err := EnsureThoughtSignatureTables(db); err != nil {
		return err
	}
	if err := EnsureJobRegistryTables(db); err != nil {
		return err
	}
	if err := EnsureAgentSessionTables(db); err != nil {
		return err
	}
	if err := EnsureModelIntelligenceTables(db); err != nil {
		return err
	}
	if err := EnsurePromptTemplateTables(db); err != nil {
		return err
	}
	if err := EnsureAssessmentTables(db); err != nil {
		return err
	}
	if err := EnsureTrustEventTables(db); err != nil {
		return err
	}
	if err := EnsureAdditiveColumns(db); err != nil {
		return err
	}
	if _, err := db.Exec(
		`INSERT OR IGNORE INTO _meta(key, value) VALUES('schemaVersion', '1')`,
	); err != nil {
		return fmt.Errorf("core schema: seed _meta: %w", err)
	}
	if _, err := db.Exec(
		`INSERT OR IGNORE INTO settings(id, data) VALUES(1, '{}')`,
	); err != nil {
		return fmt.Errorf("core schema: seed settings: %w", err)
	}
	if err := BackfillCompressionAnalytics(context.Background(), db); err != nil {
		return err
	}
	return nil
}

// EnsureAdditiveColumns adds the Go-only columns to a database whose tables
// were created from the upstream core schema alone. Exported so test fixtures
// get the same shape as a real database instead of silently missing the
// round-robin bookkeeping columns or the KeiRouter per-key columns.
//
// A column whose table does not exist is skipped rather than treated as an
// error. In production EnsureCoreSchema has created every core table before
// this runs, so nothing is ever skipped; a test fixture that deliberately
// builds only the tables it exercises has no use for the other columns, and
// failing the whole pass over them would break fixtures testing unrelated
// behaviour.
func EnsureAdditiveColumns(db *sql.DB) error {
	for _, c := range goOnlyColumns {
		exists, err := tableExistsOnDB(db, c[0])
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		if err := addColumnIfMissing(db, c[0], c[1], c[2]); err != nil {
			return err
		}
	}
	return nil
}

// tableExistsOnDB reports whether a table is present, probed through the
// catalog of the engine db belongs to: sqlite_master on SQLite,
// information_schema on PostgreSQL. Probing a catalog that actually exists on
// this engine is what keeps "the table is absent" distinguishable from "this
// probe failed" — a probe of sqlite_master on PostgreSQL errors with
// relation "sqlite_master" does not exist (42P01) and every caller reads that
// as an answer instead of a failure.
func tableExistsOnDB(db *sql.DB, table string) (bool, error) {
	if engineOfHandle(db) == EnginePostgres {
		return pgTableExists(context.Background(), db, table)
	}
	var count int
	err := db.QueryRow(
		`SELECT COUNT(1) FROM sqlite_master WHERE type = 'table' AND name = ?`, table,
	).Scan(&count)
	if err != nil {
		return false, fmt.Errorf("core schema: inspect table %s: %w", table, err)
	}
	return count > 0, nil
}

// EnsureKeiRouterTables creates the Go-only tables backing the KeiRouter port
// (per-key model access, guardrail policies, guardrail audit logs). Exported so
// a test fixture that only builds the upstream core tables still gets the full
// runtime shape instead of failing on a missing table at the first query.
func EnsureKeiRouterTables(db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("keirouter tables: nil db")
	}
	for _, t := range keiRouterTables {
		if err := ensureTable(db, t); err != nil {
			return err
		}
	}
	// The default plan is part of the table's shape, not operator data: every
	// path that creates the plans table also guarantees the row exists, so a
	// key assigned to "default" always resolves to a plan instead of silently
	// reading as unplanned. INSERT OR IGNORE keeps it stable across boots.
	if _, err := db.Exec( //nolint:noctx
		`INSERT OR IGNORE INTO plans (id, tenant_id, name, description, limit_micros, limit_tokens, rpm_limit, tpm_limit, concurrency_limit, period, alert_pct, hard_cutoff, allowed_models, created_at, updated_at)
		 VALUES ('default', 'default', 'Default', 'Default plan for existing keys', 0, 0, 0, 0, 0, 'monthly', 80, 0, '', ?, ?)`,
		time.Now().UTC().Format(time.RFC3339),
		time.Now().UTC().Format(time.RFC3339),
	); err != nil {
		return fmt.Errorf("keirouter tables: seed default plan: %w", err)
	}
	return nil
}

// EnsureJobRegistryTables creates the Go-only tables backing the background
// job registry (issue #2708). Exported for the same reason as
// EnsureKeiRouterTables: a test fixture that builds only the upstream core
// schema still gets the shape the runtime queries.
func EnsureJobRegistryTables(db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("job registry tables: nil db")
	}
	for _, t := range jobRegistryTables {
		if err := ensureTable(db, t); err != nil {
			return err
		}
	}
	return nil
}

// EnsureAssessmentTables creates the Go-only table backing the connection
// assessment engine (issue #2683). Exported for the same reason as
// EnsureJobRegistryTables: a test fixture that builds only the upstream core
// schema still gets the shape the runtime queries.
func EnsureAssessmentTables(db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("assessment tables: nil db")
	}
	for _, t := range assessmentTables {
		if err := ensureTable(db, t); err != nil {
			return err
		}
	}
	return nil
}

// EnsureAgentSessionTables creates the Go-only table backing per-agent-session
// usage aggregation (issue #2710). Exported for the same reason as
// EnsureJobRegistryTables: a test fixture that builds only the upstream core
// schema still gets the shape the runtime queries.
func EnsureAgentSessionTables(db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("agent session tables: nil db")
	}
	for _, t := range agentSessionTables {
		if err := ensureTable(db, t); err != nil {
			return err
		}
	}
	return nil
}

// EnsureTrustEventTables creates the Go-only table backing the trust inbox
// (issue #2664). Exported for the same reason as EnsureJobRegistryTables: a
// test fixture that builds only the upstream core schema still gets the shape
// the runtime queries.
func EnsureTrustEventTables(db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("trust event tables: nil db")
	}
	for _, t := range trustEventTables {
		if err := ensureTable(db, t); err != nil {
			return err
		}
	}
	return nil
}

// EnsureModelIntelligenceTables creates the Go-only table backing model
// intelligence scores (issue #2678). Exported for the same reason as
// EnsureAgentSessionTables: a test fixture that builds only the upstream core
// schema still gets the shape the runtime queries.
func EnsureModelIntelligenceTables(db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("model intelligence tables: nil db")
	}
	for _, t := range modelIntelligenceTables {
		if err := ensureTable(db, t); err != nil {
			return err
		}
	}
	return nil
}

// EnsureTeamTables creates the Go-only tables backing the teams feature
// (issue #2676). Exported for the same reason as EnsureKeiRouterTables: a
// test fixture that builds only the upstream core schema still gets the
// shape the runtime queries.
func EnsureTeamTables(db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("team tables: nil db")
	}
	for _, t := range teamTables {
		if err := ensureTable(db, t); err != nil {
			return err
		}
	}
	return nil
}

// ensureTable is the SQLite + PG table-shape applier.
func ensureTable(db *sql.DB, t tableDef) error {
	defs := make([]string, 0, len(t.columns)+1)
	for _, c := range t.columns {
		defs = append(defs, c[0]+" "+c[1])
	}
	if t.primaryKey != "" {
		defs = append(defs, t.primaryKey)
	}
	if _, err := db.Exec(
		fmt.Sprintf("CREATE TABLE IF NOT EXISTS %s (%s)", t.name, strings.Join(defs, ", ")),
	); err != nil {
		return fmt.Errorf("core schema: create table %s: %w", t.name, err)
	}
	for _, c := range t.columns {
		if err := addColumnIfMissing(db, t.name, c[0], c[1]); err != nil {
			return err
		}
	}
	// An index may reference a Go-only additive column (idx_ak_lookup reads
	// apiKeys.lookupHash), which the additive pass would only add after this
	// loop — so a fresh or legacy bootstrap failed with "no such column".
	// Ensure this table's additive columns before its indexes.
	for _, c := range goOnlyColumns {
		if c[0] == t.name {
			if err := addColumnIfMissing(db, t.name, c[1], c[2]); err != nil {
				return err
			}
		}
	}
	for _, idx := range t.indexes {
		if _, err := db.Exec(idx); err != nil {
			return fmt.Errorf("core schema: create index on %s: %w", t.name, err)
		}
	}
	return nil
}

// addColumnIfMissing ports the upstream sync guard: SQLite forbids PRIMARY
// KEY / UNIQUE inside ADD COLUMN, so those fragments are stripped — they
// only take effect at CREATE TABLE time on fresh databases.
func addColumnIfMissing(db *sql.DB, table, column, definition string) error {
	rows, err := db.Query(fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return fmt.Errorf("core schema: inspect %s: %w", table, err)
	}
	defer rows.Close()
	var (
		cid, notNull, pk int
		name, colType    string
		dflt             sql.NullString
	)
	for rows.Next() {
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return fmt.Errorf("core schema: scan %s columns: %w", table, err)
		}
		if name == column {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("core schema: read %s columns: %w", table, err)
	}
	safe := definition
	for _, frag := range []string{"PRIMARY KEY AUTOINCREMENT", "PRIMARY KEY", "UNIQUE"} {
		safe = strings.ReplaceAll(safe, frag, "")
	}
	safe = strings.TrimSpace(safe)
	safe = strings.Join(strings.Fields(safe), " ")
	if _, err := db.Exec(
		fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column, safe),
	); err != nil {
		return fmt.Errorf("core schema: add column %s.%s: %w", table, column, err)
	}
	return nil
}
