package db

// coreSchema declares the upstream v0.5.85 core tables in dependency-free
// order. It is additive-only: EnsureCoreSchema never drops, renames, or
// retypes anything, matching the upstream auto-sync contract.
func coreSchema() []tableDef {
	return []tableDef{
		{
			name: "settings",
			columns: [][2]string{
				{"id", "INTEGER PRIMARY KEY CHECK (id = 1)"},
				{"data", "TEXT NOT NULL"},
			},
		},
		{
			name: "_meta",
			columns: [][2]string{
				{"key", "TEXT PRIMARY KEY"},
				{"value", "TEXT NOT NULL"},
			},
		},
		{
			name: "providerConnections",
			columns: [][2]string{
				{"id", "TEXT PRIMARY KEY"},
				{"provider", "TEXT NOT NULL"},
				{"authType", "TEXT NOT NULL"},
				{"name", "TEXT"},
				{"email", "TEXT"},
				{"priority", "INTEGER"},
				{"isActive", "INTEGER DEFAULT 1"},
				{"data", "TEXT NOT NULL"},
				{"createdAt", "TEXT NOT NULL"},
				{"updatedAt", "TEXT NOT NULL"},
			},
			indexes: []string{
				"CREATE INDEX IF NOT EXISTS idx_pc_provider ON providerConnections(provider)",
				"CREATE INDEX IF NOT EXISTS idx_pc_provider_active ON providerConnections(provider, isActive)",
				"CREATE INDEX IF NOT EXISTS idx_pc_priority ON providerConnections(provider, priority)",
			},
		},
		{
			name: "providerNodes",
			columns: [][2]string{
				{"id", "TEXT PRIMARY KEY"},
				{"type", "TEXT"},
				{"name", "TEXT"},
				{"data", "TEXT NOT NULL"},
				{"createdAt", "TEXT NOT NULL"},
				{"updatedAt", "TEXT NOT NULL"},
			},
			indexes: []string{
				"CREATE INDEX IF NOT EXISTS idx_pn_type ON providerNodes(type)",
			},
		},
		{
			name: "proxyPools",
			columns: [][2]string{
				{"id", "TEXT PRIMARY KEY"},
				{"isActive", "INTEGER DEFAULT 1"},
				{"testStatus", "TEXT"},
				{"data", "TEXT NOT NULL"},
				{"createdAt", "TEXT NOT NULL"},
				{"updatedAt", "TEXT NOT NULL"},
			},
			indexes: []string{
				"CREATE INDEX IF NOT EXISTS idx_pp_active ON proxyPools(isActive)",
				"CREATE INDEX IF NOT EXISTS idx_pp_status ON proxyPools(testStatus)",
			},
		},
		{
			name: "apiKeys",
			columns: [][2]string{
				{"id", "TEXT PRIMARY KEY"},
				{"key", "TEXT UNIQUE NOT NULL"},
				{"name", "TEXT"},
				{"machineId", "TEXT"},
				{"isActive", "INTEGER DEFAULT 1"},
				{"createdAt", "TEXT NOT NULL"},
			},
			indexes: []string{
				"CREATE INDEX IF NOT EXISTS idx_ak_key ON apiKeys(key)",
				"CREATE INDEX IF NOT EXISTS idx_ak_lookup ON apiKeys(lookupHash)",
			},
		},
		{
			name: "combos",
			columns: [][2]string{
				{"id", "TEXT PRIMARY KEY"},
				{"name", "TEXT UNIQUE NOT NULL"},
				{"kind", "TEXT"},
				{"models", "TEXT NOT NULL"},
				{"createdAt", "TEXT NOT NULL"},
				{"updatedAt", "TEXT NOT NULL"},
			},
			indexes: []string{
				"CREATE INDEX IF NOT EXISTS idx_combo_name ON combos(name)",
			},
		},
		{
			name: "thoughtSignatures",
			columns: [][2]string{
				{"key", "TEXT PRIMARY KEY"},
				{"signature", "TEXT NOT NULL"},
				{"family", "TEXT NOT NULL DEFAULT ''"},
				{"expiresAt", "TEXT NOT NULL"},
				{"updatedAt", "TEXT NOT NULL"},
			},
			indexes: []string{
				"CREATE INDEX IF NOT EXISTS idx_ts_expires ON thoughtSignatures(expiresAt)",
			},
		},
		{
			name: "thinkingCache",
			columns: [][2]string{
				{"key", "TEXT PRIMARY KEY"},
				{"kind", "TEXT NOT NULL"},
				{"expiresAt", "TEXT NOT NULL"},
				{"sizeBytes", "INTEGER NOT NULL"},
				{"payload", "TEXT NOT NULL"},
				{"updatedAt", "TEXT NOT NULL"},
			},
			indexes: []string{
				"CREATE INDEX IF NOT EXISTS idx_tc_expires ON thinkingCache(expiresAt)",
			},
		},
		{
			name: "kv",
			columns: [][2]string{
				{"scope", "TEXT NOT NULL"},
				{"key", "TEXT NOT NULL"},
				{"value", "TEXT NOT NULL"},
			},
			primaryKey: "PRIMARY KEY (scope, key)",
			indexes: []string{
				"CREATE INDEX IF NOT EXISTS idx_kv_scope ON kv(scope)",
			},
		},
		{
			name: "usageHistory",
			columns: [][2]string{
				{"id", "INTEGER PRIMARY KEY AUTOINCREMENT"},
				{"timestamp", "TEXT NOT NULL"},
				{"provider", "TEXT"},
				{"model", "TEXT"},
				{"connectionId", "TEXT"},
				{"apiKey", "TEXT"},
				{"endpoint", "TEXT"},
				{"promptTokens", "INTEGER DEFAULT 0"},
				{"completionTokens", "INTEGER DEFAULT 0"},
				{"cost", "REAL DEFAULT 0"},
				{"status", "TEXT"},
				{"tokens", "TEXT"},
				{"meta", "TEXT"},
				{"clientKey", "TEXT DEFAULT ''"},
				// #2712 Per-run cost allocation: the client's run tag, stored
				// verbatim; indexed below for the by-run exact-match read.
				{"sessionTag", "TEXT DEFAULT ''"},
			},
			indexes: []string{
				"CREATE INDEX IF NOT EXISTS idx_uh_ts ON usageHistory(timestamp DESC)",
				"CREATE INDEX IF NOT EXISTS idx_uh_model ON usageHistory(model)",
				"CREATE INDEX IF NOT EXISTS idx_uh_conn ON usageHistory(connectionId)",
				"CREATE INDEX IF NOT EXISTS idx_uh_ts_prov ON usageHistory(timestamp DESC, provider)",
				"CREATE INDEX IF NOT EXISTS idx_uh_ts_model ON usageHistory(timestamp DESC, model)",
				// The per-key lifetime token quota sums prompt+completion tokens
				// over `clientKey = ? OR apiKey = ? OR apiKey = ?` (tokenUsageSince,
				// quota_reset.go, and the batched page read). SQLite answers a
				// disjunction with a multi-index OR only when EVERY arm is
				// indexable, so an apiKey index alone was not enough: the
				// unindexed clientKey arm degraded the whole statement to
				// `SCAN usageHistory`. That scan ran once per key row in
				// GET /api/keys, which is on the dashboard's boot path — measured
				// on a 512k-row ledger at ~127 ms per key, so a 50-key install
				// spent ~10 s in that one request. Both columns need an index
				// for the OR to use indexes at all.
				//
				// These two replace the single-column pair (supersededIndexes)
				// with covering composites in the same shape as idx_uh_prov_tok:
				// leading equality column, then id so a reset mark is a range
				// inside the index, then the summed token columns. Without the
				// token columns the sum fetched one table row per ledger entry —
				// measured on a 108k-row page of 5 keys, 53.7 ms fell to 33.9 ms
				// and the read's allocations fell 5x, because the whole sum is
				// answered from the index alone.
				"CREATE INDEX IF NOT EXISTS idx_uh_apikey_tok ON usageHistory(apiKey, id, promptTokens, completionTokens)",
				"CREATE INDEX IF NOT EXISTS idx_uh_clientkey_tok ON usageHistory(clientKey, id, promptTokens, completionTokens)",
				// #2712: the by-run exact-match read (WHERE sessionTag = ?)
				// seeks here instead of scanning the ledger per query.
				"CREATE INDEX IF NOT EXISTS idx_uh_session_tag ON usageHistory(sessionTag)",
				// A custom provider node's lifetime token quota is the sum of
				// prompt+completion over the rows whose provider is that node,
				// counted from the node's own reset mark. The upstream index on
				// (provider) alone served the equality but not the mark: the
				// sum still had to read the token columns off the table, one
				// row at a time, and the dashboard's node list pays that once
				// per node on every poll.
				//
				// Leading with the mark (id) after the provider lets SQLite
				// answer the same sum from the index alone: the rows a node
				// has spent are contiguous in the index, so the sum is a
				// covering-index range scan. Measured on a 400k-row ledger
				// with 200 custom nodes, the node list went from 1,505 ms to
				// 9 ms, and the per-node read the request path does went from
				// 0.5 ms to 0.1 ms.
				//
				// It replaces the single-column (provider) index rather than
				// sitting beside it: the composite answers the equality
				// search on its own, and SQLite would otherwise keep the
				// narrow index as a second candidate it has to maintain on
				// every insert. Measured over 50,000 inserts, keeping both
				// cost 71 us/row against 56 us/row for the composite alone.
				"CREATE INDEX IF NOT EXISTS idx_uh_prov_tok ON usageHistory(provider, id, promptTokens, completionTokens)",
				// The Usage page's two heaviest reads scan the trailing week of
				// the ledger: the Overview trend chart reads every row to split
				// it per model family, and the Details node-health table groups
				// it per provider and per model. Both read the row's wide
				// columns, and a usageHistory row carries the token payload in
				// JSON, so the scan had to fetch every row of the window:
				// measured at 6.1 s for the chart and 5.8 s + 6.4 s for the two
				// group reads on a 1.2M-row ledger, against 97 ms for the same
				// range counted through the index. This index carries every
				// column those three reads need, so SQLite answers them from
				// the index alone: 1.0 s, 1.1 s and 1.8 s on that ledger, with
				// no row of the window read.
				"CREATE INDEX IF NOT EXISTS idx_uh_analytics ON usageHistory(timestamp, provider, model, status, promptTokens, completionTokens, cost)",
			},
		},
		{
			name: "usageDaily",
			columns: [][2]string{
				{"dateKey", "TEXT PRIMARY KEY"},
				{"data", "TEXT NOT NULL"},
			},
		},
		{
			name: "requestDetails",
			columns: [][2]string{
				{"id", "TEXT PRIMARY KEY"},
				{"timestamp", "TEXT NOT NULL"},
				{"provider", "TEXT"},
				{"model", "TEXT"},
				{"connectionId", "TEXT"},
				{"status", "TEXT"},
				{"data", "TEXT NOT NULL"},
			},
			indexes: []string{
				"CREATE INDEX IF NOT EXISTS idx_rd_ts ON requestDetails(timestamp DESC)",
				"CREATE INDEX IF NOT EXISTS idx_rd_provider ON requestDetails(provider)",
				"CREATE INDEX IF NOT EXISTS idx_rd_model ON requestDetails(model)",
				"CREATE INDEX IF NOT EXISTS idx_rd_conn ON requestDetails(connectionId)",
			},
		},
		{
			name: "compressionAnalytics",
			columns: [][2]string{
				{"id", "INTEGER PRIMARY KEY AUTOINCREMENT"},
				{"timestamp", "TEXT NOT NULL"},
				{"provider", "TEXT"},
				{"model", "TEXT"},
				{"mode", "TEXT NOT NULL"},
				{"originalTokens", "INTEGER NOT NULL"},
				{"compressedTokens", "INTEGER NOT NULL"},
				{"tokensSaved", "INTEGER NOT NULL"},
				{"durationMs", "INTEGER DEFAULT 0"},
				{"requestId", "TEXT"},
				{"actualPromptTokens", "INTEGER DEFAULT 0"},
				{"actualCompletionTokens", "INTEGER DEFAULT 0"},
				{"actualTotalTokens", "INTEGER DEFAULT 0"},
				{"actualCacheReadTokens", "INTEGER DEFAULT 0"},
				{"actualCacheWriteTokens", "INTEGER DEFAULT 0"},
				{"estimatedUsdSaved", "REAL DEFAULT 0"},
				{"skipReason", "TEXT"},
				{"rtkCategoryCounts", "TEXT DEFAULT ''"},
			},
			indexes: []string{
				"CREATE INDEX IF NOT EXISTS idx_ca_ts ON compressionAnalytics(timestamp DESC)",
				"CREATE INDEX IF NOT EXISTS idx_ca_provider ON compressionAnalytics(provider)",
				"CREATE INDEX IF NOT EXISTS idx_ca_model ON compressionAnalytics(model)",
				"CREATE INDEX IF NOT EXISTS idx_ca_mode ON compressionAnalytics(mode)",
				"CREATE INDEX IF NOT EXISTS idx_ca_req ON compressionAnalytics(requestId)",
				// The four indexes below exist for the analytics page, and the shape
				// of each one is forced by a measured plan rather than by what looks
				// natural. Against a 300k-run ledger the statements they serve fell
				// from 4944 ms to 129 ms combined; every one of them was previously
				// reading the table once per matching row.
				//
				// The breakdowns lead with the group key rather than with timestamp.
				// A timestamp-led index can only serve a range predicate by seeking,
				// and since timestamp is not the rowid it then has to return to the
				// table for every column the SELECT reads — the index removes the
				// scan and adds a lookup per row. Leading with the group key instead
				// puts the timestamp inside the key, so the window filter still
				// applies, the groups come out already clustered, and carrying the
				// read columns makes the pass index-only: 1659 ms -> 50 ms for the
				// model breakdown, 351 ms -> 37 ms for the provider one.
				//
				// idx_ca_ts_prov and idx_ca_ts_model, which led with timestamp, are
				// gone: SQLite never chose them over the single-column index it was
				// reaching for instead, so they only cost every insert.
				"CREATE INDEX IF NOT EXISTS idx_ca_stat_p ON compressionAnalytics(provider, timestamp, tokensSaved, originalTokens, durationMs)",
				"CREATE INDEX IF NOT EXISTS idx_ca_stat_m ON compressionAnalytics(model, timestamp, tokensSaved, originalTokens, durationMs)",
				// Top 10 savers orders the window by tokensSaved, which nothing
				// carried, so SQLite sorted every matching row to return ten. The
				// sort column leads because SQLite has to walk the index to answer the
				// ORDER BY either way: 971 ms -> under a millisecond, returning the
				// same ten rows.
				"CREATE INDEX IF NOT EXISTS idx_ca_saved ON compressionAnalytics(tokensSaved, timestamp)",
				// The receipts aggregate filters on the actual-token columns and
				// reads neither of them, so the timestamp index sent it to the table
				// once per row: 940 ms -> 17 ms.
				"CREATE INDEX IF NOT EXISTS idx_ca_receipt ON compressionAnalytics(timestamp, actualPromptTokens, actualTotalTokens)",
			},
		},
		{
			name: "semanticCacheEntries",
			columns: [][2]string{
				{"key", "TEXT PRIMARY KEY"},
				{"model", "TEXT NOT NULL"},
				{"responseBody", "BLOB NOT NULL"},
				{"contentType", "TEXT"},
				{"storedAt", "TEXT NOT NULL"},
				{"hitCount", "INTEGER DEFAULT 0"},
				{"tokensSaved", "INTEGER DEFAULT 0"},
				{"ttlMs", "INTEGER"},
			},
			indexes: []string{
				"CREATE INDEX IF NOT EXISTS idx_sce_model ON semanticCacheEntries(model)",
				"CREATE INDEX IF NOT EXISTS idx_sce_stored ON semanticCacheEntries(storedAt)",
			},
		},
		{
			name: "files",
			columns: [][2]string{
				{"id", "TEXT PRIMARY KEY"},
				{"filename", "TEXT NOT NULL"},
				{"bytes", "INTEGER NOT NULL"},
				{"purpose", "TEXT NOT NULL"},
				{"created_at", "INTEGER NOT NULL"},
				{"content", "BLOB NOT NULL"},
			},
			indexes: []string{
				"CREATE INDEX IF NOT EXISTS idx_files_purpose ON files(purpose)",
				"CREATE INDEX IF NOT EXISTS idx_files_created ON files(created_at DESC)",
			},
		},
		{
			name: "batches",
			columns: [][2]string{
				{"id", "TEXT PRIMARY KEY"},
				{"input_file_id", "TEXT NOT NULL"},
				{"endpoint", "TEXT NOT NULL"},
				{"completion_window", "TEXT NOT NULL"},
				{"status", "TEXT NOT NULL"},
				{"output_file_id", "TEXT"},
				{"error_file_id", "TEXT"},
				{"created_at", "INTEGER NOT NULL"},
				{"completed_at", "INTEGER"},
				{"cancelled_at", "INTEGER"},
				{"metadata", "TEXT"},
			},
			indexes: []string{
				"CREATE INDEX IF NOT EXISTS idx_batches_status ON batches(status)",
				"CREATE INDEX IF NOT EXISTS idx_batches_created ON batches(created_at DESC)",
				"CREATE INDEX IF NOT EXISTS idx_batches_input_file ON batches(input_file_id)",
			},
		},
	}
}
