package db

import (
	"strings"
	"testing"
)

func TestRewriteSQLiteCastQuery(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{
			"no cast", "SELECT 1", "SELECT 1",
		},
		{
			"integer over json_extract",
			"SELECT CAST(json_extract(tokens, '$.cached_tokens') AS INTEGER) FROM usageHistory",
			"SELECT sqlite_int(json_extract(tokens, '$.cached_tokens')) FROM usageHistory",
		},
		{
			"real over json_extract",
			"SELECT CAST(json_extract(data, '$.cost') AS REAL) FROM requestDetails",
			"SELECT sqlite_real(json_extract(data, '$.cost')) FROM requestDetails",
		},
		{
			"nested inside coalesce",
			"COALESCE(CAST(json_extract(tokens, '$.saved_tokens') AS INTEGER), 0)",
			"COALESCE(sqlite_int(json_extract(tokens, '$.saved_tokens')), 0)",
		},
		{
			"outer cast over aggregate is left alone",
			"CAST(COALESCE(CAST(json_extract(t, '$.a') AS INTEGER), 0) AS INTEGER)",
			"CAST(COALESCE(sqlite_int(json_extract(t, '$.a')), 0) AS INTEGER)",
		},
		{
			"cast over a column is left alone",
			"SELECT CAST(promptTokens AS INTEGER) FROM usageHistory",
			"SELECT CAST(promptTokens AS INTEGER) FROM usageHistory",
		},
		{
			"text target is left alone",
			"SELECT CAST(json_extract(t, '$.a') AS TEXT) FROM x",
			"SELECT CAST(json_extract(t, '$.a') AS TEXT) FROM x",
		},
		{
			"sum over the shim keeps aggregating",
			"COALESCE(SUM(CAST(json_extract(tokens, '$.saved_tokens') AS INTEGER)), 0)",
			"COALESCE(SUM(sqlite_int(json_extract(tokens, '$.saved_tokens'))), 0)",
		},
		{
			"case-insensitive spelling",
			"cast(json_extract(a, '$.b') as integer)",
			"sqlite_int(json_extract(a, '$.b'))",
		},
		{
			"cast word inside a string literal is untouched",
			"SELECT 'CAST(x AS INTEGER)' AS label",
			"SELECT 'CAST(x AS INTEGER)' AS label",
		},
		{
			"identifier ending in CAST is not a call",
			"SELECT myCAST(json_extract(a, '$.b') AS INTEGER)",
			"SELECT myCAST(json_extract(a, '$.b') AS INTEGER)",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := rewriteSQLiteCastQuery(tt.in); got != tt.want {
				t.Fatalf("rewriteSQLiteCastQuery() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRewriteLikeQuery(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{
			"no like", "SELECT 1", "SELECT 1",
		},
		{
			"plain like becomes ilike",
			"SELECT key FROM kv WHERE scope = ? AND key LIKE ?",
			"SELECT key FROM kv WHERE scope = ? AND key ILIKE ?",
		},
		{
			"not like becomes not ilike",
			"SELECT a FROM t WHERE a NOT LIKE ?",
			"SELECT a FROM t WHERE a NOT ILIKE ?",
		},
		{
			"ilike is not doubled",
			`SELECT a FROM t WHERE a ILIKE ? ESCAPE '\'`,
			`SELECT a FROM t WHERE a ILIKE ? ESCAPE '\'`,
		},
		{
			"like inside a string literal is untouched",
			"SELECT 'LIKE' AS label, b FROM t WHERE b LIKE ?",
			"SELECT 'LIKE' AS label, b FROM t WHERE b ILIKE ?",
		},
		{
			"identifier containing like is untouched",
			"SELECT unlikely(a) FROM t WHERE a LIKE ?",
			"SELECT unlikely(a) FROM t WHERE a ILIKE ?",
		},
		{
			"every arm of a disjunction",
			`(action LIKE ? ESCAPE '\' OR target LIKE ? ESCAPE '\')`,
			`(action ILIKE ? ESCAPE '\' OR target ILIKE ? ESCAPE '\')`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := rewriteLikeQuery(tt.in); got != tt.want {
				t.Fatalf("rewriteLikeQuery() = %q, want %q", got, tt.want)
			}
		})
	}
}

// The shims the rewrites emit must ship with every PostgreSQL database the
// gateway opens, or the first cast on a fresh container fails with 42883.
func TestSQLiteCompatStatementsInstallCastShims(t *testing.T) {
	for _, name := range []string{"sqlite_int", "sqlite_real"} {
		found := false
		for _, stmt := range sqliteCompatStatements() {
			if strings.Contains(stmt, "FUNCTION "+name+"(") {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("pgEnsureSQLiteCompat does not create %s; a rewritten CAST would fail with 42883", name)
		}
	}
}
