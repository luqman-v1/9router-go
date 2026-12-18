package db

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strconv"
	"time"
)

// Per-agent-session usage aggregation (issue #2710, port of OmniRoute
// lib/db/agentSessions.ts): one aggregate row per coding-agent session.
// recordAgentSessionTx runs INSIDE WriteUsageBundle's transaction, so a usage
// row and its session counters always move together.

// AgentSessionIdleWindow is how far back a request without a client session id
// joins the key's most recent anonymous session; older ones start a new
// session. (OmniRoute AGENT_SESSION_IDLE_WINDOW_MS.)
const AgentSessionIdleWindow = 30 * time.Minute

// AgentSessionTokens are the session's token buckets. Input includes cache
// reads and writes, the way the usage extractors report prompt tokens; output
// includes reasoning.
type AgentSessionTokens struct {
	Input         int64
	Output        int64
	CacheRead     int64
	CacheCreation int64
	Reasoning     int64
}

// AgentSessionUpsert is one request's contribution to its agent session.
type AgentSessionUpsert struct {
	// ClientKey is the masked CLIENT key the usageHistory row attributes the
	// request to (#365). Sessions are scoped by it: one key can never write
	// into another key's session. Empty for unattributed requests.
	ClientKey string
	// ClientSessionID is the client's own session id, empty when the request
	// carries none — such requests join the key's most recent anonymous
	// session within the idle window instead.
	ClientSessionID string
	Provider        string
	Model           string
	ConnectionID    string
	Cost            float64
	Success         bool
	Tokens          AgentSessionTokens
}

// AgentSessionRow is one stored session, as the dashboard lists it.
type AgentSessionRow struct {
	ID              string
	ClientKey       string
	ClientSessionID *string
	FirstSeenAt     string
	LastSeenAt      string
	RequestCount    int64
	ErrorCount      int64
	TokensInput     int64
	TokensOutput    int64
	TokensCacheRead int64
	TokensCacheCre  int64
	TokensReasoning int64
	Cost            float64
	LastProvider    *string
	LastModel       *string
	LastConnID      *string
}

// AgentSessionFilter narrows ListAgentSessions; absent fields do not filter.
type AgentSessionFilter struct {
	ClientKey string
	Sort      string // lastSeen | firstSeen | requests | tokens | cost
	Order     string // asc | desc
	Limit     int
	Offset    int
}

// AgentSessionRowID is the stored primary key for an explicit client session
// id, scoped to the API key: an opaque fingerprint of
// clientKey + \x1f + clientSessionId. Same shape as OmniRoute's
// clientSessionRowId (as_ + 32 hex chars), so the ids read the same.
func AgentSessionRowID(clientKey, clientSessionID string) string {
	h := sha256.Sum256([]byte(clientKey + "\x1f" + clientSessionID))
	return "as_" + hex.EncodeToString(h[:])[:32]
}

// newAgentSessionRowID mints the id of a session created by the idle-window
// join, which has no client-side id to fingerprint.
func newAgentSessionRowID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand never fails on Linux; fall back to a time-derived id
		// rather than dropping the request's usage.
		return "as_" + fmt.Sprintf("%032x", time.Now().UnixNano())
	}
	return "as_" + hex.EncodeToString(b)
}

const agentSessionUpsertSQL = `
INSERT INTO agent_sessions (
	id, client_key, client_session_id, first_seen_at, last_seen_at, request_count,
	error_count, tokens_input, tokens_output, tokens_cache_read, tokens_cache_creation,
	tokens_reasoning, cost, last_provider, last_model, last_connection_id
) VALUES (?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	first_seen_at = CASE WHEN excluded.first_seen_at < agent_sessions.first_seen_at
		THEN excluded.first_seen_at ELSE agent_sessions.first_seen_at END,
	last_seen_at = CASE WHEN excluded.last_seen_at > agent_sessions.last_seen_at
		THEN excluded.last_seen_at ELSE agent_sessions.last_seen_at END,
	request_count = agent_sessions.request_count + 1,
	error_count = agent_sessions.error_count + excluded.error_count,
	tokens_input = agent_sessions.tokens_input + excluded.tokens_input,
	tokens_output = agent_sessions.tokens_output + excluded.tokens_output,
	tokens_cache_read = agent_sessions.tokens_cache_read + excluded.tokens_cache_read,
	tokens_cache_creation = agent_sessions.tokens_cache_creation + excluded.tokens_cache_creation,
	tokens_reasoning = agent_sessions.tokens_reasoning + excluded.tokens_reasoning,
	cost = agent_sessions.cost + excluded.cost,
	last_provider = COALESCE(excluded.last_provider, agent_sessions.last_provider),
	last_model = COALESCE(excluded.last_model, agent_sessions.last_model),
	last_connection_id = COALESCE(excluded.last_connection_id, agent_sessions.last_connection_id)`

// findIdleWindowSessionTx returns the id of the key's most recent anonymous
// session (client_session_id IS NULL) seen within the idle window, or "".
func findIdleWindowSessionTx(ctx context.Context, tx *sql.Tx, clientKey, cutoff string) (string, error) {
	var id string
	err := tx.QueryRowContext(ctx,
		`SELECT id FROM agent_sessions
		 WHERE client_key = ? AND client_session_id IS NULL AND last_seen_at >= ?
		 ORDER BY last_seen_at DESC LIMIT 1`,
		clientKey, cutoff,
	).Scan(&id)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return id, err
}

// recordAgentSessionTx resolves the request's session and upserts its
// counters. tx is the caller's transaction (WriteUsageBundle's), so the
// session counters commit atomically with the usage row — a rolled-back
// bundle never leaves a session row behind, and a dedup no-op never double
// counts.
func recordAgentSessionTx(ctx context.Context, tx *sql.Tx, s AgentSessionUpsert) error {
	now := time.Now().UTC().Format(time.RFC3339)
	id := ""
	if s.ClientSessionID != "" {
		id = AgentSessionRowID(s.ClientKey, s.ClientSessionID)
	} else {
		cutoff := time.Now().UTC().Add(-AgentSessionIdleWindow).Format(time.RFC3339)
		var err error
		if id, err = findIdleWindowSessionTx(ctx, tx, s.ClientKey, cutoff); err != nil {
			return fmt.Errorf("agent session idle lookup: %w", err)
		}
		if id == "" {
			id = newAgentSessionRowID()
		}
	}

	errorCount := 0
	if !s.Success {
		errorCount = 1
	}
	var lastProvider, lastModel, lastConn any
	if s.Provider != "" {
		lastProvider = s.Provider
	}
	if s.Model != "" {
		lastModel = s.Model
	}
	if s.ConnectionID != "" {
		lastConn = s.ConnectionID
	}
	if _, err := tx.ExecContext(ctx, agentSessionUpsertSQL,
		id, s.ClientKey, nullableText(s.ClientSessionID), now, now,
		errorCount, s.Tokens.Input, s.Tokens.Output, s.Tokens.CacheRead,
		s.Tokens.CacheCreation, s.Tokens.Reasoning, s.Cost,
		lastProvider, lastModel, lastConn,
	); err != nil {
		return fmt.Errorf("upsert agent session: %w", err)
	}
	return nil
}

func nullableText(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// agentSessionSortColumns maps the list endpoint's sort names to SQL columns.
var agentSessionSortColumns = map[string]string{
	"lastSeen":  "last_seen_at",
	"firstSeen": "first_seen_at",
	"requests":  "request_count",
	"tokens":    "(tokens_input + tokens_output)",
	"cost":      "cost",
}

// ListAgentSessions returns one page of the agent-session aggregate for the
// dashboard. The filter's absent fields do not filter.
func (r *Repo) ListAgentSessions(ctx context.Context, f AgentSessionFilter) ([]AgentSessionRow, int, error) {
	where := ""
	args := []any{}
	if f.ClientKey != "" {
		where = " WHERE client_key = ?"
		args = append(args, f.ClientKey)
	}

	sortCol, ok := agentSessionSortColumns[f.Sort]
	if !ok {
		sortCol = "last_seen_at"
	}
	order := "DESC"
	if f.Order == "asc" {
		order = "ASC"
	}
	limit := f.Limit
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}

	var total int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM agent_sessions`+where, args...,
	).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count agent sessions: %w", err)
	}

	query := `SELECT id, client_key, client_session_id, first_seen_at, last_seen_at,
		request_count, error_count, tokens_input, tokens_output, tokens_cache_read,
		tokens_cache_creation, tokens_reasoning, cost, last_provider, last_model, last_connection_id
		FROM agent_sessions` + where +
		` ORDER BY ` + sortCol + ` ` + order + `, id DESC LIMIT ` + strconv.Itoa(limit) +
		` OFFSET ` + strconv.Itoa(offset)
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("query agent sessions: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]AgentSessionRow, 0, limit)
	for rows.Next() {
		var row AgentSessionRow
		if err := rows.Scan(&row.ID, &row.ClientKey, &row.ClientSessionID, &row.FirstSeenAt,
			&row.LastSeenAt, &row.RequestCount, &row.ErrorCount, &row.TokensInput,
			&row.TokensOutput, &row.TokensCacheRead, &row.TokensCacheCre,
			&row.TokensReasoning, &row.Cost, &row.LastProvider, &row.LastModel, &row.LastConnID,
		); err != nil {
			return nil, 0, fmt.Errorf("scan agent session: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate agent sessions: %w", err)
	}
	return out, total, nil
}
