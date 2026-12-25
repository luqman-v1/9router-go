package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

func (r *Repo) ResetProviderQuota(ctx context.Context, nodeID string) (int, error) {
	if r == nil || r.db == nil {
		return 0, fmt.Errorf("reset provider quota: nil repo")
	}
	if nodeID == "" {
		return 0, fmt.Errorf("reset provider quota: empty node id")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("reset provider quota %s: begin: %w", nodeID, err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after a successful Commit

	var watermark int64
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(id), 0) FROM usageHistory`).Scan(&watermark); err != nil {
		return 0, fmt.Errorf("reset provider quota %s: read history mark: %w", nodeID, err)
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE providerNodes SET `+providerQuotaResetColumn+` = ? WHERE id = ?`, watermark, nodeID)
	if err != nil {
		return 0, fmt.Errorf("reset provider quota %s: %w", nodeID, err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return 0, ErrNoSuchProviderNode
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM providerLedgerCarryover WHERE providerId = ?`, nodeID); err != nil {
		return 0, fmt.Errorf("reset provider quota %s: clear carried usage: %w", nodeID, err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("reset provider quota %s: commit: %w", nodeID, err)
	}
	return int(watermark), nil
}

func (r *Repo) ProviderQuotaResetID(ctx context.Context, nodeID string) (int, error) {
	if r == nil || r.db == nil || nodeID == "" {
		return 0, nil
	}
	var mark sql.NullInt64
	err := r.db.QueryRowContext(ctx,
		`SELECT `+providerQuotaResetColumn+` FROM providerNodes WHERE id = ? LIMIT 1`, nodeID,
	).Scan(&mark)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, nil
	}
	if mark.Valid && mark.Int64 > 0 {
		return int(mark.Int64), nil
	}
	return 0, nil
}

var nodeSpendCacheTTL = 5 * time.Second

const maxNodeSpendEntries = 1024

type nodeSpendEntry struct {
	mark      int
	carryover int
	uptoID    int64
	total     int64
	builtAt   time.Time
}

func (r *Repo) providerNodeBase(ctx context.Context, nodeID string) (mark, carryover int, err error) {
	mark, err = r.ProviderQuotaResetID(ctx, nodeID)
	if err != nil {
		return 0, 0, err
	}
	err = r.db.QueryRowContext(ctx,
		`SELECT COALESCE(tokens, 0) FROM providerLedgerCarryover WHERE providerId = ?`,
		nodeID,
	).Scan(&carryover)
	if errors.Is(err, sql.ErrNoRows) {
		return mark, 0, nil
	}
	if err != nil {
		return 0, 0, fmt.Errorf("read node spend base %s: %w", nodeID, err)
	}
	return mark, carryover, nil
}

func (r *Repo) sumNodeSpendRange(ctx context.Context, nodeID string, fromID int64) (total, uptoID int64, err error) {
	err = r.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(COALESCE(promptTokens, 0) + COALESCE(completionTokens, 0)), 0),
		        COALESCE(MAX(id), 0)
		   FROM usageHistory WHERE provider = ? AND id > ?`,
		nodeID, fromID,
	).Scan(&total, &uptoID)
	if err != nil {
		return 0, 0, fmt.Errorf("sum node spend %s: %w", nodeID, err)
	}
	if uptoID < fromID {
		uptoID = fromID
	}
	return total, uptoID, nil
}

func (r *Repo) ProviderTokenUsage(ctx context.Context, nodeID string) (int, error) {
	if r == nil || r.db == nil || nodeID == "" {
		return 0, nil
	}
	mark, carryover, err := r.providerNodeBase(ctx, nodeID)
	if err != nil {
		return 0, err
	}

	r.nodeSpendMu.Lock()
	defer r.nodeSpendMu.Unlock()

	if entry, ok := r.nodeSpend[nodeID]; ok &&
		entry.mark == mark && entry.carryover == carryover &&
		time.Since(entry.builtAt) <= nodeSpendCacheTTL {
		total, uptoID, err := r.sumNodeSpendRange(ctx, nodeID, entry.uptoID)
		if err == nil {
			entry.total += total
			entry.uptoID = uptoID
			r.nodeSpend[nodeID] = entry
			return int(entry.total) + entry.carryover, nil
		}
		// A failing delta read falls through to a full re-derivation rather
		// than reusing a base whose watermark cannot be advanced: the
		// fail-open rule below would then freeze the node at the last good
		// spend for the whole TTL.
	}
	total, uptoID, err := r.sumNodeSpendRange(ctx, nodeID, int64(mark))
	if err != nil {
		return 0, err
	}
	if len(r.nodeSpend) >= maxNodeSpendEntries {
		r.nodeSpend = nil
	}
	if r.nodeSpend == nil {
		r.nodeSpend = make(map[string]nodeSpendEntry)
	}
	r.nodeSpend[nodeID] = nodeSpendEntry{
		mark:      mark,
		carryover: carryover,
		uptoID:    uptoID,
		total:     total,
		builtAt:   time.Now(),
	}
	return int(total) + carryover, nil
}

func (r *Repo) ProviderTokenUsageByNode(ctx context.Context) (map[string]int, error) {
	usage := map[string]int{}
	if r == nil || r.db == nil {
		return usage, nil
	}
	rows, err := r.db.QueryContext(ctx, providerTokenUsageByNodeQuery)
	if err != nil {
		return nil, fmt.Errorf("get provider token usage by node: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var nodeID string
		var used int64
		if err := rows.Scan(&nodeID, &used); err != nil {
			return nil, fmt.Errorf("get provider token usage by node: %w", err)
		}
		usage[nodeID] = int(used)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get provider token usage by node: %w", err)
	}
	return usage, nil
}

const providerTokenUsageByNodeQuery = `
	SELECT n.id,
	       COALESCE((SELECT SUM(COALESCE(h.promptTokens, 0) + COALESCE(h.completionTokens, 0))
	                   FROM usageHistory h
	                  WHERE h.provider = n.id AND h.id > COALESCE(n.quotaResetId, 0)), 0)
	     + COALESCE((SELECT c.tokens FROM providerLedgerCarryover c WHERE c.providerId = n.id), 0)
	  FROM providerNodes n`
