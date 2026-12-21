package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	json "encoding/json/v2"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"9router/proxy/internal/handlerutil"
)

// ProxyPool represents a pool of proxy URLs for routing requests.
type ProxyPool struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	IsActive    bool     `json:"isActive"`
	URLs        []string `json:"urls"`
	Strategy    string   `json:"strategy"` // "round-robin" or "random"
	Type        string   `json:"type"`     // "http", "vercel", "cloudflare", "deno", "netlify"
	NoProxy     string   `json:"noProxy"`
	StrictProxy bool     `json:"strictProxy"`
	index       uint64   // atomic counter for round-robin
}

// IsEdgeRelay reports whether a pool is an edge relay (vercel/cloudflare/deno/
// netlify) rather than a dialable HTTP proxy. A relay is an ordinary HTTPS
// endpoint that forwards to whichever upstream the x-relay-target / x-relay-path
// headers name, so it must never be dialed with http.ProxyURL — that produces
// "malformed HTTP status code".
//
// A pool typed "http" (or with no type) whose URL sits on a known edge platform
// is still a relay: those hosts answer HTTP requests, not CONNECT tunnels, so a
// pasted relay URL created with the wrong type would otherwise be dialed as a
// proxy and every request would fail. The URL host decides in that case, which is
// what keeps this predicate and the pool's actual transport from disagreeing.
//
// One predicate for all four platforms: they share a contract, so a fifth edge
// runtime belongs here rather than in every caller's own list.
func (p *ProxyPool) IsEdgeRelay() bool {
	if p == nil {
		return false
	}
	switch p.Type {
	case "vercel", "cloudflare", "deno", "netlify":
		return true
	case "", "http":
		for _, u := range p.URLs {
			if IsEdgeRelayURL(u) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// IsEdgeRelayURL reports whether a URL is hosted on a platform that serves edge
// relays rather than CONNECT proxies (Vercel, Cloudflare Workers, Deno Deploy,
// Netlify Functions). It exists so a relay URL pasted into a pool declared as a
// plain HTTP proxy is recognised for what it is before any dial.
func IsEdgeRelayURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	for _, suffix := range []string{"vercel.app", "workers.dev", "deno.dev", "netlify.app"} {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return strings.HasSuffix(strings.ToLower(u.Path), "/.netlify/functions/relay")
}

var proxyPoolCache sync.Map // map[string]*ProxyPool

// invalidateActivePoolIDs drops this Repo's rotation candidate cache. It
// stores a typed nil pointer rather than a nil slice: a nil slice asserts to
// []string successfully, which would leave the cache permanently empty.
func (r *Repo) invalidateActivePoolIDs() {
	r.activePoolIDs.Store((*[]string)(nil))
}

// GetProxyPool reads a proxy pool from the proxyPools table.
//
// The cache is checked first: GetProxyPool sits on the request forwarding
// path, and the invalidation discipline (every write path below deletes the
// cache entry) means a hit is never stale, so reading and parsing the row
// before checking the cache would waste a read plus a JSON decode on every
// proxied request that hits one.
func (r *Repo) GetProxyPool(poolID string) (*ProxyPool, error) {
	if cached, ok := proxyPoolCache.Load(poolID); ok {
		if pool, ok := cached.(*ProxyPool); ok {
			return pool, nil
		}
	}

	var data string
	var isActive any
	err := r.db.QueryRow(
		`SELECT data, isActive FROM proxyPools WHERE id = ?`, poolID,
	).Scan(&data, &isActive)
	if err != nil {
		return nil, fmt.Errorf("proxy pool %s: %w", poolID, err)
	}
	var active bool
	switch v := isActive.(type) {
	case bool:
		active = v
	case int64:
		active = v != 0
	case float64:
		active = v != 0
	default:
		return nil, fmt.Errorf("proxy pool %s: unsupported isActive type %T", poolID, isActive)
	}

	var raw map[string]any
	if err := json.Unmarshal([]byte(data), &raw); err != nil {
		return nil, fmt.Errorf("parse pool data: %w", err)
	}

	pool := &ProxyPool{
		ID:       poolID,
		IsActive: active,
		Name:     handlerutil.GetString(raw, "name"),
		Strategy: handlerutil.GetString(raw, "strategy"),
	}

	if urls, ok := raw["urls"].([]any); ok {
		for _, u := range urls {
			if s, ok := u.(string); ok && s != "" {
				pool.URLs = append(pool.URLs, s)
			}
		}
	}
	if len(pool.URLs) == 0 {
		if singleURL := handlerutil.GetString(raw, "proxyUrl"); singleURL != "" {
			pool.URLs = append(pool.URLs, singleURL)
		}
	}

	pool.Type = handlerutil.GetString(raw, "type")
	if pool.Type == "" {
		pool.Type = "http"
	}
	pool.NoProxy = handlerutil.GetString(raw, "noProxy")
	if sp, ok := raw["strictProxy"].(bool); ok {
		pool.StrictProxy = sp
	}

	if pool.Strategy == "" {
		pool.Strategy = "round-robin"
	}

	// Store the freshly-read pool. If another goroutine won the race, return
	// its value instead of overwriting — never mutate a value in the cache,
	// since concurrent readers use it lock-free via NextURL.
	actual, _ := proxyPoolCache.LoadOrStore(poolID, pool)
	if pool, ok := actual.(*ProxyPool); ok {
		return pool, nil
	}
	return pool, nil
}

// NextURL returns the next proxy URL using round-robin selection.
func (p *ProxyPool) NextURL() string {
	if len(p.URLs) == 0 {
		return ""
	}
	idx := atomic.AddUint64(&p.index, 1)
	return p.URLs[idx%uint64(len(p.URLs))]
}

// ProxyPoolData is the JSON payload stored in the proxyPools.data column for
// deploy-type pools. Field order matches what the Next.js dashboard writes so
// the shared DB stays byte-compatible.
type ProxyPoolData struct {
	Name         string  `json:"name"`
	ProxyURL     string  `json:"proxyUrl"`
	NoProxy      string  `json:"noProxy"`
	Type         string  `json:"type"`
	StrictProxy  bool    `json:"strictProxy"`
	LastTestedAt *string `json:"lastTestedAt"`
	LastError    *string `json:"lastError"`
	// IsActive controls the proxyPools.isActive column on insert; nil defaults to active (1).
	// Excluded from the JSON data blob to keep byte-compatibility with the shared schema.
	IsActive *bool `json:"-"`
}

// InsertProxyPool inserts a new proxy pool row and returns the pool object in
// the same shape as the dashboard's createProxyPool result.
func (r *Repo) InsertProxyPool(d ProxyPoolData) (map[string]any, error) {
	id := randomID()
	now := time.Now().UTC().Format(time.RFC3339)
	active := true
	if d.IsActive != nil {
		active = *d.IsActive
	}
	dataBytes, err := json.Marshal(d)
	if err != nil {
		return nil, fmt.Errorf("marshal pool data: %w", err)
	}
	_, err = r.db.Exec(
		`INSERT INTO proxyPools (id, isActive, testStatus, data, createdAt, updatedAt) VALUES (?, ?, ?, ?, ?, ?)`,
		id, active, "unknown", string(dataBytes), now, now,
	)
	if err != nil {
		return nil, fmt.Errorf("insert proxy pool: %w", err)
	}
	r.invalidateActivePoolIDs()
	return map[string]any{
		"id":           id,
		"name":         d.Name,
		"proxyUrl":     d.ProxyURL,
		"noProxy":      d.NoProxy,
		"type":         d.Type,
		"strictProxy":  d.StrictProxy,
		"isActive":     active,
		"testStatus":   "unknown",
		"lastTestedAt": nil,
		"lastError":    nil,
		"createdAt":    now,
		"updatedAt":    now,
	}, nil
}

// randomID returns a random hex id (uuid-shaped, like the dashboard's uuidv4).
func randomID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("pool-%d", time.Now().UnixNano())
	}
	return fmt.Sprintf("%x", b)
}

// ListProxyPools returns all proxy pools with their data unpacked.
//
// testStatus is nullable in the shared schema and this database is written by
// both dashboards, so a pool row can legitimately carry NULL there. Scanning it
// as a plain string would fail the whole read and blank the tab over one pool
// that has simply never been probed; the missing value reads as "" here. Any
// other scan failure still aborts: that is a broken read, not an absent value.
func (r *Repo) ListProxyPools() ([]map[string]any, error) {
	rows, err := r.db.Query(`SELECT id, isActive, testStatus, data, createdAt, updatedAt FROM proxyPools ORDER BY createdAt DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []map[string]any
	for rows.Next() {
		var id, dataStr, createdAt, updatedAt string
		var isActive any
		var testStatus sql.NullString
		if err := rows.Scan(&id, &isActive, &testStatus, &dataStr, &createdAt, &updatedAt); err != nil {
			return nil, fmt.Errorf("scan proxyPools: %w", err)
		}
		var active bool
		switch v := isActive.(type) {
		case bool:
			active = v
		case int64:
			active = v != 0
		case float64:
			active = v != 0
		default:
			return nil, fmt.Errorf("scan proxyPools: unsupported isActive type %T", isActive)
		}
		var poolData map[string]any
		if err := json.Unmarshal([]byte(dataStr), &poolData); err != nil {
			poolData = make(map[string]any)
		}
		poolData["id"] = id
		poolData["isActive"] = active
		poolData["testStatus"] = testStatus.String
		poolData["createdAt"] = createdAt
		poolData["updatedAt"] = updatedAt
		list = append(list, poolData)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate proxyPools: %w", err)
	}
	if list == nil {
		list = []map[string]any{}
	}
	return list, nil
}

// ActivePoolIDs returns the ids of every active pool that carries a URL, in
// creation order. Proxy rotation picks from this list, so it is cached: the
// list is read on the forwarding hot path and changes only when a pool is
// written. Every mutation below drops the cache, so a stale entry cannot
// outlive a change to the pool table.
//
// The cache is per-Repo rather than package state because the answer belongs
// to one database: two Repos over different handles would otherwise read each
// other's pools.
func (r *Repo) ActivePoolIDs() []string {
	// A cached-but-nil pointer means invalidated: dereferencing it would panic,
	// so both the empty list and the miss fall through to a fresh read.
	if cached, ok := r.activePoolIDs.Load().(*[]string); ok && cached != nil {
		return *cached
	}
	ids := r.queryActivePoolIDs()
	r.activePoolIDs.Store(&ids)
	return ids
}

// queryActivePoolIDs reads the candidate list straight from the table. The
// filter runs in SQL and the payload decodes into a typed struct, so a database
// holding many pools does not pay for rows rotation can never pick.
func (r *Repo) queryActivePoolIDs() []string {
	rows, err := r.db.QueryContext(context.Background(), `SELECT id, data FROM proxyPools WHERE isActive = TRUE ORDER BY createdAt`)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id, data string
		if err := rows.Scan(&id, &data); err != nil {
			continue
		}
		var payload struct {
			ProxyURL string   `json:"proxyUrl"`
			URLs     []string `json:"urls"`
		}
		if err := json.Unmarshal([]byte(data), &payload); err != nil {
			continue
		}
		if poolPayloadHasURL(payload.ProxyURL, payload.URLs) {
			ids = append(ids, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil
	}
	return ids
}

// poolPayloadHasURL reports whether a pool carries at least one URL. A pool
// without one cannot serve a request, so rotation must not select it — that
// would hand a share of the traffic to a pool the resolver then refuses.
func poolPayloadHasURL(proxyURL string, urls []string) bool {
	if strings.TrimSpace(proxyURL) != "" {
		return true
	}
	for _, u := range urls {
		if strings.TrimSpace(u) != "" {
			return true
		}
	}
	return false
}

// IsProxyPoolRotation reports whether a saved value means "rotate across the
// active pools". Only the two values the provider card offers are accepted: it
// writes exactly `round-robin` and `random`. `sticky` is deliberately not
// accepted — it is a connection-rotation value, and taking it here used to
// serve round-robin, promising an affinity this rotation does not keep.
func IsProxyPoolRotation(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "round-robin", "roundrobin", "random":
		return true
	}
	return false
}

// DeleteProxyPool removes a proxy pool by id.
func (r *Repo) DeleteProxyPool(id string) error {
	_, err := r.db.Exec(`DELETE FROM proxyPools WHERE id = ?`, id)
	proxyPoolCache.Delete(id)
	r.invalidateActivePoolIDs()
	return err
}

// proxyPoolWriteMu serialises the proxyPools read-modify-write cycle between
// the goroutines of one process. The row's data column is one JSON blob that
// the operator's PUT, the background health check and the pool test endpoint
// all read, merge into and write back, so two writers that interleave silently
// drop each other's fields. updateProxyPoolRow adds the database-level lock
// that makes the serialisation hold across the processes sharing the database.
var proxyPoolWriteMu sync.Mutex

// poolRowExecutor is the statement surface shared by *sql.Conn and *sql.Tx, so
// one read-merge-write body runs under either engine's lock.
type poolRowExecutor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// proxyPoolRowState carries the row columns a merge may change from the read
// into the UPDATE. isActive is kept as 0/1 and written back as a bool, which
// both engines accept for the column's declared type.
type proxyPoolRowState struct {
	isActiveInt int
	testStatus  string
}

// updateProxyPoolRow runs one read-merge-write cycle for a proxy pool row: it
// reads data, isActive and testStatus, hands them to updates for merging, and
// writes the row back. The whole cycle runs under proxyPoolWriteMu plus a
// database-level lock, so a writer in another process cannot read the row
// between this writer's read and its write.
//
// On SQLite the lock is BEGIN IMMEDIATE, taken before the row is read — a
// deferred transaction would only take the write lock at the UPDATE, leaving
// the read-merge window open. On PostgreSQL the row is selected FOR UPDATE
// inside the transaction, so a concurrent writer's commit re-reads the row
// this transaction is about to overwrite.
func (r *Repo) updateProxyPoolRow(id string, updates func(data map[string]any, row *proxyPoolRowState)) error {
	proxyPoolWriteMu.Lock()
	defer proxyPoolWriteMu.Unlock()

	ctx := context.Background()
	if engineOf(r.db) == EnginePostgres {
		tx, err := r.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("update proxy pool %s: begin: %w", id, err)
		}
		defer func() { _ = tx.Rollback() }()
		if err := mergeProxyPoolRow(ctx, tx, proxyPoolRowSelect+" FOR UPDATE", id, updates); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("update proxy pool %s: commit: %w", id, err)
		}
		return nil
	}

	conn, err := r.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("update proxy pool %s: acquire connection: %w", id, err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("update proxy pool %s: begin: %w", id, err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	if err := mergeProxyPoolRow(ctx, conn, proxyPoolRowSelect, id, updates); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("update proxy pool %s: commit: %w", id, err)
	}
	committed = true
	return nil
}

// proxyPoolRowSelect reads the three columns every proxyPools merge needs.
const proxyPoolRowSelect = `SELECT data, isActive, testStatus FROM proxyPools WHERE id = ?`

// mergeProxyPoolRow reads the row on ex, applies updates, and writes the row
// back on the same executor, so the read and the write share one database-level
// lock. A row that cannot be read or parsed is not replaced: the merge would
// write back only its own fields and drop everything else the row carried.
func mergeProxyPoolRow(ctx context.Context, ex poolRowExecutor, selectSQL, id string, updates func(data map[string]any, row *proxyPoolRowState)) error {
	var row proxyPoolRowState
	var dataStr string
	var isActive any
	if err := ex.QueryRowContext(ctx, selectSQL, id).Scan(&dataStr, &isActive, &row.testStatus); err != nil {
		return fmt.Errorf("read proxy pool %s: %w", id, err)
	}
	row.isActiveInt = scanBoolAsInt(isActive)
	var existing map[string]any
	if err := json.Unmarshal([]byte(dataStr), &existing); err != nil {
		return fmt.Errorf("parse pool %s data: %w", id, err)
	}
	if existing == nil {
		existing = make(map[string]any)
	}
	updates(existing, &row)
	dataBytes, err := json.Marshal(existing)
	if err != nil {
		return fmt.Errorf("marshal pool %s data: %w", id, err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := ex.ExecContext(ctx,
		`UPDATE proxyPools SET data = ?, isActive = ?, testStatus = ?, updatedAt = ? WHERE id = ?`,
		string(dataBytes), row.isActiveInt != 0, row.testStatus, now, id,
	); err != nil {
		return fmt.Errorf("write proxy pool %s: %w", id, err)
	}
	return nil
}

// UpdateProxyPool updates a proxy pool's data, isActive, and testStatus. The
// read-merge-write runs as one transaction so a concurrent status write cannot
// erase the operator's fields, and vice versa.
func (r *Repo) UpdateProxyPool(id string, updates map[string]any) error {
	err := r.updateProxyPoolRow(id, func(existing map[string]any, row *proxyPoolRowState) {
		for k, v := range updates {
			if k == "isActive" {
				if b, ok := v.(bool); ok {
					if b {
						row.isActiveInt = 1
					} else {
						row.isActiveInt = 0
					}
				}
			} else if k == "testStatus" {
				if s, ok := v.(string); ok {
					row.testStatus = s
				}
			} else if k != "id" && k != "createdAt" && k != "updatedAt" {
				existing[k] = v
			}
		}
	})
	proxyPoolCache.Delete(id)
	r.invalidateActivePoolIDs()
	return err
}

// SetProxyPoolStatus updates only testStatus and lastTestedAt on a pool. The
// read-merge-write runs as one transaction so the status write cannot erase a
// field the operator saved while the test was running.
func (r *Repo) SetProxyPoolStatus(id string, status string, latencyMs int64) error {
	err := r.updateProxyPoolRow(id, func(existing map[string]any, row *proxyPoolRowState) {
		existing["lastTestedAt"] = time.Now().UTC().Format(time.RFC3339)
		existing["latency"] = latencyMs
		row.testStatus = status
	})
	proxyPoolCache.Delete(id)
	return err
}

// scanBoolAsInt normalizes an isActive column scanned through any: SQLite
// returns int64, PostgreSQL returns bool, both map to 0/1 for legacy callers.
func scanBoolAsInt(v any) int {
	switch n := v.(type) {
	case bool:
		if n {
			return 1
		}
		return 0
	case int64:
		return int(n)
	case float64:
		return int(n)
	}
	return 0
}
