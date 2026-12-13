package db

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	"9router/proxy/internal/audit"
	"9router/proxy/internal/handlerutil"
)

// The differential half of every test in this file runs the same assertion set
// against a live PostgreSQL 16 named by TEST_PG_DSN, because these bugs are
// invisible on SQLite: the schema probes and the per-engine SQL were written
// for SQLite only, so CI with SQLite alone passed on every one of them.
//
// TEST_PG_DSN is unset in CI's SQLite jobs, so the PostgreSQL half skips there
// and the SQLite half still runs. The pg-smoke workflow runs the same names
// with the variable set.

// pgProbeRepo opens the PostgreSQL database named by TEST_PG_DSN, applies the
// production schema bootstrap to it, and returns a Repo over it. It skips the
// test when the variable is unset.
func pgProbeRepo(t *testing.T) *Repo {
	t.Helper()
	dsn := os.Getenv("TEST_PG_DSN")
	if dsn == "" {
		t.Skip("TEST_PG_DSN not set: the PostgreSQL half of this differential needs a live PG16")
	}
	db, err := OpenDatabase(dsn)
	if err != nil {
		t.Fatalf("open pg: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := EnsureCoreSchema(db); err != nil {
		t.Fatalf("EnsureCoreSchema(pg): %v", err)
	}
	return NewRepo(db)
}

// pgProbeCleanup removes the rows a differential test wrote. The tests share
// one live server, so every row carries the pgprobe- prefix and no statement
// here is allowed to touch anything else.
func pgProbeCleanup(t *testing.T, r *Repo, stmts ...string) {
	t.Helper()
	for _, stmt := range stmts {
		if _, err := r.db.Exec(stmt); err != nil {
			t.Fatalf("pg cleanup %q: %v", stmt, err)
		}
	}
}

func mustExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("exec failed: %v", err)
	}
}

func countWhere(t *testing.T, db *sql.DB, table, column, value string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(
		`SELECT COUNT(1) FROM `+table+` WHERE `+column+` = ?`, value,
	).Scan(&n); err != nil {
		t.Fatalf("count %s.%s: %v", table, column, err)
	}
	return n
}

// seedProbeKey writes one apiKeys row. isActive is left to its column
// default: the column is INTEGER on SQLite and BOOLEAN on PostgreSQL, so a
// single literal cannot bind to both engines (the dashboard's CreateApiKey
// hard-codes 1 and is out of scope for this PR).
func seedProbeKey(t *testing.T, r *Repo, id, key string) {
	t.Helper()
	mustExec(t, r.db,
		`INSERT INTO apiKeys (id, key, name, machineId, createdAt) VALUES (?, ?, 'Key', 'machine', ?)`,
		id, key, time.Now().UTC().Format(time.RFC3339))
}

// TestRenameProviderNodeCarriesReferences is #2052: a rename moved the node but
// not its history, because the probe that decides whether the history tables
// exist read sqlite_master — a table PostgreSQL does not have. The probe
// failed, the transaction aborted, and every history row stayed under the old
// id.
func TestRenameProviderNodeCarriesReferences(t *testing.T) {
	run := func(t *testing.T, r *Repo) {
		const oldID = "pgprobe-node"
		const newID = "pgprobe-node-renamed"
		now := time.Now().UTC().Format(time.RFC3339)
		mustExec(t, r.db,
			`INSERT INTO providerNodes (id, type, name, data, createdAt, updatedAt)
			 VALUES (?, 'openai-compatible', 'Node', '{"prefix":"pn"}', ?, ?)`, oldID, now, now)
		mustExec(t, r.db,
			`INSERT INTO providerConnections (id, provider, authType, data, createdAt, updatedAt)
			 VALUES ('pgprobe-conn', ?, 'apikey', '{"apiKey":"x"}', ?, ?)`, oldID, now, now)
		mustExec(t, r.db,
			`INSERT INTO kv (scope, key, value) VALUES ('customModels', ?, ?)`,
			oldID+`|m1|llm`, `{"providerAlias":"`+oldID+`","id":"m1","type":"llm"}`)
		mustExec(t, r.db,
			`INSERT INTO usageHistory (id, timestamp, provider, model, connectionId, apiKey, clientKey, endpoint, promptTokens, completionTokens, cost, status, tokens, meta)
			 VALUES (900001, ?, ?, 'm1', 'pgprobe-conn', 'k', 'k', '/v1', 1, 2, 0, 'success', '{}', '')`, now, oldID)
		mustExec(t, r.db,
			`INSERT INTO requestDetails (id, timestamp, provider, model, connectionId, status, data)
			 VALUES ('pgprobe-req', ?, ?, 'm1', 'pgprobe-conn', 'success', '{}')`, now, oldID)

		if _, err := r.RenameProviderNode(oldID, newID); err != nil {
			t.Fatalf("RenameProviderNode(%s, %s): %v", oldID, newID, err)
		}
		if got := countWhere(t, r.db, "usageHistory", "provider", newID); got != 1 {
			t.Errorf("usageHistory rows under %s = %d, want 1 (history stranded under the old id)", newID, got)
		}
		if got := countWhere(t, r.db, "requestDetails", "provider", newID); got != 1 {
			t.Errorf("requestDetails rows under %s = %d, want 1", newID, got)
		}
		if got := countWhere(t, r.db, "providerConnections", "provider", newID); got != 1 {
			t.Errorf("providerConnections rows under %s = %d, want 1", newID, got)
		}
		var customNew int
		if err := r.db.QueryRow(
			`SELECT COUNT(1) FROM kv WHERE scope = 'customModels' AND key = ?`, newID+`|m1|llm`,
		).Scan(&customNew); err != nil {
			t.Fatalf("count customModels: %v", err)
		}
		if customNew != 1 {
			t.Errorf("customModels rows under %s = %d, want 1", newID, customNew)
		}
	}

	t.Run("sqlite", func(t *testing.T) {
		run(t, openEphemeralSchemaDB(t))
	})
	t.Run("postgres", func(t *testing.T) {
		r := pgProbeRepo(t)
		t.Cleanup(func() {
			pgProbeCleanup(t, r,
				`DELETE FROM kv WHERE key LIKE 'pgprobe-%'`,
				`DELETE FROM usageHistory WHERE id >= 900000`,
				`DELETE FROM requestDetails WHERE id LIKE 'pgprobe-%'`,
				`DELETE FROM providerConnections WHERE id LIKE 'pgprobe-%'`,
				`DELETE FROM providerNodes WHERE id LIKE 'pgprobe-%'`,
			)
		})
		run(t, r)
	})
}

// TestPlansTableProbeAnswersOnBothEngines is #2053: HasPlansTable and the
// missing-table classifier probed sqlite_master, so on PostgreSQL they errored
// instead of answering, and ErrNoPlansTable was unreachable — a failed plan
// read could not be told apart from a database that simply predates the table.
func TestPlansTableProbeAnswersOnBothEngines(t *testing.T) {
	run := func(t *testing.T, r *Repo) {
		if !r.HasPlansTable() {
			t.Error("HasPlansTable() = false on a bootstrapped database, want true")
		}
		if missing, err := r.plansTableMissing(); err != nil || missing {
			t.Errorf("plansTableMissing() = (%v, %v), want (false, nil)", missing, err)
		}
		// The table is present, so a failed read stays the original error: a
		// real storage failure must not read as a database without plans.
		if err := r.classifyPlanReadError(errors.New("read failed")); err == nil || err.Error() != "read failed" {
			t.Errorf("classifyPlanReadError with the table present = %v, want the original error", err)
		}

		// Drop the table and the probes must report absence, not a failure.
		mustExec(t, r.db, `DROP TABLE plans`)
		if r.HasPlansTable() {
			t.Error("HasPlansTable() = true after DROP TABLE plans, want false")
		}
		missing, err := r.plansTableMissing()
		if err != nil || !missing {
			t.Errorf("plansTableMissing() after drop = (%v, %v), want (true, nil)", missing, err)
		}
		if err := r.classifyPlanReadError(errors.New("read failed")); !errors.Is(err, ErrNoPlansTable) {
			t.Errorf("classifyPlanReadError with the table dropped = %v, want ErrNoPlansTable", err)
		}
		if _, err := r.GetPlan("default"); !errors.Is(err, ErrNoPlansTable) {
			t.Errorf("GetPlan(default) with the table dropped = %v, want ErrNoPlansTable", err)
		}
		// Restore the bootstrap so the next test in this package has the table.
		if err := EnsureCoreSchema(r.db); err != nil {
			t.Fatalf("restore schema: %v", err)
		}
	}

	t.Run("sqlite", func(t *testing.T) {
		run(t, openEphemeralSchemaDB(t))
	})
	t.Run("postgres", func(t *testing.T) {
		run(t, pgProbeRepo(t))
	})
}

// TestDefaultPlanResolvesForKeyOnBothEngines is #2054: the PostgreSQL
// bootstrap created the plans table but never inserted the default row that
// EnsureKeiRouterTables seeds on SQLite, so a key on "default" resolved to no
// plan at all and the API-key policy union dropped the plan's grant.
func TestDefaultPlanResolvesForKeyOnBothEngines(t *testing.T) {
	run := func(t *testing.T, r *Repo) {
		plan, err := r.GetPlan("default")
		if err != nil {
			t.Fatalf("GetPlan(default): %v", err)
		}
		if plan.Name != "Default" || plan.Period != PlanPeriodMonthly {
			t.Errorf("default plan = (%q, %q), want (Default, %q)", plan.Name, plan.Period, PlanPeriodMonthly)
		}
		if plan.HardCutoff {
			t.Error("default plan must not hard-cut off: it would change existing installs")
		}

		seedProbeKey(t, r, "pgprobe-key", "pgprobe-secret-0001")
		if err := r.SetApiKeyPlan("pgprobe-key", "default"); err != nil {
			t.Fatalf("SetApiKeyPlan: %v", err)
		}
		plans, err := r.GetPlansForKeys([]string{"pgprobe-key"})
		if err != nil {
			t.Fatalf("GetPlansForKeys: %v", err)
		}
		resolved, ok := plans["pgprobe-key"]
		if !ok || resolved.ID != "default" {
			t.Errorf("key on the default plan resolved to %+v (present=%v), want the default plan", resolved, ok)
		}

		// The plan columns are BOOLEAN on PostgreSQL and 0/1 INTEGER on
		// SQLite, so a write that binds SQLite's literal fails on PG and a
		// read that scans into an int fails on PG too.
		if err := r.CreatePlan(Plan{
			ID: "pgprobe-plan", TenantID: "default", Name: "Probe", Period: PlanPeriodMonthly,
			HardCutoff: true, AllowedModels: []string{"gpt-4o"},
		}); err != nil {
			t.Fatalf("CreatePlan: %v", err)
		}
		written, err := r.GetPlan("pgprobe-plan")
		if err != nil {
			t.Fatalf("GetPlan(pgprobe-plan): %v", err)
		}
		if !written.HardCutoff {
			t.Error("hard_cutoff was lost across write and read on this engine")
		}
	}

	t.Run("sqlite", func(t *testing.T) {
		run(t, openEphemeralSchemaDB(t))
	})
	t.Run("postgres", func(t *testing.T) {
		r := pgProbeRepo(t)
		t.Cleanup(func() {
			pgProbeCleanup(t, r,
				`DELETE FROM apiKeys WHERE id LIKE 'pgprobe-%'`,
				`DELETE FROM plans WHERE id LIKE 'pgprobe-%'`,
			)
		})
		run(t, r)
	})
}

// TestRequestDetailLoopWarningArrayPath is #2055: the dashboard's loop warning
// falls back to '$.anomalies[0].message', an array-indexed JSON path. The
// PostgreSQL json_extract shim split the path on dots only, so it looked up a
// member literally named "anomalies[0]" and returned NULL, while SQLite
// returned "loop detected".
func TestRequestDetailLoopWarningArrayPath(t *testing.T) {
	run := func(t *testing.T, r *Repo) {
		const detailID = "pgprobe-loop-req"
		now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
		data := `{"provider":"openai","model":"gpt-4o","latency":{"ttft":10,"total":400},` +
			`"tokens":{"prompt_tokens":1,"completion_tokens":2},` +
			`"anomalies":[{"message":"loop detected","kind":"repeat"}]}`
		mustExec(t, r.db,
			`INSERT INTO requestDetails (id, timestamp, provider, model, connectionId, status, data)
			 VALUES (?, ?, 'openai', 'gpt-4o', 'pgprobe-conn', 'error', ?)`, detailID, now, data)

		rows, total, err := r.GetRequestDetailsPaged(context.Background(), 50, 0, "")
		if err != nil {
			t.Fatalf("GetRequestDetailsPaged: %v", err)
		}
		if total != 1 || len(rows) != 1 {
			t.Fatalf("paged details = (%d rows, %d total), want (1, 1)", len(rows), total)
		}
		if rows[0].LoopWarning != "loop detected" {
			t.Errorf("LoopWarning = %q, want %q (the array-indexed path read as NULL)", rows[0].LoopWarning, "loop detected")
		}
		if rows[0].LatencyTotal != 400 {
			t.Errorf("LatencyTotal = %d, want 400 (the dotted paths must keep working)", rows[0].LatencyTotal)
		}
	}

	t.Run("sqlite", func(t *testing.T) {
		run(t, openEphemeralSchemaDB(t))
	})
	t.Run("postgres", func(t *testing.T) {
		r := pgProbeRepo(t)
		t.Cleanup(func() {
			pgProbeCleanup(t, r, `DELETE FROM requestDetails WHERE id LIKE 'pgprobe-%'`)
		})
		run(t, r)
	})
}

// TestAuditQueryCaseFoldsOnBothEngines is #2058: the audit search matched with
// LIKE. SQLite's LIKE folds ASCII case, PostgreSQL's does not, so the same
// operator query returned every row on SQLite and none on PostgreSQL.
func TestAuditQueryCaseFoldsOnBothEngines(t *testing.T) {
	run := func(t *testing.T, r *Repo) {
		now := time.Now().UTC()
		entries := []audit.Entry{
			{
				ID: "pgprobe-audit-1", TenantID: AuditTenant, Actor: "operator", ActorType: "dashboard",
				Action: "settings.update", Target: "k1", ResourceType: "settings", Outcome: "success",
				Severity: "INFO", ClientIP: "127.0.0.1", HTTPMethod: "PUT", HTTPRoute: "/api/settings",
				StatusCode: 200, Detail: "{}", CreatedAt: now,
			},
			{
				ID: "pgprobe-audit-2", TenantID: AuditTenant, Actor: "operator", ActorType: "dashboard",
				Action: "SETTINGS.UPDATE", Target: "k2", ResourceType: "settings", Outcome: "success",
				Severity: "INFO", ClientIP: "127.0.0.1", HTTPMethod: "PUT", HTTPRoute: "/api/settings",
				StatusCode: 200, Detail: "{}", CreatedAt: now.Add(time.Second),
			},
		}
		if err := r.Audit().BatchInsert(context.Background(), entries); err != nil {
			t.Fatalf("BatchInsert: %v", err)
		}

		rows, err := r.Audit().List(context.Background(), AuditFilter{Query: "SETTINGS.UPDATE"})
		if err != nil {
			t.Fatalf("List(query): %v", err)
		}
		if len(rows) != 2 {
			t.Errorf("List(Query=%q) = %d rows, want 2 (both case spellings)", "SETTINGS.UPDATE", len(rows))
		}

		// The action prefix filter carries the same case folding.
		rows, err = r.Audit().List(context.Background(), AuditFilter{Action: "settings.*"})
		if err != nil {
			t.Fatalf("List(action): %v", err)
		}
		if len(rows) != 2 {
			t.Errorf("List(Action=%q) = %d rows, want 2", "settings.*", len(rows))
		}

		// An exact filter stays exact: it is an equality, not a LIKE.
		rows, err = r.Audit().List(context.Background(), AuditFilter{Action: "settings.update"})
		if err != nil {
			t.Fatalf("List(exact action): %v", err)
		}
		if len(rows) != 1 {
			t.Errorf("List(Action=%q) = %d rows, want 1", "settings.update", len(rows))
		}
	}

	t.Run("sqlite", func(t *testing.T) {
		run(t, openEphemeralSchemaDB(t))
	})
	t.Run("postgres", func(t *testing.T) {
		r := pgProbeRepo(t)
		t.Cleanup(func() {
			pgProbeCleanup(t, r, `DELETE FROM audit_log WHERE id LIKE 'pgprobe-%'`)
		})
		run(t, r)
	})
}

// TestPruneUsageHistoryRunsOnBothEngines is #2060: the ledger prune never ran on
// PostgreSQL. It probed sqlite_master for providerNodes, which failed with
// 42P01, and the chunk delete read its rowids through json_each, whose
// PostgreSQL value is json and cannot be CAST to an integer (42846).
func TestPruneUsageHistoryRunsOnBothEngines(t *testing.T) {
	run := func(t *testing.T, r *Repo) {
		ctx := context.Background()
		const rawKey = "pgprobe-raw-key-0001"
		masked := handlerutil.MaskAPIKey(rawKey)
		seedProbeKey(t, r, "pgprobe-key", rawKey)
		now := time.Now().UTC().Truncate(time.Second)
		mustExec(t, r.db,
			`INSERT INTO providerNodes (id, type, name, data, createdAt, updatedAt)
			 VALUES ('pgprobe-node', 'openai-compatible', 'Node', '{"prefix":"pn"}', ?, ?)`,
			now.Format(time.RFC3339), now.Format(time.RFC3339))

		// Three doomed rows, each 10 tokens, attributed to both the key and
		// the node; one survivor inside the window.
		for i := range 3 {
			seedPruneRow(t, r.db, int64(900001+i), "pgprobe-node", masked, "upstream-cred", 8, 2,
				now.Add(-40*24*time.Hour))
		}
		seedPruneRow(t, r.db, 900099, "pgprobe-node", masked, "upstream-cred", 5, 5, now.Add(-time.Hour))

		res, err := r.PruneUsageHistory(ctx, 30*24*time.Hour)
		if err != nil {
			t.Fatalf("PruneUsageHistory: %v", err)
		}
		if res.Rows != 3 {
			t.Errorf("pruned rows = %d, want 3", res.Rows)
		}
		// 3 rows x 10 tokens carried into each of the two carryover tables.
		if res.CarriedTokens != 60 {
			t.Errorf("carried tokens = %d, want 60 (30 key + 30 provider)", res.CarriedTokens)
		}
		if got := countWhere(t, r.db, "usageHistory", "id", "900099"); got != 1 {
			t.Errorf("surviving row present = %d, want 1", got)
		}
		var keyCarry, nodeCarry int64
		if err := r.db.QueryRow(
			`SELECT tokens FROM usageLedgerCarryover WHERE keyId = 'pgprobe-key'`,
		).Scan(&keyCarry); err != nil {
			t.Fatalf("read key carryover: %v", err)
		}
		if keyCarry != 30 {
			t.Errorf("key carryover = %d, want 30", keyCarry)
		}
		if err := r.db.QueryRow(
			`SELECT tokens FROM providerLedgerCarryover WHERE providerId = 'pgprobe-node'`,
		).Scan(&nodeCarry); err != nil {
			t.Fatalf("read provider carryover: %v", err)
		}
		if nodeCarry != 30 {
			t.Errorf("provider carryover = %d, want 30", nodeCarry)
		}
	}

	t.Run("sqlite", func(t *testing.T) {
		run(t, openEphemeralSchemaDB(t))
	})
	t.Run("postgres", func(t *testing.T) {
		r := pgProbeRepo(t)
		t.Cleanup(func() {
			pgProbeCleanup(t, r,
				`DELETE FROM usageHistory WHERE id >= 900000`,
				`DELETE FROM apiKeys WHERE id LIKE 'pgprobe-%'`,
				`DELETE FROM providerNodes WHERE id LIKE 'pgprobe-%'`,
				`DELETE FROM usageLedgerCarryover WHERE keyId LIKE 'pgprobe-%'`,
				`DELETE FROM providerLedgerCarryover WHERE providerId LIKE 'pgprobe-%'`,
			)
		})
		run(t, r)
	})
}

// seedPruneRow inserts one usageHistory row with an explicit id, the given
// provider node and both client-key spellings.
func seedPruneRow(t *testing.T, db *sql.DB, id int64, provider, clientKey, apiKey string, prompt, compl int, at time.Time) {
	t.Helper()
	ts := at.UTC().Format(time.RFC3339)
	mustExec(t, db,
		`INSERT INTO usageHistory (id, timestamp, provider, model, connectionId, apiKey, clientKey, endpoint, promptTokens, completionTokens, cost, status, tokens, meta)
		 VALUES (?, ?, ?, 'gpt-4o', 'pgprobe-conn', ?, ?, '/v1/chat/completions', ?, ?, 0, 'success', '{}', '')`,
		id, ts, provider, apiKey, clientKey, prompt, compl)
}

// TestPostgresBootstrapWithoutRebind drives the schema bootstrap the way
// dbmigrate's import path does: a raw pgx handle, no rebind connector. Every
// `?` left in schema_postgres.go is a syntax error on that path while the
// gateway's own queries work, so this is the only place a leak can be caught
// before a release. It also re-checks the default-plan seed, which is the
// statement that leaked.
func TestPostgresBootstrapWithoutRebind(t *testing.T) {
	dsn := os.Getenv("TEST_PG_DSN")
	if dsn == "" {
		t.Skip("TEST_PG_DSN not set: this bootstrap needs a live PG16")
	}
	ctx := context.Background()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open pg: %v", err)
	}
	defer func() { _ = db.Close() }()
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("pg unreachable: %v", err)
	}
	if err := EnsureCoreSchema(db); err != nil {
		t.Fatalf("EnsureCoreSchema(pg, no rebind): %v", err)
	}
	// Read back with the raw driver's own placeholder form: the Repo layer
	// above always rides the rebind connector, so a `?` here would be an
	// artifact of the test, not of the code under it.
	var name string
	if err := db.QueryRowContext(ctx,
		`SELECT name FROM plans WHERE id = 'default'`,
	).Scan(&name); err != nil {
		t.Fatalf("read default plan: %v", err)
	}
	if name != "Default" {
		t.Errorf("default plan name = %q, want Default", name)
	}
	// The json_extract shim is installed by the same bootstrap and must
	// answer array-indexed paths on this path too.
	var warning string
	if err := db.QueryRowContext(ctx,
		`SELECT COALESCE(json_extract($1, '$.anomalies[0].message'), '')`,
		`{"anomalies":[{"message":"loop detected"}]}`,
	).Scan(&warning); err != nil {
		t.Fatalf("json_extract array path: %v", err)
	}
	if warning != "loop detected" {
		t.Errorf("json_extract('$.anomalies[0].message') = %q, want %q", warning, "loop detected")
	}
}
