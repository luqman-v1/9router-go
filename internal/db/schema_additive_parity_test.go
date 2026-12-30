package db

import "testing"

// TestAdditiveColumnParityBetweenEngines pins the dual-engine rule (AGENTS.md
// §4.H): every additive column declared for SQLite has a PostgreSQL mirror, and
// every PostgreSQL additive column names a SQLite goOnlyColumns entry. A column
// written unconditionally by the shared write paths but missing from one
// engine's list fails that engine at the first write — the shape of the
// "column customprompt of relation combos does not exist" import failure the
// PG list's own comment records.
func TestAdditiveColumnParityBetweenEngines(t *testing.T) {
	pgAdditive := make(map[string]bool, len(postgresAdditiveColumns))
	for _, c := range postgresAdditiveColumns {
		pgAdditive[c.table+"."+c.column] = true
	}
	// A column can also live in a PG table's base definition rather than the
	// additive list (rtkCategoryCounts does), so the base defs count as a
	// mirror too.
	pgBase := make(map[string]bool)
	for _, tbl := range postgresTables {
		for _, c := range tbl.columns {
			pgBase[tbl.name+"."+c.name] = true
		}
	}

	goOnly := make(map[string]bool, len(goOnlyColumns))
	for _, c := range goOnlyColumns {
		key := c[0] + "." + c[1]
		goOnly[key] = true
		if !pgAdditive[key] && !pgBase[key] {
			t.Errorf("SQLite additive column %s has no PostgreSQL mirror", key)
		}
	}

	for _, c := range postgresAdditiveColumns {
		if !goOnly[c.table+"."+c.column] {
			t.Errorf("PostgreSQL additive column %s.%s has no SQLite goOnlyColumns entry", c.table, c.column)
		}
	}
}
