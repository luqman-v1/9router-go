package db

import (
	"database/sql"
	"fmt"
)

var legacyProviderIDs = map[string]string{
	"ollama-cloud": "ollama",
}

// MigrateLegacyProviderIDs rewrites providerConnections rows stuck on a
// provider id the catalog no longer recognizes. It is idempotent — rows
// already on the canonical id are untouched — and is safe to run on every
// boot. Failure is logged by the caller and does not block startup: a row
// left on the legacy id just keeps failing the way it already was.
func MigrateLegacyProviderIDs(db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("migrate legacy provider ids: nil db")
	}
	for legacy, canonical := range legacyProviderIDs {
		if _, err := db.Exec(
			`UPDATE providerConnections SET provider = ? WHERE provider = ?`,
			canonical, legacy,
		); err != nil {
			return fmt.Errorf("migrate legacy provider id %q -> %q: %w", legacy, canonical, err)
		}
	}
	return nil
}
