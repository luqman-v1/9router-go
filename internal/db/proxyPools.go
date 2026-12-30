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

func (r *Repo) invalidateActivePoolIDs() {
	r.activePoolIDs.Store((*[]string)(nil))
}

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

func randomID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("pool-%d", time.Now().UnixNano())
	}
	return fmt.Sprintf("%x", b)
}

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

func (r *Repo) DeleteProxyPool(id string) error {
	_, err := r.db.Exec(`DELETE FROM proxyPools WHERE id = ?`, id)
	proxyPoolCache.Delete(id)
	r.invalidateActivePoolIDs()
	return err
}

var proxyPoolWriteMu sync.Mutex

type poolRowExecutor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type proxyPoolRowState struct {
	isActiveInt int
	testStatus  string
}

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

const proxyPoolRowSelect = `SELECT data, isActive, testStatus FROM proxyPools WHERE id = ?`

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

func (r *Repo) SetProxyPoolStatus(id string, status string, latencyMs int64) error {
	err := r.updateProxyPoolRow(id, func(existing map[string]any, row *proxyPoolRowState) {
		existing["lastTestedAt"] = time.Now().UTC().Format(time.RFC3339)
		existing["latency"] = latencyMs
		row.testStatus = status
	})
	proxyPoolCache.Delete(id)
	return err
}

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
