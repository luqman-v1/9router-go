package db

// goOnlyColumns are additive columns the Go runtime writes that upstream
// schema.js does not declare. Added idempotently; upstream ignores them.
var goOnlyColumns = [][3]string{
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
	// Per-hour and per-day request ceilings. RPM cannot express a reseller's
	// daily tier without also capping the minute, and a daily ceiling is the
	// axis an abusive key actually trips.
	{"apiKeys", "rateLimitRPH", "INTEGER DEFAULT 0"},
	{"apiKeys", "rateLimitRPD", "INTEGER DEFAULT 0"},
	// F-1b Budget & queue: cumulative token quota and how long a request may
	// wait for a concurrency slot before it is refused.
	{"apiKeys", "tokenQuota", "INTEGER DEFAULT 0"},
	{"apiKeys", "queueTimeoutMs", "INTEGER DEFAULT 0"},
	// Per-key context ceiling: the largest context window one request from this
	// key may use, in tokens. 0 means the model's own declared window applies.
	// A different axis from tokenQuota, which bounds what the key may spend
	// over its whole life.
	{"apiKeys", "contextLimit", "INTEGER DEFAULT 0"},
	// F-6 Argon2id key hashing
	{"apiKeys", "keyHash", "TEXT DEFAULT ''"},
	{"apiKeys", "lookupHash", "TEXT DEFAULT ''"},
	{"apiKeys", "keyDisplay", "TEXT DEFAULT ''"},
	// F-14 Time-limit keys + resale metadata
	{"apiKeys", "expiresAt", "TEXT DEFAULT ''"},
	{"apiKeys", "lastUsedAt", "TEXT DEFAULT ''"},
	{"apiKeys", "usedCount", "INTEGER DEFAULT 0"},
	{"apiKeys", "metadata", "TEXT DEFAULT ''"},
	// Operator-facing free-text note on a key (issue #2318): whose key it is,
	// what consumes it. Echoed in /api/keys, never reaches the wire.
	{"apiKeys", "note", "TEXT DEFAULT ''"},
	// #365 Resettable token budget: the usageHistory row id a key's tokenQuota is
	// measured from, so an exhausted key can be given a fresh budget without
	// deleting the usage history behind it. A row id rather than a timestamp
	// because usageHistory.timestamp is second-precision and a reset in the same
	// second as the spend would keep charging the key.
	{"apiKeys", "quotaResetId", "INTEGER DEFAULT 0"},
	// #365 Client attribution in the usage ledger. usageHistory.apiKey holds the
	// UPSTREAM credential (masked), so a per-key token budget measured from that
	// column never matched a client and never fired. This column names the client
	// that spent the tokens: the same masked shape the reader already looks for,
	// so rows the upstream dashboard wrote (client key in apiKey) keep counting
	// through the fallback term.
	{"usageHistory", "clientKey", "TEXT DEFAULT ''"},
	// F-3 Plans: reusable policy template
	{"apiKeys", "planId", "TEXT DEFAULT ''"},
	// F-2 Budget enforcement: per-period spend ceiling. The plans table
	// carries the same fields for a plan template; these columns let one key
	// override its plan, the same precedence rateLimitRPM already uses.
	// limitMicros is USD micros (integer) so no float rounding can let a key
	// overdraw; limitTokens is prompt+completion tokens in the period.
	// budgetPeriod is daily|weekly|monthly|total, alertPct is the spend
	// percentage at which X-Budget-Status is raised, and hardCutoff refuses
	// with 402 once the period budget is spent. 0/"" means "not set", which
	// is what leaves the plan's value (or no budget) in charge.
	{"apiKeys", "limitMicros", "INTEGER DEFAULT 0"},
	{"apiKeys", "limitTokens", "INTEGER DEFAULT 0"},
	{"apiKeys", "budgetPeriod", "TEXT DEFAULT ''"},
	{"apiKeys", "alertPct", "INTEGER DEFAULT 0"},
	{"apiKeys", "hardCutoff", "INTEGER DEFAULT 0"},
	// Per-custom-provider capacity limits (docs/provider-limits-plan.md). These
	// bound what one upstream endpoint tolerates, which is a different axis from
	// the apiKeys limits above (what one caller may spend): a custom provider is
	// one providerNodes row whatever it calls, so the policy hangs off the node
	// every one of its connections shares. 0 means unlimited and "" means no
	// expiry, the same convention rateLimitRPM and expiresAt already use.
	{"providerNodes", "rpmLimit", "INTEGER DEFAULT 0"},
	{"providerNodes", "tpmLimit", "INTEGER DEFAULT 0"},
	{"providerNodes", "concurrencyLimit", "INTEGER DEFAULT 0"},
	{"providerNodes", "tokenQuota", "INTEGER DEFAULT 0"},
	{"providerNodes", "queueTimeoutMs", "INTEGER DEFAULT 0"},
	// Per-provider upstream wait bound (issue #2686): how long one wait against
	// this node's upstream may last — the whole call on a non-streaming
	// request, each chunk gap on a stream. 0 inherits the global
	// totalRequestTimeoutMs regime; the node value tightens it, never exceeds it.
	{"providerNodes", "upstreamTimeoutMs", "INTEGER DEFAULT 0"},
	{"providerNodes", "quotaResetId", "INTEGER DEFAULT 0"},
	{"providerNodes", "contractExpiresAt", "TEXT DEFAULT ''"},
	// Per-provider spend budget (issue #2689): a USD-micros ceiling over a
	// rolling window, with an alert percentage and a hard-cutoff switch — the
	// same budget axes the apiKeys columns above carry, hung off the node
	// every connection under it shares. costPeriod is daily|weekly|monthly|
	// total ("" = the engine's monthly default) and costHardCutoff is 0/1.
	{"providerNodes", "costLimitMicros", "INTEGER DEFAULT 0"},
	{"providerNodes", "costPeriod", "TEXT DEFAULT ''"},
	{"providerNodes", "costAlertPct", "INTEGER DEFAULT 0"},
	{"providerNodes", "costHardCutoff", "INTEGER DEFAULT 0"},
	// Smart select combo: the pattern rules that keep a combo's membership in
	// step with the models the gateway knows about. A JSON array of rule
	// objects; "[]" means no rules, which is what every combo written before
	// the feature holds. It is bookkeeping the resolver never reads — the
	// models column stays the wire contract — so upstream, which declares
	// neither the column nor the concept, ignores it.
	{"combos", "matchRules", "TEXT DEFAULT '[]'"},
	// Custom system prompt per combo, with fallback to the global custom
	// prompt when unset. Added additively; upstream ignores unknown columns.
	{"combos", "customPrompt", "TEXT DEFAULT ''"},
	// Per-combo fallback trigger status codes (issue #2690): a JSON array of
	// ints replacing the global RetryableStatusCodes set for this combo's
	// member walk. '' means no override, which is every combo written before
	// the feature; upstream ignores the column.
	{"combos", "fallbackStatusCodes", "TEXT DEFAULT ''"},
	// Per-filter RTK savings persisted beside the run they came from, as a
	// JSON object (filter id -> {count, tokensSaved, outputs}). Kept as text so
	// both engines read and write one shape; "" means the run carried none.
	{"compressionAnalytics", "rtkCategoryCounts", "TEXT DEFAULT ''"},
	// Credential expiration registry on a connection (issue #2679): what kind
	// of credential expires and when, how far ahead the dashboard alerts, when
	// the credential was last verified, and an operator note. expiresAt is
	// ""/NULL when nothing is tracked, which reads as the unknown status —
	// never a faked date.
	{"providerConnections", "expiresAt", "TEXT DEFAULT ''"},
	{"providerConnections", "expiryType", "TEXT DEFAULT ''"},
	{"providerConnections", "alertDays", "INTEGER DEFAULT 7"},
	{"providerConnections", "lastChecked", "TEXT DEFAULT ''"},
	{"providerConnections", "note", "TEXT DEFAULT ''"},
	// #2716 Tag-based spend budgets: the tags a served request was answered
	// under, comma-joined normalized (the routing-tags normalization), so the
	// per-tag budget read is one more predicate over the ledger the request
	// itself wrote. An empty column reads as "no tags", which every row
	// written before the feature carries.
	{"usageHistory", "tags", "TEXT DEFAULT ''"},
	// #2712 Per-run cost allocation: the client's x-omniroute-session-id run
	// tag, stored verbatim so GET /api/usage/by-run returns the exact
	// per-call cost rows one tagged run spent. Empty for untagged requests.
	{"usageHistory", "sessionTag", "TEXT DEFAULT ''"},
	// #2716 The tag a key's requests inherit when the request names none of
	// its own (LiteLLM's virtual-key tags): one normalized tag, empty for no
	// inheritance. Stored normalized so the ledger write needs no re-normalize.
	{"apiKeys", "defaultTag", "TEXT DEFAULT ''"},
	// #2721 Per-session budget and iteration caps (LiteLLM's
	// max_budget_per_session / max_iterations): what one agent session on the
	// key may spend (USD micros) and how many calls it may make, so a runaway
	// agent loop stops at the gateway. requireSessionID refuses a request
	// that carries no session id (LiteLLM's require_trace_id). 0 means off,
	// which is every key written before the feature.
	{"apiKeys", "maxBudgetPerSession", "INTEGER DEFAULT 0"},
	{"apiKeys", "maxIterations", "INTEGER DEFAULT 0"},
	{"apiKeys", "requireSessionID", "INTEGER DEFAULT 0"},
	// #2723 Temporary budget top-up (LiteLLM's temp_budget_increase /
	// temp_budget_expiry): a bounded one-off raise to the key's period cap
	// while now < expiry. The base limitMicros is never edited — the raise
	// lives in its own column, replaces (never stacks) on a re-send, and
	// reverts at read time once the RFC3339 expiry passes, so no reset job
	// is needed and spend made during the raise still counts (the ledger
	// rows are the same ones the base budget sums). 0/"" mean no raise,
	// which is every key written before the feature.
	{"apiKeys", "tempBudgetIncreaseMicros", "INTEGER DEFAULT 0"},
	{"apiKeys", "tempBudgetExpiry", "TEXT DEFAULT ''"},
}

// trustEventTables is the Go-only table backing the trust inbox (issue #2664,
// 9router-pro v0.5.109-pro.38 trustEvents): one durable operator-visible event
// per condition (quota pressure, repeated failed sign-ins), deduplicated while
// unread and re-armed by clearing. Declared apart from keiRouterTables because
// it is a ported Pro feature with its own producer set; the column shape
// mirrors Pro's CREATE TABLE so a future Pro-facing tool reads it unchanged.
var trustEventTables = []tableDef{
	{
		name: "trustEvents",
		columns: [][2]string{
			{"id", "INTEGER PRIMARY KEY AUTOINCREMENT"},
			{"kind", "TEXT NOT NULL"},
			{"level", "TEXT NOT NULL DEFAULT 'info'"},
			// The condition the event is about (a key id, an IP); NULL for
			// subject-less events. Dedupe matches COALESCE(subject, '').
			{"subject", "TEXT"},
			{"title", "TEXT NOT NULL"},
			{"detail", "TEXT"},
			{"createdAt", "TEXT NOT NULL"},
			{"read", "INTEGER DEFAULT 0"},
		},
		indexes: []string{
			// The dedupe read (kind + subject + level while unread) runs on
			// every budget-armed request, so it must be an index seek.
			"CREATE INDEX IF NOT EXISTS idx_te_dedupe ON trustEvents(kind, subject, level, read)",
			// The bell's unread poll filters on read and orders newest-first.
			"CREATE INDEX IF NOT EXISTS idx_te_unread ON trustEvents(read, createdAt, id)",
		},
	},
}

// spamTableDef is the per-request spam capture (issue #2661, behaviour from
// 9router-pro v0.5.109-pro.29). One row per served /v1 request naming the
// caller, so the ranking can tell the operator who to block — the piece this
// fork's blocklist always lacked. ts is a unix-micros integer, the audit_log
// convention, so the windowed aggregation compares integers on both engines.
// Lives in keiRouterTables so it is created wherever the other Go-only
// feature tables are.
var spamTableDef = tableDef{
	name: "spam_requests",
	columns: [][2]string{
		{"id", "INTEGER PRIMARY KEY AUTOINCREMENT"},
		{"ts", "INTEGER NOT NULL DEFAULT 0"},
		{"client_ip", "TEXT NOT NULL DEFAULT ''"},
		{"country", "TEXT NOT NULL DEFAULT ''"},
		{"masked_key", "TEXT NOT NULL DEFAULT ''"},
		{"status", "TEXT NOT NULL DEFAULT ''"},
		{"status_code", "INTEGER NOT NULL DEFAULT 0"},
	},
	indexes: []string{
		"CREATE INDEX IF NOT EXISTS idx_spam_requests_ts ON spam_requests(ts DESC)",
		"CREATE INDEX IF NOT EXISTS idx_spam_requests_ip ON spam_requests(client_ip, ts DESC)",
	},
}

// keiRouterTables are Go-only tables for KeiRouter port features.
var keiRouterTables = []tableDef{
	spamTableDef,
	{
		name: "plans",
		columns: [][2]string{
			{"id", "TEXT PRIMARY KEY"},
			{"tenant_id", "TEXT NOT NULL DEFAULT 'default'"},
			{"name", "TEXT NOT NULL"},
			{"description", "TEXT DEFAULT ''"},
			{"limit_micros", "INTEGER NOT NULL DEFAULT 0"},
			{"limit_tokens", "INTEGER NOT NULL DEFAULT 0"},
			{"rpm_limit", "INTEGER NOT NULL DEFAULT 0"},
			{"tpm_limit", "INTEGER NOT NULL DEFAULT 0"},
			{"rph_limit", "INTEGER NOT NULL DEFAULT 0"},
			{"rpd_limit", "INTEGER NOT NULL DEFAULT 0"},
			{"concurrency_limit", "INTEGER NOT NULL DEFAULT 0"},
			{"period", "TEXT NOT NULL DEFAULT 'monthly'"},
			{"alert_pct", "INTEGER NOT NULL DEFAULT 80"},
			{"hard_cutoff", "INTEGER NOT NULL DEFAULT 1"},
			{"allowed_models", "TEXT DEFAULT ''"},
			{"created_at", "TEXT NOT NULL"},
			{"updated_at", "TEXT NOT NULL"},
		},
		indexes: []string{
			"CREATE INDEX IF NOT EXISTS idx_plans_tenant ON plans(tenant_id)",
		},
	},
	{
		name: "api_key_model_access",
		columns: [][2]string{
			{"api_key_id", "TEXT NOT NULL"},
			{"model", "TEXT NOT NULL"},
			{"created_at", "TEXT NOT NULL"},
		},
		primaryKey: "PRIMARY KEY (api_key_id, model)",
		indexes: []string{
			"CREATE INDEX IF NOT EXISTS idx_akma_key ON api_key_model_access(api_key_id)",
		},
	},
	{
		// Model access groups (#2717): one row names a set of model patterns
		// (comma-joined `models`) that an API key's allowlist references as
		// `group:<name>`. Membership resolves at request time inside
		// GetAllowedModelsContext, so editing a group re-scopes every key
		// holding it without rewriting any allowlist row.
		name: "model_access_groups",
		columns: [][2]string{
			{"name", "TEXT PRIMARY KEY"},
			{"models", "TEXT NOT NULL DEFAULT ''"},
			{"created_at", "TEXT NOT NULL"},
			{"updated_at", "TEXT NOT NULL"},
		},
	},
	{
		name: "guardrail_policies",
		columns: [][2]string{
			{"id", "TEXT PRIMARY KEY"},
			{"tenant_id", "TEXT NOT NULL DEFAULT 'default'"},
			{"scope", "TEXT NOT NULL"},
			{"scope_id", "TEXT NOT NULL DEFAULT ''"},
			{"name", "TEXT NOT NULL"},
			{"enabled", "INTEGER NOT NULL DEFAULT 1"},
			{"config", "TEXT NOT NULL DEFAULT '{}'"},
			{"created_at", "TEXT NOT NULL"},
			{"updated_at", "TEXT NOT NULL"},
		},
		indexes: []string{
			"CREATE UNIQUE INDEX IF NOT EXISTS idx_grp_scope ON guardrail_policies(tenant_id, scope, scope_id)",
		},
	},
	{
		name: "guardrail_logs",
		columns: [][2]string{
			{"id", "TEXT PRIMARY KEY"},
			{"tenant_id", "TEXT NOT NULL"},
			{"request_id", "TEXT DEFAULT ''"},
			{"api_key_id", "TEXT DEFAULT ''"},
			{"provider", "TEXT DEFAULT ''"},
			{"model", "TEXT DEFAULT ''"},
			{"chain_id", "TEXT DEFAULT ''"},
			{"detector", "TEXT NOT NULL"},
			{"direction", "TEXT NOT NULL"},
			{"action", "TEXT NOT NULL"},
			{"severity", "TEXT DEFAULT ''"},
			{"reason", "TEXT DEFAULT ''"},
			{"findings", "TEXT DEFAULT '[]'"},
			{"created_at", "TEXT NOT NULL"},
		},
		indexes: []string{
			"CREATE INDEX IF NOT EXISTS idx_grl_ts ON guardrail_logs(created_at DESC)",
		},
	},
	{
		// The tamper-evident admin audit trail. created_at is a microsecond
		// integer, not the RFC3339 text the other tables use, because the row
		// hash chain covers the exact timestamp: second-precision text would
		// make a later Verify recompute a different hash than the one stored,
		// and report every row as modified. The divergence is deliberate and
		// load-bearing; see the package doc in internal/audit.
		name: "audit_log",
		columns: [][2]string{
			{"id", "TEXT PRIMARY KEY"},
			{"tenant_id", "TEXT NOT NULL"},
			{"actor", "TEXT NOT NULL DEFAULT ''"},
			{"actor_type", "TEXT NOT NULL DEFAULT ''"},
			{"action", "TEXT NOT NULL DEFAULT ''"},
			{"target", "TEXT NOT NULL DEFAULT ''"},
			{"resource_type", "TEXT NOT NULL DEFAULT ''"},
			{"outcome", "TEXT NOT NULL DEFAULT ''"},
			{"severity", "TEXT NOT NULL DEFAULT 'INFO'"},
			{"client_ip", "TEXT NOT NULL DEFAULT ''"},
			{"user_agent", "TEXT NOT NULL DEFAULT ''"},
			{"http_method", "TEXT NOT NULL DEFAULT ''"},
			{"http_route", "TEXT NOT NULL DEFAULT ''"},
			{"status_code", "INTEGER NOT NULL DEFAULT 0"},
			{"request_id", "TEXT NOT NULL DEFAULT ''"},
			{"trace_id", "TEXT NOT NULL DEFAULT ''"},
			{"span_id", "TEXT NOT NULL DEFAULT ''"},
			{"detail", "TEXT NOT NULL DEFAULT '{}'"},
			{"chain_id", "TEXT NOT NULL DEFAULT ''"},
			{"chain_seq", "INTEGER NOT NULL DEFAULT 0"},
			{"prev_hash", "TEXT NOT NULL DEFAULT ''"},
			{"hash", "TEXT NOT NULL DEFAULT ''"},
			{"created_at", "INTEGER NOT NULL DEFAULT 0"},
		},
		indexes: []string{
			"CREATE INDEX IF NOT EXISTS idx_audit_tenant_action_time ON audit_log(tenant_id, action, created_at)",
			"CREATE INDEX IF NOT EXISTS idx_audit_chain_seq ON audit_log(chain_id, chain_seq)",
		},
	},
	{
		// Per-model capability overrides (the dashboard's model editor). A
		// sparse JSON object per provider+model: absent key = Auto, so one row
		// is one operator declaration and detection still answers the rest.
		// It is its own table rather than a customModels kv member because the
		// editor works on registry models too, which have no kv row at all.
		name: "model_cap_overrides",
		columns: [][2]string{
			{"provider", "TEXT NOT NULL"},
			{"model", "TEXT NOT NULL"},
			{"caps_override", "TEXT NOT NULL DEFAULT '{}'"},
			{"updated_at", "TEXT NOT NULL"},
		},
		primaryKey: "PRIMARY KEY (provider, model)",
	},
	{
		// Named API-key policy templates (issue #2707): one operator-named
		// snapshot of a key's governance columns, stored as a single JSON
		// document so the policy shape can grow without a migration.
		// source_key_id records the key a snapshot was taken from ("": a
		// hand-written template). Names are unique case-insensitively.
		name: "key_templates",
		columns: [][2]string{
			{"id", "TEXT PRIMARY KEY"},
			{"name", "TEXT NOT NULL"},
			{"description", "TEXT DEFAULT ''"},
			{"policy", "TEXT NOT NULL"},
			{"source_key_id", "TEXT DEFAULT ''"},
			{"created_at", "TEXT NOT NULL"},
			{"updated_at", "TEXT NOT NULL"},
		},
		indexes: []string{
			"CREATE UNIQUE INDEX IF NOT EXISTS idx_key_templates_name ON key_templates(name COLLATE NOCASE)",
		},
	},
}

// usageLedgerTables are Go-only tables backing the ledger retention in
// usage_retention_ledger.go. They are declared apart from keiRouterTables
// because they are not a ported feature: they exist so an opt-in prune of the
// billing ledger cannot refund a per-key token budget.
//
// usageLedgerCarryover is one row per client key and is read by exactly one
// statement (tokenUsageSince). It is deliberately NOT a synthetic row inside
// usageHistory: a marker row there would be indistinguishable from real traffic
// for every other ledger consumer — the sub-day usage window, the daily chart's
// per-family split, the analytics scans, the topology map — each of which would
// then need its own filter, and any one of them forgetting it reports spend that
// never happened.
//
// providerLedgerCarryover is the same mechanism for a custom provider's token
// quota: usageHistory.provider holds the node id for every request routed
// through it (resolution.go returns node.ID), so a node's spend is one indexed
// equality — and therefore one more budget a prune could silently refund if the
// tokens it deletes were not carried somewhere. One row per node, read by
// ProviderTokenUsage.
var usageLedgerTables = []tableDef{
	{
		name: "usageLedgerCarryover",
		columns: [][2]string{
			{"keyId", "TEXT PRIMARY KEY"},
			{"tokens", "INTEGER NOT NULL DEFAULT 0"},
			{"costMicros", "INTEGER NOT NULL DEFAULT 0"},
			{"updatedAt", "TEXT NOT NULL"},
		},
	},
	{
		name: "providerLedgerCarryover",
		columns: [][2]string{
			{"providerId", "TEXT PRIMARY KEY"},
			{"tokens", "INTEGER NOT NULL DEFAULT 0"},
			{"costMicros", "INTEGER NOT NULL DEFAULT 0"},
			{"updatedAt", "TEXT NOT NULL"},
		},
	},
	{
		// Eval runner (issue #2682): user-defined golden-set suites. Builtin
		// suites ship in the binary and are never stored here, so a custom
		// suite id can never shadow one.
		name: "eval_suites",
		columns: [][2]string{
			{"id", "TEXT PRIMARY KEY"},
			{"name", "TEXT NOT NULL"},
			{"description", "TEXT DEFAULT ''"},
			{"created_at", "TEXT NOT NULL"},
			{"updated_at", "TEXT NOT NULL"},
		},
		indexes: []string{
			"CREATE INDEX IF NOT EXISTS idx_eval_suites_updated ON eval_suites(updated_at)",
		},
	},
	{
		name: "eval_cases",
		columns: [][2]string{
			{"id", "TEXT PRIMARY KEY"},
			{"suite_id", "TEXT NOT NULL"},
			{"sort_order", "INTEGER NOT NULL DEFAULT 0"},
			{"name", "TEXT NOT NULL"},
			{"model", "TEXT DEFAULT ''"},
			{"input_json", "TEXT NOT NULL DEFAULT '{}'"},
			{"expected_strategy", "TEXT NOT NULL DEFAULT 'contains'"},
			{"expected_value", "TEXT DEFAULT ''"},
			{"tags_json", "TEXT DEFAULT ''"},
			{"created_at", "TEXT NOT NULL"},
			{"updated_at", "TEXT NOT NULL"},
		},
		indexes: []string{
			"CREATE INDEX IF NOT EXISTS idx_eval_cases_suite ON eval_cases(suite_id, sort_order)",
		},
	},
	{
		// One persisted suite run: the per-case verdicts live in results_json,
		// the summary is denormalized into columns so the dashboard listing
		// never has to decode every run's body.
		name: "eval_runs",
		columns: [][2]string{
			{"id", "TEXT PRIMARY KEY"},
			{"suite_id", "TEXT NOT NULL"},
			{"suite_name", "TEXT NOT NULL DEFAULT ''"},
			{"target_type", "TEXT NOT NULL DEFAULT 'suite-default'"},
			{"target_id", "TEXT DEFAULT ''"},
			{"target_label", "TEXT NOT NULL DEFAULT ''"},
			{"api_key_id", "TEXT DEFAULT ''"},
			{"pass_rate", "INTEGER NOT NULL DEFAULT 0"},
			{"total", "INTEGER NOT NULL DEFAULT 0"},
			{"passed", "INTEGER NOT NULL DEFAULT 0"},
			{"failed", "INTEGER NOT NULL DEFAULT 0"},
			{"avg_latency_ms", "INTEGER NOT NULL DEFAULT 0"},
			{"results_json", "TEXT NOT NULL DEFAULT '[]'"},
			{"created_at", "TEXT NOT NULL"},
		},
		indexes: []string{
			"CREATE INDEX IF NOT EXISTS idx_eval_runs_suite ON eval_runs(suite_id, created_at)",
		},
	},
}

// jobRegistryTables are the Go-only tables backing the background job
// registry (issue #2708, mirror of OmniRoute migration 146): `jobs` holds one
// row per registered periodic job, `job_runs` one row per execution. The
// shapes follow the upstream migration so a Go database stays readable by a
// future upstream port of the same feature.
var jobRegistryTables = []tableDef{
	{
		name: "jobs",
		columns: [][2]string{
			{"id", "TEXT PRIMARY KEY"},
			{"type", "TEXT NOT NULL DEFAULT 'interval'"},
			// cron expression (type='cron'); NULL for interval jobs
			{"cron", "TEXT"},
			// interval in ms (type='interval'); NULL for cron jobs
			{"interval_ms", "INTEGER"},
			{"enabled", "INTEGER NOT NULL DEFAULT 1"},
			// env var name (boolean gate); NULL = no gate
			{"env_flag", "TEXT"},
			{"config", "TEXT NOT NULL DEFAULT '{}'"},
			{"created_at", "TEXT NOT NULL"},
			{"updated_at", "TEXT NOT NULL"},
		},
	},
	{
		name: "job_runs",
		columns: [][2]string{
			{"id", "INTEGER PRIMARY KEY"},
			{"job_id", "TEXT NOT NULL"},
			// ISO-8601, written explicitly by the recorder (no DB default)
			{"started_at", "TEXT NOT NULL"},
			{"finished_at", "TEXT"},
			{"status", "TEXT NOT NULL DEFAULT 'running'"},
			{"error_message", "TEXT"},
			{"records_affected", "INTEGER DEFAULT 0"},
			{"duration_ms", "INTEGER"},
			{"created_at", "TEXT NOT NULL"},
		},
		indexes: []string{
			"CREATE INDEX IF NOT EXISTS idx_jr_job_id ON job_runs(job_id, started_at DESC)",
			"CREATE INDEX IF NOT EXISTS idx_jr_started_at ON job_runs(started_at)",
		},
	},
}

// teamTables are the Go-only tables backing the OmniRoute teams port (issue
// #2676): the team row and the per-key billing-team history. Membership is
// the open binding (valid_to IS NULL) — there is deliberately no team_id
// column on apiKeys to fall out of step with the history rows, which is what
// keeps spend attribution correct across reassignments. Column names and
// shapes mirror upstream migration 215 (teams.name is NOCASE-unique, one
// active binding per key is a partial unique index).
var teamTables = []tableDef{
	{
		name: "teams",
		columns: [][2]string{
			{"id", "TEXT PRIMARY KEY"},
			{"name", "TEXT NOT NULL COLLATE NOCASE UNIQUE"},
			{"description", "TEXT DEFAULT ''"},
			{"status", "TEXT NOT NULL DEFAULT 'active'"},
			{"max_budget_usd", "REAL"},
			{"budget_duration", "TEXT"},
			{"budget_reset_at", "TEXT"},
			{"created_at", "TEXT NOT NULL"},
			{"updated_at", "TEXT NOT NULL"},
			{"archived_at", "TEXT"},
		},
		indexes: []string{
			"CREATE INDEX IF NOT EXISTS idx_teams_status ON teams(status)",
		},
	},
	{
		name: "api_key_billing_team_history",
		columns: [][2]string{
			{"id", "TEXT PRIMARY KEY"},
			{"api_key_id", "TEXT NOT NULL"},
			{"team_id", "TEXT NOT NULL"},
			{"valid_from", "TEXT NOT NULL"},
			{"valid_to", "TEXT"},
			{"created_at", "TEXT NOT NULL"},
		},
		indexes: []string{
			// One open binding per key. Two concurrent assignments of the
			// same key collide here; the assignment path reads that collision
			// as the retryable conflict it reports as 409, not as a silent
			// overwrite of the loser's history.
			"CREATE UNIQUE INDEX IF NOT EXISTS idx_api_key_one_active_billing_team ON api_key_billing_team_history(api_key_id) WHERE valid_to IS NULL",
			"CREATE INDEX IF NOT EXISTS idx_billing_team_active_members ON api_key_billing_team_history(team_id, api_key_id) WHERE valid_to IS NULL",
			"CREATE INDEX IF NOT EXISTS idx_billing_team_history_lookup ON api_key_billing_team_history(api_key_id, valid_from, valid_to)",
		},
	},
}

var assessmentTables = []tableDef{
	{
		name: "model_assessments",
		columns: [][2]string{
			{"id", "TEXT PRIMARY KEY"},
			{"model_id", "TEXT NOT NULL"},
			{"provider_id", "TEXT NOT NULL"},
			{"status", "TEXT NOT NULL DEFAULT 'unknown'"},
			{"latency_p50", "INTEGER"},
			{"latency_p95", "INTEGER"},
			{"success_rate", "REAL DEFAULT 0"},
			{"supports_vision", "INTEGER DEFAULT 0"},
			{"supports_tool_call", "INTEGER DEFAULT 0"},
			{"supports_streaming", "INTEGER DEFAULT 0"},
			{"supports_structured_output", "INTEGER DEFAULT 0"},
			{"max_context_window", "INTEGER"},
			{"max_output_tokens", "INTEGER"},
			{"categories", "TEXT DEFAULT '[]'"},
			{"fitness_scores", "TEXT DEFAULT '{}'"},
			{"tier", "TEXT DEFAULT 'balanced'"},
			{"last_tested", "TEXT"},
			{"last_error", "TEXT"},
			{"consecutive_fails", "INTEGER DEFAULT 0"},
			{"probe_count", "INTEGER DEFAULT 0"},
			{"created_at", "TEXT NOT NULL"},
			{"updated_at", "TEXT NOT NULL"},
		},
	},
}

// agentSessionTables is the Go-only table backing per-agent-session usage
// aggregation (issue #2710, mirror of OmniRoute migration 229 /
// lib/db/agentSessions.ts): one aggregate row per coding-agent session, keyed
// by an opaque fingerprint of the client key and the client's session id.
// Requests without an explicit client session id join the key's most recent
// anonymous session (client_session_id IS NULL) seen within the idle window.
// Written from inside WriteUsageBundle's transaction, so a usage row and its
// session counters always move together. Column names and shapes follow the
// upstream migration so a Go database stays readable by a future upstream
// port of the same feature.
var agentSessionTables = []tableDef{
	{
		name: "agent_sessions",
		columns: [][2]string{
			{"id", "TEXT PRIMARY KEY"},
			// The masked CLIENT key the usageHistory row attributes the
			// request to (#365); '' for unattributed requests. Scoping by
			// key is what keeps one key from writing into another's session.
			{"client_key", "TEXT NOT NULL DEFAULT ''"},
			// The client's own session id; NULL for sessions created by the
			// idle-window join, which is what the join looks up.
			{"client_session_id", "TEXT"},
			{"first_seen_at", "TEXT NOT NULL"},
			{"last_seen_at", "TEXT NOT NULL"},
			{"request_count", "INTEGER NOT NULL DEFAULT 0"},
			{"error_count", "INTEGER NOT NULL DEFAULT 0"},
			// input is cache-inclusive (the way the usage extractors report
			// prompt tokens); output includes reasoning.
			{"tokens_input", "INTEGER NOT NULL DEFAULT 0"},
			{"tokens_output", "INTEGER NOT NULL DEFAULT 0"},
			{"tokens_cache_read", "INTEGER NOT NULL DEFAULT 0"},
			{"tokens_cache_creation", "INTEGER NOT NULL DEFAULT 0"},
			{"tokens_reasoning", "INTEGER NOT NULL DEFAULT 0"},
			{"cost", "REAL NOT NULL DEFAULT 0"},
			{"last_provider", "TEXT"},
			{"last_model", "TEXT"},
			{"last_connection_id", "TEXT"},
		},
		indexes: []string{
			// Serves both the idle-window lookup and the dashboard's
			// per-key listing.
			"CREATE INDEX IF NOT EXISTS idx_agent_sessions_key_last_seen ON agent_sessions(client_key, last_seen_at DESC)",
		},
	},
}

// modelIntelligenceTables is the Go-only table backing model intelligence
// scores (issue #2678, port of OmniRoute migration 097_model_intelligence.sql):
// per-model task-fit rows from the synced Arena ELO leaderboards
// (source='arena_elo') and from operator overrides (source='user_override').
// Resolution order is user_override > arena_elo; a model with no row keeps
// whatever ordering the gateway already produces. Column names follow the
// issue's field list (model, vendor, category, rank, score, ci, votes,
// license, source, synced_at) — OmniRoute's elo_raw/confidence pair is carried
// as ci/votes instead, so a synced row keeps the leaderboard's own numbers.
var modelIntelligenceTables = []tableDef{
	{
		name: "model_intelligence",
		columns: [][2]string{
			{"model", "TEXT NOT NULL"},
			{"vendor", "TEXT NOT NULL DEFAULT ''"},
			{"category", "TEXT NOT NULL"},
			{"rank", "INTEGER"},
			{"score", "REAL NOT NULL"},
			{"ci", "REAL"},
			{"votes", "INTEGER"},
			{"license", "TEXT NOT NULL DEFAULT ''"},
			{"source", "TEXT NOT NULL"},
			{"synced_at", "TEXT NOT NULL"},
			// TTL for synced data; NULL = never expires (overrides).
			{"expires_at", "TEXT"},
		},
		primaryKey: "PRIMARY KEY (model, source, category)",
		indexes: []string{
			// Serves the consumption lookup (one batched read per ordering
			// window) and the per-source health/clear queries.
			"CREATE INDEX IF NOT EXISTS idx_mi_model_category ON model_intelligence (model, category)",
			"CREATE INDEX IF NOT EXISTS idx_mi_source ON model_intelligence (source)",
			"CREATE INDEX IF NOT EXISTS idx_mi_expires ON model_intelligence (expires_at) WHERE expires_at IS NOT NULL",
		},
	},
}

var supersededIndexes = []string{
	"DROP INDEX IF EXISTS idx_ca_ts_prov",
	"DROP INDEX IF EXISTS idx_ca_ts_model",
	"DROP INDEX IF EXISTS idx_uh_provider",
	"DROP INDEX IF EXISTS idx_uh_apikey",
	"DROP INDEX IF EXISTS idx_uh_clientkey",
}
