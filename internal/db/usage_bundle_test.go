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
		DetailID:  "req-1", DetailData: []byte(`{"model":"gpt-probe"}`),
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
		DetailID: "req-rollback", DetailData: []byte(`{}`),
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
	// The shared setup carries the tables these writes target; the bundle's
	// own queries are asserted against them below. id + sessionTag keep the
	// fixture's ledger in the real schema's shape: the row id is the by-run
	// read's correlation key and EnsureAdditiveColumns alone cannot add it.
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS usageHistory (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp TEXT, provider TEXT, model TEXT, connectionId TEXT, apiKey TEXT,
			clientKey TEXT, endpoint TEXT, promptTokens INTEGER, completionTokens INTEGER,
			cost REAL, status TEXT, tokens TEXT, meta TEXT, tags TEXT, sessionTag TEXT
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
	// The agent-session aggregate (#2710) is the bundle's third write target.
	if err := EnsureAgentSessionTables(db); err != nil {
		t.Fatalf("agent session tables: %v", err)
	}
	return NewRepo(db)
}

// TestWriteUsageBundleStoresTextNotBlob is the safety net for the zero-copy
// detail payload: the []byte reaches the statement directly, and the CAST is
// what keeps the column's storage type text. Without it the row lands as
// typeof(data)='blob' and every WHERE data = ? the dashboard runs stops
// matching — the dashboard reads this column as a string.
func TestWriteUsageBundleStoresTextNotBlob(t *testing.T) {
	repo := newUsageBundleRepo(t)
	payload := []byte(`{"model":"gpt-probe","tokens":{"prompt_tokens":12000}}`)
	if err := repo.WriteUsageBundle(UsageBundleWrite{
		Provider: "p", Model: "gpt-probe", Status: "success",
		DetailID: "req-blob", DetailData: payload,
	}); err != nil {
		t.Fatalf("bundle: %v", err)
	}

	var storageType string
	if err := repo.db.QueryRow(`SELECT typeof(data) FROM requestDetails WHERE id = 'req-blob'`).Scan(&storageType); err != nil {
		t.Fatal(err)
	}
	if storageType != "text" {
		t.Errorf("typeof(data) = %q, want text — the column's storage type changed and string comparisons will stop matching", storageType)
	}

	// The comparison the dashboard's filters run.
	var count int
	if err := repo.db.QueryRow(`SELECT COUNT(*) FROM requestDetails WHERE data = ?`, string(payload)).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("a stored detail row did not compare equal as a string: %d rows", count)
	}

	// And the bytes read back unchanged.
	var back string
	if err := repo.db.QueryRow(`SELECT data FROM requestDetails WHERE id = 'req-blob'`).Scan(&back); err != nil {
		t.Fatal(err)
	}
	if back != string(payload) {
		t.Errorf("stored payload differs:\n got %s\nwant %s", back, payload)
	}
}

// BenchmarkDetailPayloadStringCopy is the deterministic half of this change's
// evidence, because the rig cannot resolve it: its run-to-run spread is ±20MB
// against a ~7MB signal, so no end-to-end delta is claimed. What is claimed is
// this — the copy the bundle used to pay, at the two row sizes that matter.
func BenchmarkDetailPayloadStringCopy(b *testing.B) {
	for _, tc := range []struct {
		name string
		size int
	}{
		{"rig_row_3kb", 3 * 1024},
		{"production_row_20kb", 20 * 1024},
	} {
		payload := make([]byte, tc.size)
		b.Run(tc.name+"/copy_to_string", func(b *testing.B) {
			b.ReportAllocs()
			var sink string
			for b.Loop() {
				sink = string(payload)
			}
			_ = sink
		})
		b.Run(tc.name+"/pass_bytes", func(b *testing.B) {
			b.ReportAllocs()
			var sink []byte
			for b.Loop() {
				sink = payload
			}
			_ = sink
		})
	}
}
