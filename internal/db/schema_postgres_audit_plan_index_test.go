package db

import (
	"strings"
	"testing"
)

// PostgreSQL needs the Plan tenant index and the audit history/chain indexes
// that SQLite already declares. Schema parity checked tables and columns, not
// index shapes, so this covers the ledger reads that the checker could not see.
func TestPostgresAuditAndPlanIndexParity(t *testing.T) {
	wantSQLite := map[string][]string{
		"plans": {"idx_plans_tenant"},
		"audit_log": {
			"idx_audit_tenant_action_time",
			"idx_audit_chain_seq",
		},
	}
	wantPG := map[string][]string{
		"plans": {"idx_plans_tenant"},
		"audit_log": {
			"idx_audit_tenant_action_time",
			"idx_audit_chain_seq",
		},
	}

	for _, table := range coreSchema() {
		want, ok := wantSQLite[table.name]
		if !ok {
			continue
		}
		for _, name := range want {
			if !hasIndex(table.indexes, name) {
				t.Errorf("SQLite %s missing index %s", table.name, name)
			}
		}
	}
	for _, table := range keiRouterTables {
		want, ok := wantSQLite[table.name]
		if !ok {
			continue
		}
		for _, name := range want {
			if !hasIndex(table.indexes, name) {
				t.Errorf("SQLite %s missing index %s", table.name, name)
			}
		}
	}

	for _, table := range postgresTables {
		want, ok := wantPG[table.name]
		if !ok {
			continue
		}
		for _, name := range want {
			if !hasIndex(table.indexes, name) {
				t.Errorf("PostgreSQL %s missing index %s", table.name, name)
			}
		}
	}
}

func hasIndex(statements []string, name string) bool {
	for _, stmt := range statements {
		if strings.Contains(stmt, name) {
			return true
		}
	}
	return false
}
