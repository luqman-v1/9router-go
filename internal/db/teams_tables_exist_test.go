package db

import (
	"path/filepath"
	"testing"
)

// TestTeamTablesExistAfterCoreSchema pins the schema half of the teams port
// (issue #2676): EnsureCoreSchema creates both teams tables, on the engine
// the handle names. It names only pre-existing symbols, so on a tree without
// the feature it fails as a behavioural red — "teams table missing" — rather
// than as a compile error masking the missing behaviour.
func TestTeamTablesExistAfterCoreSchema(t *testing.T) {
	database, err := OpenDatabase(filepath.Join(t.TempDir(), "teams-schema.sqlite"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer database.Close()
	if err := EnsureCoreSchema(database); err != nil {
		t.Fatalf("ensure core schema: %v", err)
	}
	for _, table := range []string{"teams", "api_key_billing_team_history"} {
		exists, err := tableExistsOnDB(database, table)
		if err != nil {
			t.Fatalf("probe %s: %v", table, err)
		}
		if !exists {
			t.Errorf("%s table missing after EnsureCoreSchema", table)
		}
	}
}
