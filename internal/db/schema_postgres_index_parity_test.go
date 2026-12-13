package db

import (
	"regexp"
	"strings"
	"testing"
)

// PostgreSQL has to keep the same covering index shapes as SQLite for the
// ledger reads: the per-key quota OR, the per-provider node quota, and the
// analytics window pages. The old bare equality indexes are maintenance-only
// once the composites exist, so superseding them is part of the contract.
func TestPostgresUsageHistoryIndexParity(t *testing.T) {
	sqliteIndexes := map[string]bool{}
	for _, table := range coreSchema() {
		if table.name != "usageHistory" {
			continue
		}
		for _, stmt := range table.indexes {
			sqliteIndexes[indexName(stmt)] = true
		}
	}

	pgIndexes := map[string]bool{}
	pgSuperseded := map[string]bool{}
	for _, stmt := range postgresSupersededIndexes {
		pgSuperseded[indexName(stmt)] = true
	}
	for _, table := range postgresTables {
		if table.name != "usageHistory" {
			continue
		}
		for _, stmt := range table.indexes {
			pgIndexes[indexName(stmt)] = true
		}
	}

	var wantIdx = []string{
		"idx_uh_apikey_tok",
		"idx_uh_clientkey_tok",
		"idx_uh_prov_tok",
		"idx_uh_analytics",
	}
	for _, name := range wantIdx {
		if !sqliteIndexes[name] {
			t.Errorf("SQLite usageHistory missing index %s", name)
		}
		if !pgIndexes[name] {
			t.Errorf("PostgreSQL usageHistory missing index %s", name)
		}
	}

	// The narrow provider/apiKey index set from SQLite is superseded on
	// PostgreSQL too. `idx_uh_clientkey` is listed for symmetry even though
	// no old PG schema had it; DROP INDEX IF EXISTS keeps the statement cheap.
	for _, name := range []string{"idx_uh_provider", "idx_uh_apikey", "idx_uh_clientkey"} {
		if !sqliteIndexes[name] {
			// SQLite should not still declare it.
			continue
		}
		if !pgSuperseded[name] {
			t.Errorf("PostgreSQL does not drop superseded index %s", name)
		}
	}
}

var indexNameRE = regexp.MustCompile(`(?:^|[ (])(idx_[A-Za-z0-9_]+)`)

// indexName extracts the index identifier from a CREATE/DROP INDEX statement.
func indexName(stmt string) string {
	m := indexNameRE.FindStringSubmatch(stmt)
	if len(m) != 2 {
		return strings.TrimSpace(stmt)
	}
	return m[1]
}
