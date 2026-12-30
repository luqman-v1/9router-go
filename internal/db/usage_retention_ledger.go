package db

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"fmt"
	"log"
	"slices"
	"time"

	"9router/proxy/internal/handlerutil"
)

// LedgerPruneResult reports what one ledger prune removed.
type LedgerPruneResult struct {
	// Rows is how many usageHistory rows were deleted.
	Rows int `json:"rows"`
	// CarriedTokens is how many prompt+completion tokens were moved into the
	// carryover so per-key budgets stayed exact.
	CarriedTokens int `json:"carriedTokens"`
	// Cutoff is the exclusive upper bound the prune used, as stored
	// (RFC3339, UTC, second precision).
	Cutoff string `json:"cutoff"`
}

type ledgerRow struct {
	rowid      int64
	clientKey  string
	apiKey     string
	provider   string
	tokens     int64
	costMicros int64
}

type ledgerWatchedKey struct {
	id   string
	mark int64
}

type ledgerWatchIndex struct {
	keys      []ledgerWatchedKey
	byMask    map[string][]int
	byRaw     map[string][]int
	providers map[string]int64
}

func (r *Repo) PruneUsageHistory(ctx context.Context, retention time.Duration) (LedgerPruneResult, error) {
	var result LedgerPruneResult
	if r == nil || r.db == nil {
		return result, fmt.Errorf("prune usageHistory: nil repo")
	}
	if ctx == nil {
		return result, fmt.Errorf("prune usageHistory: nil context")
	}
	if retention <= 0 {
		return result, fmt.Errorf("prune usageHistory: retention must be positive, got %v", retention)
	}

	cutoff := ledgerCutoff(retention)
	result.Cutoff = cutoff

	// Roll usage up into daily summaries before the deletion pass deletes raw rows.
	// This ensures historical analytics are preserved even when raw usageHistory rows are purged.
	if _, err := r.RollupUsageHistoryBeforeDate(ctx, cutoff); err != nil {
		return result, fmt.Errorf("rollup usageHistory before prune: %w", err)
	}

	watched, err := r.ledgerWatchedKeys(ctx)
	if err != nil {
		return result, err
	}

	cursor := int64(0)
	for {
		if err := ctx.Err(); err != nil {
			return result, fmt.Errorf("prune usageHistory by age: %w", err)
		}
		chunk, err := r.readLedgerChunk(ctx, cursor, cutoff)
		if err != nil {
			return result, err
		}
		if len(chunk) == 0 {
			break
		}
		carried, err := r.deleteLedgerChunk(ctx, chunk, watched)
		if err != nil {
			return result, err
		}
		cursor = chunk[len(chunk)-1].rowid
		result.Rows += len(chunk)
		result.CarriedTokens += int(carried.total())
	}

	if result.Rows > 0 {
		// The deleted rows left the planner's statistics describing a table that
		// is no longer there, and the statements that read the ledger are the
		// ones the dashboard polls. Fail-open: the rows are already gone, so a
		// statistics refresh that cannot run costs query plans, not correctness.
		if engineOf(r.db) == EngineSQLite {
			if _, err := r.db.ExecContext(ctx, `PRAGMA optimize`); err != nil && ctx.Err() == nil {
				log.Printf("[RETENTION] ledger PRAGMA optimize failed: %v", err)
			}
		}
	}
	return result, nil
}

func (r *Repo) CountExpiredUsageHistory(ctx context.Context, retention time.Duration) (int, string, error) {
	if r == nil || r.db == nil {
		return 0, "", fmt.Errorf("count expired usageHistory: nil repo")
	}
	if retention <= 0 {
		return 0, "", fmt.Errorf("count expired usageHistory: retention must be positive, got %v", retention)
	}
	cutoff := ledgerCutoff(retention)
	var rows int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM usageHistory WHERE timestamp < ?`, cutoff,
	).Scan(&rows); err != nil {
		return 0, cutoff, fmt.Errorf("count expired usageHistory: %w", err)
	}
	return rows, cutoff, nil
}

func ledgerCutoff(retention time.Duration) string {
	return time.Now().UTC().Add(-retention).Truncate(time.Second).Format(time.RFC3339)
}

func (r *Repo) ledgerWatchedKeys(ctx context.Context) (*ledgerWatchIndex, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, COALESCE(key, ''), COALESCE(`+quotaResetColumn+`, 0) FROM apiKeys`)
	if err != nil {
		return nil, fmt.Errorf("read api keys for carryover: %w", err)
	}
	defer func() { _ = rows.Close() }()

	index := &ledgerWatchIndex{byMask: map[string][]int{}, byRaw: map[string][]int{}}
	for rows.Next() {
		var id, rawKey string
		var mark int64
		if err := rows.Scan(&id, &rawKey, &mark); err != nil {
			return nil, fmt.Errorf("scan api key for carryover: %w", err)
		}
		if id == "" || rawKey == "" {
			// A key with no secret can never match a ledger row, and the
			// limiter short-circuits it before reading any spend, so there is
			// nothing a carryover for it could hold.
			continue
		}
		index.add(id, rawKey, mark)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate api keys for carryover: %w", err)
	}

	// Carryover rows orphaned by a key deletion are unreachable by the reader
	// (which joins apiKeys) and would otherwise sit in the table forever.
	if _, err := r.db.ExecContext(ctx,
		`DELETE FROM usageLedgerCarryover WHERE keyId NOT IN (SELECT id FROM apiKeys)`,
	); err != nil {
		return nil, fmt.Errorf("drop orphaned usage carryover: %w", err)
	}
	if err := r.loadProviderMarks(ctx, index); err != nil {
		return nil, err
	}
	return index, nil
}

func (r *Repo) loadProviderMarks(ctx context.Context, index *ledgerWatchIndex) error {
	exists, err := tableExistsOnDB(r.db, "providerNodes")
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, COALESCE(`+providerQuotaResetColumn+`, 0) FROM providerNodes`)
	if err != nil {
		return fmt.Errorf("read provider nodes for carryover: %w", err)
	}
	defer func() { _ = rows.Close() }()

	marks := map[string]int64{}
	for rows.Next() {
		var id string
		var mark int64
		if err := rows.Scan(&id, &mark); err != nil {
			return fmt.Errorf("scan provider node for carryover: %w", err)
		}
		if id == "" {
			continue
		}
		marks[id] = mark
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate provider nodes for carryover: %w", err)
	}
	index.providers = marks

	// The same orphan rule as the key dimension: the reader resolves provider
	// carryover by node id, so a row whose node is gone can never be read again.
	if _, err := r.db.ExecContext(ctx,
		`DELETE FROM providerLedgerCarryover WHERE providerId NOT IN (SELECT id FROM providerNodes)`,
	); err != nil {
		return fmt.Errorf("drop orphaned provider carryover: %w", err)
	}
	return nil
}

func (w *ledgerWatchIndex) add(id, rawKey string, mark int64) {
	i := len(w.keys)
	w.keys = append(w.keys, ledgerWatchedKey{id: id, mark: mark})
	mask := handlerutil.MaskAPIKey(rawKey)
	w.byMask[mask] = append(w.byMask[mask], i)
	w.byRaw[rawKey] = append(w.byRaw[rawKey], i)
}

func (w *ledgerWatchIndex) refreshMarks(ctx context.Context, tx *sql.Tx) error {
	if err := w.refreshKeyMarks(ctx, tx); err != nil {
		return err
	}
	return w.refreshProviderMarks(ctx, tx)
}

func (w *ledgerWatchIndex) refreshKeyMarks(ctx context.Context, tx *sql.Tx) error {
	if len(w.keys) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, COALESCE(`+quotaResetColumn+`, 0) FROM apiKeys`)
	if err != nil {
		return fmt.Errorf("refresh reset marks for carryover: %w", err)
	}
	defer func() { _ = rows.Close() }()

	marks := make(map[string]int64, len(w.keys))
	for rows.Next() {
		var id string
		var mark int64
		if err := rows.Scan(&id, &mark); err != nil {
			return fmt.Errorf("scan reset mark for carryover: %w", err)
		}
		marks[id] = mark
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate reset marks for carryover: %w", err)
	}
	for i := range w.keys {
		if mark, ok := marks[w.keys[i].id]; ok {
			w.keys[i].mark = mark
		}
	}
	return nil
}

func (w *ledgerWatchIndex) refreshProviderMarks(ctx context.Context, tx *sql.Tx) error {
	if w.providers == nil {
		return nil
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT id, COALESCE(`+providerQuotaResetColumn+`, 0) FROM providerNodes`)
	if err != nil {
		return fmt.Errorf("refresh provider reset marks for carryover: %w", err)
	}
	defer func() { _ = rows.Close() }()

	marks := make(map[string]int64, len(w.providers))
	for rows.Next() {
		var id string
		var mark int64
		if err := rows.Scan(&id, &mark); err != nil {
			return fmt.Errorf("scan provider reset mark for carryover: %w", err)
		}
		marks[id] = mark
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate provider reset marks for carryover: %w", err)
	}
	for id := range w.providers {
		if mark, ok := marks[id]; ok {
			w.providers[id] = mark
		}
	}
	return nil
}

type ledgerCarry struct {
	keys      map[string]ledgerCarryAmount
	providers map[string]ledgerCarryAmount
}

type ledgerCarryAmount struct {
	tokens     int64
	costMicros int64
}

func (c ledgerCarry) total() int64 {
	var sum int64
	for _, amount := range c.keys {
		sum += amount.tokens
	}
	for _, amount := range c.providers {
		sum += amount.tokens
	}
	return sum
}

// fold sums, per key and per provider, what this chunk contributed to those
// budgets.
//
// The three key lookups are exactly the three terms tokenUsageSince sums: the
// row's clientKey against the key's masked form, and the row's apiKey against
// both the raw and the masked form (rows the upstream Next.js dashboard wrote
// put the client key in apiKey; this build puts the upstream credential there).
// Keeping the two in step is what makes the reader's answer identical across a
// prune.
//
// A row is counted once per key even when it matches through more than one term,
// and only when it sits after that key's reset mark: rows at or before the mark
// were already excluded from the budget before they were deleted, so carrying
// them would inflate a key that had been deliberately reset. The provider
// dimension carries the same guard against the node's own mark, and needs no
// dedupe because a row names at most one node.
//
// The two dimensions are folded in separate passes rather than interleaved: the
// chunk is bounded by retentionChunkSize, and one loop per budget reads better
// than one loop serving two unrelated match rules.
func (w *ledgerWatchIndex) fold(chunk []ledgerRow) ledgerCarry {
	var carried ledgerCarry
	carried.keys = w.foldKeys(chunk)
	carried.providers = w.foldProviders(chunk)
	return carried
}

func (w *ledgerWatchIndex) foldKeys(chunk []ledgerRow) map[string]ledgerCarryAmount {
	if len(w.keys) == 0 {
		return nil
	}
	carried := make(map[string]ledgerCarryAmount)
	var candidates []int
	for _, row := range chunk {
		if row.tokens == 0 && row.costMicros == 0 {
			continue
		}
		candidates = append(candidates[:0], w.byMask[row.clientKey]...)
		candidates = append(candidates, w.byRaw[row.apiKey]...)
		candidates = append(candidates, w.byMask[row.apiKey]...)
		for i := range candidates {
			if slices.Contains(candidates[:i], candidates[i]) {
				continue
			}
			key := &w.keys[candidates[i]]
			if row.rowid <= key.mark {
				continue
			}
			carried[key.id] = ledgerCarryAmount{
				tokens:     carried[key.id].tokens + row.tokens,
				costMicros: carried[key.id].costMicros + row.costMicros,
			}
		}
	}
	if len(carried) == 0 {
		return nil
	}
	return carried
}

func (w *ledgerWatchIndex) foldProviders(chunk []ledgerRow) map[string]ledgerCarryAmount {
	if len(w.providers) == 0 {
		return nil
	}
	carried := make(map[string]ledgerCarryAmount)
	for _, row := range chunk {
		if (row.tokens == 0 && row.costMicros == 0) || row.provider == "" {
			continue
		}
		mark, watched := w.providers[row.provider]
		if !watched || row.rowid <= mark {
			continue
		}
		carried[row.provider] = ledgerCarryAmount{
			tokens:     carried[row.provider].tokens + row.tokens,
			costMicros: carried[row.provider].costMicros + row.costMicros,
		}
	}
	if len(carried) == 0 {
		return nil
	}
	return carried
}

func (r *Repo) readLedgerChunk(ctx context.Context, cursor int64, cutoff string) ([]ledgerRow, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, COALESCE(clientKey, ''), COALESCE(apiKey, ''), COALESCE(provider, ''),
		       CAST(COALESCE(promptTokens, 0) AS INTEGER) + CAST(COALESCE(completionTokens, 0) AS INTEGER),
		       CAST(ROUND(COALESCE(cost, 0.0) * 1000000) AS INTEGER)
		  FROM usageHistory
		 WHERE id > ? AND timestamp < ?
		 ORDER BY id
		 LIMIT ?`, cursor, cutoff, retentionChunkSize)
	if err != nil {
		return nil, fmt.Errorf("read usageHistory chunk: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var chunk []ledgerRow
	for rows.Next() {
		var row ledgerRow
		if err := rows.Scan(&row.rowid, &row.clientKey, &row.apiKey, &row.provider, &row.tokens, &row.costMicros); err != nil {
			return nil, fmt.Errorf("scan usageHistory chunk: %w", err)
		}
		chunk = append(chunk, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate usageHistory chunk: %w", err)
	}
	return chunk, nil
}

func (r *Repo) deleteLedgerChunkStmt() string {
	if engineOf(r.db) == EnginePostgres {
		return `DELETE FROM usageHistory WHERE id IN (SELECT CAST(value AS BIGINT) FROM jsonb_array_elements_text(?::jsonb))`
	}
	return `DELETE FROM usageHistory WHERE id IN (SELECT CAST(value AS INTEGER) FROM json_each(?))`
}

func (r *Repo) deleteLedgerChunk(ctx context.Context, chunk []ledgerRow, watched *ledgerWatchIndex) (ledgerCarry, error) {
	rowids := make([]int64, 0, len(chunk))
	for _, row := range chunk {
		rowids = append(rowids, row.rowid)
	}
	encoded, err := json.Marshal(rowids)
	if err != nil {
		return ledgerCarry{}, fmt.Errorf("encode usageHistory chunk rowids: %w", err)
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return ledgerCarry{}, fmt.Errorf("prune usageHistory: begin: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after a successful Commit

	if err := watched.refreshMarks(ctx, tx); err != nil {
		return ledgerCarry{}, err
	}
	carried := watched.fold(chunk)

	now := time.Now().UTC().Format(time.RFC3339)
	for _, keyID := range sortedKeyIDs(carried.keys) {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO usageLedgerCarryover (keyId, tokens, costMicros, updatedAt) VALUES (?, ?, ?, ?)
			ON CONFLICT(keyId) DO UPDATE SET tokens = usageLedgerCarryover.tokens + excluded.tokens, costMicros = usageLedgerCarryover.costMicros + excluded.costMicros, updatedAt = excluded.updatedAt`,
			keyID, carried.keys[keyID].tokens, carried.keys[keyID].costMicros, now,
		); err != nil {
			return ledgerCarry{}, fmt.Errorf("carry usage tokens for key %s: %w", keyID, err)
		}
	}
	for _, nodeID := range sortedKeyIDs(carried.providers) {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO providerLedgerCarryover (providerId, tokens, costMicros, updatedAt) VALUES (?, ?, ?, ?)
			ON CONFLICT(providerId) DO UPDATE SET tokens = providerLedgerCarryover.tokens + excluded.tokens, costMicros = providerLedgerCarryover.costMicros + excluded.costMicros, updatedAt = excluded.updatedAt`,
			nodeID, carried.providers[nodeID].tokens, carried.providers[nodeID].costMicros, now,
		); err != nil {
			return ledgerCarry{}, fmt.Errorf("carry usage tokens for provider %s: %w", nodeID, err)
		}
	}

	if _, err := tx.ExecContext(ctx, r.deleteLedgerChunkStmt(), string(encoded)); err != nil {
		return ledgerCarry{}, fmt.Errorf("delete usageHistory chunk: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return ledgerCarry{}, fmt.Errorf("prune usageHistory: commit: %w", err)
	}
	return carried, nil
}

func sortedKeyIDs(carried map[string]ledgerCarryAmount) []string {
	ids := make([]string, 0, len(carried))
	for id := range carried {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}
