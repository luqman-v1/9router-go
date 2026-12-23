package db

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"9router/proxy/internal/log"
)

// SealResult reports what a migration pass did.
type SealResult struct {
	// Sealed is the number of connections whose credentials moved into the
	// sealed columns.
	Sealed int
	// Skipped names connections that were left alone, with the reason. A row
	// appears here when its payload is not a JSON object, when it holds no
	// whitelisted credential, or when sealing it failed.
	Skipped []string
}

func (r *Repo) MigratePlaintextCredentials(ctx context.Context, dbPath string) (SealResult, error) {
	var result SealResult
	if !r.sealingEnabled() {
		return result, nil
	}

	candidates, err := r.ListConnectionsNeedingSeal(ctx)
	if err != nil {
		return result, err
	}
	if len(candidates) == 0 {
		return result, nil
	}

	// Backup before the first write. The snapshot is the only way back if the
	// master key turns out to be wrong for these rows.
	if target := preMigrationBackupPath(dbPath); target != "" {
		if err := r.backupDatabase(ctx, target); err != nil {
			return result, err
		}
		log.Info("vault", "pre-migration backup written", "path", target)
	}

	for _, c := range candidates {
		sealed, sErr := r.sealOnWrite(ctx, c.ID, c.Data)
		if sErr != nil {
			// One bad row must not stop the pass: the remaining connections
			// still need sealing, and this one keeps working plaintext.
			result.Skipped = append(result.Skipped, fmt.Sprintf("%s: %v", c.ID, sErr))
			log.Warn("vault", "connection not sealed, left plaintext", "conn", c.ID, "error", sErr)
			continue
		}
		if sealed == c.Data {
			// Nothing was extracted, so this row is not actually a candidate;
			// listing it would overstate what the migration did.
			continue
		}
		// sealOnWrite returns the redacted payload; the row itself still holds
		// the credential until it is rewritten here.
		if _, wErr := r.db.ExecContext(ctx, `UPDATE providerConnections SET data = ? WHERE id = ?`, sealed, c.ID); wErr != nil {
			result.Skipped = append(result.Skipped, fmt.Sprintf("%s: %v", c.ID, wErr))
			log.Warn("vault", "sealed credentials not redacted in place", "conn", c.ID, "error", wErr)
			continue
		}
		result.Sealed++
	}

	log.Info("vault", "plaintext credential migration", "sealed", result.Sealed, "skipped", len(result.Skipped))
	return result, nil
}

func (r *Repo) backupDatabase(ctx context.Context, target string) error {
	if _, err := r.db.ExecContext(ctx, `VACUUM INTO ?`, target); err != nil {
		return fmt.Errorf("vault backup into %s: %w", target, err)
	}
	return nil
}

func preMigrationBackupPath(dbPath string) string {
	if dbPath == "" {
		return ""
	}
	return fmt.Sprintf("%s/pre-vault-%s.sqlite", filepath.Dir(dbPath), time.Now().UTC().Format("20060102-150405"))
}
