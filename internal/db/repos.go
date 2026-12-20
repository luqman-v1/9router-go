package db

import (
	"database/sql"
	"sync"
	"sync/atomic"
	"time"
)

// Repo wraps the SQLite handle and groups all persistence queries.
//
// The queries live in files named after the table they touch, so this file
// holds only the type every reader hangs off:
//
//	apikeys.go        apiKeys
//	connections.go    providerConnections
//	providernodes.go  providerNodes
//	combos.go         combos
//	aliases.go        kv scopes: modelAliases, customModels
type Repo struct {
	db *sql.DB

	// activePoolIDs caches ActivePoolIDs. It lives on the Repo rather than in
	// package state because the answer belongs to one database: two Repos over
	// different handles would otherwise read each other's pool list.
	activePoolIDs atomic.Value // *[]string
	// jbRules caches the resolved jailbreak configuration (exact bindings,
	// presets, keyword and exclude rules) as one immutable snapshot, so a
	// request resolves injection without querying or compiling anything.
	// Every jailbreak write stores nil to invalidate it. Like activePoolIDs
	// it lives on the Repo because the answer belongs to one database.
	jbRules atomic.Value // *jailbreakRuleset
	// nodeSpend caches the incremental spend base of a custom provider node's
	// lifetime token quota (ProviderTokenUsage). Like activePoolIDs it lives on
	// the Repo: the base is only true for the database it was summed from, so
	// two Repos over different handles must not share one. Map plus mutex
	// rather than atomic.Value because a read updates the entry it found
	// (watermark and total) instead of replacing a whole snapshot.
	nodeSpendMu sync.Mutex
	nodeSpend   map[string]nodeSpendEntry
	// jbBuild serialises snapshot rebuilds so concurrent first requests after
	// a write build it once.
	jbBuild sync.Mutex
	// settingsCache holds the parsed settings row. It lives on the Repo for
	// the same reason activePoolIDs does: the answer belongs to one database.
	settingsCache atomic.Pointer[cachedSettings]
	// rawSettingsCache holds the same row parsed as the raw map the
	// request-path helpers read one key from. It is keyed on the row's raw
	// string exactly like settingsCache: those helpers used to pay a full
	// json.Unmarshal of the row per request.
	rawSettingsCache atomic.Pointer[cachedRawSettings]
	// vault is the optional credential vault. It is stored rather than held by
	// value so a key rotation can swap the live vault without touching any
	// reader that already captured a *Repo. A nil value means "no vault", which
	// is every install that never set ROUTER_MASTER_KEY.
	vault atomic.Value // *vault.Vault
	// auditRecorder is the running tamper-evident audit recorder, or nil when
	// auditing is off. It is stored rather than held by value for the same
	// reason as vault: the router is built before the boot hook starts the
	// recorder, so a handler reads it per request instead of snapshotting a
	// nil at construction. See audit_recorder.go.
	auditRecorder atomic.Value // *audit.Recorder
	// budgetColsOnce/budgetCols cache whether the apiKeys table carries the
	// F-2 budget columns. The answer is a property of the schema, which does
	// not change while the process runs, and the probe sits on the dashboard's
	// boot path — so it runs once, like settingsCache.
	budgetColsOnce sync.Once
	budgetCols     bool
	// extraBody caches every custom model's extraBody so the request path
	// merges it without a query. Every customModels write bumps extraBodyGen,
	// which retires the snapshot built under the older generation.
	extraBody      atomic.Pointer[extraBodySnapshot]
	extraBodyGen   atomic.Uint64
	extraBodyBuild sync.Mutex
	// keyUsage accumulates per-key request counts in memory and flushes them
	// to apiKeys as one delta at most once per flush interval, instead of one
	// UPDATE per request on the auth hot path. usedCount/lastUsedAt are
	// dashboard bookkeeping, so a crash loses at most one interval of counts.
	keyUsageMu sync.Mutex
	keyUsage   map[string]*keyUsageDelta
	// blockedIPs caches the blocked-IP set in-process. The gate that reads it
	// runs on every request and the set changes only through BlockIP and
	// UnblockIP, so reads are served from memory: a write in this process
	// invalidates the set, and a TTL re-read keeps a second process on the
	// same database converging (issue #2836).
	blockedIPsMu sync.Mutex
	blockedIPs   map[string]struct{}
	blockedIPsAt time.Time
}

// keyUsageDelta is the not-yet-persisted usage of one API key.
type keyUsageDelta struct {
	count      int
	lastUsedAt string
	lastFlush  time.Time
}

// apiKeyUsageFlushInterval bounds how long request counts sit in memory
// before they are written. A var so tests can shorten it.
var apiKeyUsageFlushInterval = 5 * time.Second

// cachedSettings is one parsed settings row and the row content it was
// parsed from.
type cachedSettings struct {
	raw   string
	value *SettingsData
}

// cachedRawSettings caches the settings row's raw-map parse, keyed on the row's
// raw string. The three request-path helpers that read one key each (rate-limit
// defaults, the guardrails kill-switch, a provider's header overrides) each
// reached the row through SettingsRawForRequest, so every request paid one full
// unmarshal of the row plus one shallow copy of the whole map per caller.
type cachedRawSettings struct {
	raw   string
	value map[string]any
}

// nowUTC is the timestamp format every connection write stamps.
func nowUTC() string { return time.Now().UTC().Format(time.RFC3339) }

// NewRepo creates a new repository instance using the provided SQL database connection.
func NewRepo(db *sql.DB) *Repo {
	return &Repo{db: db}
}

// RawDB returns the underlying *sql.DB connection for direct queries.
func (r *Repo) RawDB() *sql.DB {
	return r.db
}

// engineOf reports the engine of a database handle. The process-wide handle
// opened by InitGlobalDatabase records its engine in CurrentEngine; handles
// opened directly (dbmigrate CLI, tests) fall back to sniffing the driver via
// engineOfHandle in schema.go.
func engineOf(db *sql.DB) Engine {
	if global, err := GetConnection(); err == nil && global == db {
		return CurrentEngine()
	}
	return engineOfHandle(db)
}

// Engine reports the engine of this Repo's handle.
func (r *Repo) Engine() Engine {
	return engineOf(r.db)
}
