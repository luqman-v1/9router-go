package db

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/audit"
)

// AuditTenant is the single tenant the audit log uses: 9router-go is a
// single-tenant gateway, and the column exists so the row shape (and the hash
// chain over it) matches the upstream contract a SIEM importer knows.
const AuditTenant = "default"

// AuditRepo is the storage half of the audit trail. It wraps *Repo (which
// owns the handle) and satisfies the audit package's store interfaces, so the
// recorder and Verify depend on the small interfaces rather than the whole
// repository.
type AuditRepo struct {
	db *sql.DB
}

func (r *Repo) Audit() *AuditRepo { return &AuditRepo{db: r.db} }

const auditColumns = `id, tenant_id, actor, actor_type, action, target, resource_type,
	outcome, severity, client_ip, user_agent, http_method, http_route, status_code,
	request_id, trace_id, span_id, detail, chain_id, chain_seq, prev_hash, hash, created_at`

func auditArgs(e audit.Entry) []any {
	return []any{
		e.ID, e.TenantID, e.Actor, e.ActorType, e.Action, e.Target, e.ResourceType,
		e.Outcome, e.Severity, e.ClientIP, e.UserAgent, e.HTTPMethod, e.HTTPRoute,
		e.StatusCode, e.RequestID, e.TraceID, e.SpanID, e.Detail, e.ChainID,
		e.ChainSeq, e.PrevHash, e.Hash, e.CreatedAt.UnixMicro(),
	}
}

const auditInsert = `INSERT INTO audit_log (` +
	`id, tenant_id, actor, actor_type, action, target, resource_type, outcome,
	 severity, client_ip, user_agent, http_method, http_route, status_code,
	 request_id, trace_id, span_id, detail, chain_id, chain_seq, prev_hash, hash,
	 created_at)
	 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`

func scanAuditRow(row interface{ Scan(...any) error }, e *audit.Entry) error {
	var createdAtMicro int64
	err := row.Scan(
		&e.ID, &e.TenantID, &e.Actor, &e.ActorType, &e.Action, &e.Target,
		&e.ResourceType, &e.Outcome, &e.Severity, &e.ClientIP, &e.UserAgent,
		&e.HTTPMethod, &e.HTTPRoute, &e.StatusCode, &e.RequestID, &e.TraceID,
		&e.SpanID, &e.Detail, &e.ChainID, &e.ChainSeq, &e.PrevHash, &e.Hash,
		&createdAtMicro,
	)
	if err != nil {
		return err
	}
	e.CreatedAt = time.UnixMicro(createdAtMicro).UTC()
	return nil
}

func (r *AuditRepo) BatchInsert(ctx context.Context, entries []audit.Entry) error {
	if len(entries) == 0 {
		return nil
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("audit: begin batch insert: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.PrepareContext(ctx, auditInsert)
	if err != nil {
		return fmt.Errorf("audit: prepare batch insert: %w", err)
	}
	defer func() { _ = stmt.Close() }()
	for _, e := range entries {
		if _, err := stmt.ExecContext(ctx, auditArgs(e)...); err != nil {
			return fmt.Errorf("audit: batch insert: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("audit: commit batch insert: %w", err)
	}
	return nil
}

// AuditFilter narrows audit queries. Empty fields are ignored.
type AuditFilter struct {
	// Action matches exactly, or as a prefix when it ends in ".*".
	Action       string
	Actor        string
	Outcome      string
	ResourceType string
	Target       string
	// Query is a substring over action, target, actor, route and client IP.
	Query string
	Since time.Time
	Until time.Time
	// BeforeTime/BeforeID continue a newest-first page after the last row of
	// the previous page.
	BeforeTime time.Time
	BeforeID   string
	Limit      int
}

func escapeLike(s string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return replacer.Replace(s)
}

func (r *AuditRepo) likeOperator() string {
	if engineOf(r.db) == EnginePostgres {
		return "ILIKE"
	}
	return "LIKE"
}

func (r *AuditRepo) List(ctx context.Context, f AuditFilter) ([]audit.Entry, error) {
	likeOp := r.likeOperator()
	clauses := []string{"tenant_id = ?"}
	args := []any{AuditTenant}
	if f.Action != "" {
		if prefix, ok := strings.CutSuffix(f.Action, ".*"); ok {
			clauses = append(clauses, `action `+likeOp+` ? ESCAPE '\'`)
			args = append(args, escapeLike(prefix)+".%")
		} else {
			clauses = append(clauses, "action = ?")
			args = append(args, f.Action)
		}
	}
	for _, c := range []struct{ col, val string }{
		{"actor", f.Actor}, {"outcome", f.Outcome}, {"resource_type", f.ResourceType}, {"target", f.Target},
	} {
		if c.val != "" {
			clauses = append(clauses, c.col+" = ?")
			args = append(args, c.val)
		}
	}
	if f.Query != "" {
		like := "%" + escapeLike(f.Query) + "%"
		clauses = append(clauses, `(action `+likeOp+` ? ESCAPE '\' OR target `+likeOp+` ? ESCAPE '\' OR actor `+likeOp+` ? ESCAPE '\'
			OR http_route `+likeOp+` ? ESCAPE '\' OR client_ip `+likeOp+` ? ESCAPE '\')`)
		args = append(args, like, like, like, like, like)
	}
	if !f.Since.IsZero() {
		clauses = append(clauses, "created_at >= ?")
		args = append(args, f.Since.UnixMicro())
	}
	if !f.Until.IsZero() {
		clauses = append(clauses, "created_at < ?")
		args = append(args, f.Until.UnixMicro())
	}
	if !f.BeforeTime.IsZero() {
		ts := f.BeforeTime.UnixMicro()
		clauses = append(clauses, "(created_at < ? OR (created_at = ? AND id < ?))")
		args = append(args, ts, ts, f.BeforeID)
	}
	limit := f.Limit
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	q := `SELECT ` + auditColumns + ` FROM audit_log WHERE ` + strings.Join(clauses, " AND ") +
		` ORDER BY created_at DESC, id DESC LIMIT ` + strconv.Itoa(limit)
	return r.query(ctx, q, args...)
}

func (r *AuditRepo) Chain(ctx context.Context, chainID string, afterSeq int64, limit int) ([]audit.Entry, error) {
	if limit <= 0 {
		limit = 1000
	}
	q := `SELECT ` + auditColumns + ` FROM audit_log WHERE chain_id = ? AND chain_seq > ?
		ORDER BY chain_seq LIMIT ` + strconv.Itoa(limit)
	return r.query(ctx, q, chainID, afterSeq)
}

func (r *AuditRepo) ChainIDs(ctx context.Context) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT DISTINCT chain_id FROM audit_log WHERE chain_id <> ''`)
	if err != nil {
		return nil, fmt.Errorf("audit: list chains: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("audit: list chains: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (r *AuditRepo) DeleteOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	if ctx == nil {
		return 0, fmt.Errorf("audit: delete old: nil context")
	}
	removed := int64(0)
	for {
		if err := ctx.Err(); err != nil {
			return removed, fmt.Errorf("audit: delete old: %w", err)
		}
		res, err := r.db.ExecContext(ctx, `DELETE FROM audit_log WHERE id IN (
			SELECT id FROM audit_log WHERE created_at < ? LIMIT ?
		)`, cutoff.UnixMicro(), retentionChunkSize)
		if err != nil {
			return removed, fmt.Errorf("audit: delete old: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return removed, fmt.Errorf("audit: read deleted count: %w", err)
		}
		removed += affected
		if affected < int64(retentionChunkSize) {
			return removed, nil
		}
	}
}

func (r *AuditRepo) query(ctx context.Context, q string, args ...any) ([]audit.Entry, error) {
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("audit: list: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []audit.Entry
	for rows.Next() {
		var e audit.Entry
		if err := scanAuditRow(rows, &e); err != nil {
			return nil, fmt.Errorf("audit: list: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
