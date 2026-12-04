package db

import (
	"testing"
)

// TestWriteUsageBundleLandsBothRowsTogether pins the point of the bundle: the
// history row and the detail row land in one transaction, so a request appears
// in both tables or neither.
func TestWriteUsageBundleLandsBothRowsTogether(t *testing.T) {
	repo := newUsageBundleRepo(t)

	err := repo.WriteUsageBundle(UsageBundleWrite{
		Provider: "openai-compatible-chat-bench", Model: "gpt-probe",
		ConnectionID: "conn-1", APIKey: "sk-****abcd", Endpoint: "/v1/chat/completions",
		PromptTokens: 12000, CompletionTkns: 3500, Cost: 0.021, Status: "success",
		TotalTokens: 15500, Meta: `{"provider":"x"}`, TokensJSON: `{"prompt_tokens":12000}`,
		ClientKey: "sk-****wxyz",
		DetailID:  "req-1", DetailData: `{"model":"gpt-probe"}`,
	})
	if err != nil {
		t.Fatalf("bundle: %v", err)
	}

	var historyCount, detailCount int
	if err := repo.db.QueryRow(`SELECT COUNT(*) FROM usageHistory WHERE model = 'gpt-probe'`).Scan(&historyCount); err != nil {
		t.Fatal(err)
	}
	if err := repo.db.QueryRow(`SELECT COUNT(*) FROM requestDetails WHERE id = 'req-1'`).Scan(&detailCount); err != nil {
		t.Fatal(err)
	}
	if historyCount != 1 || detailCount != 1 {
		t.Fatalf("rows landed separately: history=%d detail=%d, want 1 and 1", historyCount, detailCount)
	}

	// The clientKey attribution column is written from the bundle's field, the
	// way InsertUsageHistory's variadic clientKey argument resolved it.
	var clientKey string
	if err := repo.db.QueryRow(`SELECT clientKey FROM usageHistory WHERE model = 'gpt-probe'`).Scan(&clientKey); err != nil {
		t.Fatal(err)
	}
	if clientKey != "sk-****wxyz" {
		t.Errorf("clientKey = %q, want the bundle's ClientKey", clientKey)
	}
}

// TestWriteUsageBundleWithoutADetailWritesOnlyHistory covers the logs-off
// deployment: no DetailID, one row, nothing extra paid.
func TestWriteUsageBundleWithoutADetailWritesOnlyHistory(t *testing.T) {
	repo := newUsageBundleRepo(t)
	if err := repo.WriteUsageBundle(UsageBundleWrite{
		Provider: "p", Model: "m-no-detail", Status: "success",
	}); err != nil {
		t.Fatalf("bundle: %v", err)
	}
	var detailCount int
	if err := repo.db.QueryRow(`SELECT COUNT(*) FROM requestDetails WHERE model = 'm-no-detail'`).Scan(&detailCount); err != nil {
		t.Fatal(err)
	}
	if detailCount != 0 {
		t.Fatalf("a bundle with no DetailID wrote a detail row: %d", detailCount)
	}
	var historyCount int
	if err := repo.db.QueryRow(`SELECT COUNT(*) FROM usageHistory WHERE model = 'm-no-detail'`).Scan(&historyCount); err != nil {
		t.Fatal(err)
	}
	if historyCount != 1 {
		t.Fatalf("history rows = %d, want 1", historyCount)
	}
}

// TestWriteUsageBundleRollsBackOnFailure is the atomicity half: a detail row
// that cannot be written must not leave the history row behind.
func TestWriteUsageBundleRollsBackOnFailure(t *testing.T) {
	repo := newUsageBundleRepo(t)

	// Force the detail insert to fail for real: swap the table for a view over
	// nothing, which rejects every insert the bundle makes.
	if _, err := repo.db.Exec(`DROP TABLE requestDetails`); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.db.Exec(`CREATE VIEW requestDetails AS SELECT NULL AS id, NULL AS timestamp, NULL AS provider, NULL AS model, NULL AS connectionId, NULL AS status, NULL AS data WHERE 0`); err != nil {
		t.Fatal(err)
	}
	err := repo.WriteUsageBundle(UsageBundleWrite{
		Provider: "p", Model: "m-rollback", Status: "success",
		DetailID: "req-rollback", DetailData: `{}`,
	})
	if err == nil {
		t.Fatalf("a bundle whose detail insert failed reported success")
	}

	// Whatever the failure shape, the history row for that model must not have
	// landed alone.
	var historyCount int
	if qErr := repo.db.QueryRow(`SELECT COUNT(*) FROM usageHistory WHERE model = 'm-rollback'`).Scan(&historyCount); qErr != nil {
		t.Fatal(qErr)
	}
	if historyCount != 0 {
		t.Fatalf("history row landed without its detail: %d", historyCount)
	}
}

func newUsageBundleRepo(t *testing.T) *Repo {
	t.Helper()
	db, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)
	// The shared setup carries the tables these writes target; the bundle's own
	// queries are asserted against them below.
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS usageHistory (
			timestamp TEXT, provider TEXT, model TEXT, connectionId TEXT, apiKey TEXT,
			clientKey TEXT, endpoint TEXT, promptTokens INTEGER, completionTokens INTEGER,
			cost REAL, status TEXT, tokens TEXT, meta TEXT
		);`,
		`CREATE TABLE IF NOT EXISTS requestDetails (
			id TEXT PRIMARY KEY, timestamp TEXT, provider TEXT, model TEXT,
			connectionId TEXT, status TEXT, data TEXT
		);`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("create table: %v", err)
		}
	}
	return NewRepo(db)
}
