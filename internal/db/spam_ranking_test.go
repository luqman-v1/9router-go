package db

import (
	"context"
	"testing"
	"time"
)

func TestSpamRequestsCRUDAndRanking(t *testing.T) {
	dbh, cleanup := setupTestDB(t)
	defer cleanup()
	if err := EnsureCoreSchema(dbh); err != nil {
		t.Fatalf("core schema: %v", err)
	}
	repo := NewRepo(dbh)

	now := time.Now().UTC()
	rows := []SpamRequestInsert{
		// 203.0.113.10: 3 requests, 1 error, 1 × 429, two keys.
		{Ts: now.Add(-time.Hour).UnixMicro(), ClientIP: "203.0.113.10", Country: "US", MaskedKey: "sk-abc…1234", Status: "success", StatusCode: 200},
		{Ts: now.Add(-2 * time.Hour).UnixMicro(), ClientIP: "203.0.113.10", Country: "US", MaskedKey: "sk-abc…1234", Status: "error", StatusCode: 500},
		{Ts: now.Add(-3 * time.Hour).UnixMicro(), ClientIP: "203.0.113.10", Country: "US", MaskedKey: "sk-def…5678", Status: "error", StatusCode: 429},
		// 198.51.100.9: 1 clean request, older than the 24h window but inside 7d.
		{Ts: now.Add(-48 * time.Hour).UnixMicro(), ClientIP: "198.51.100.9", Country: "", MaskedKey: "", Status: "success", StatusCode: 200},
		// Outside every window: only "all" may see it.
		{Ts: now.Add(-90 * 24 * time.Hour).UnixMicro(), ClientIP: "192.0.2.77", Country: "DE", MaskedKey: "sk-xyz…9999", Status: "success", StatusCode: 200},
	}
	for _, s := range rows {
		if err := repo.InsertSpamRequest(s); err != nil {
			t.Fatalf("InsertSpamRequest(%s): %v", s.ClientIP, err)
		}
	}

	all, err := repo.GetSpamRanking(context.Background(), 0, 50)
	if err != nil {
		t.Fatalf("GetSpamRanking(all): %v", err)
	}
	if len(all.ByIP) != 3 {
		t.Fatalf("expected 3 ranked IPs, got %d (%+v)", len(all.ByIP), all.ByIP)
	}
	// Volume first: 203.0.113.10 has 3 requests, the others 1 each; the tie
	// breaks on errors, so 198.51.100.9 (0 errors) sits last.
	if all.ByIP[0].IP != "203.0.113.10" {
		t.Errorf("expected top rank 203.0.113.10, got %s", all.ByIP[0].IP)
	}
	top := all.ByIP[0]
	if top.Requests != 3 || top.Errors != 2 || top.Rate429 != 1 || top.UniqueKeys != 2 {
		t.Errorf("top bucket wrong: %+v", top)
	}
	if len(top.Keys) != 2 || top.Keys[0] != "sk-abc…1234" {
		t.Errorf("per-IP keys wrong: %+v", top.Keys)
	}
	if all.Totals.Requests != 5 || all.Totals.Errors != 2 || all.Totals.Rate429 != 1 || all.Totals.UniqueIPs != 3 {
		t.Errorf("totals wrong: %+v", all.Totals)
	}
	// Four key groups: three masked keys plus the no-key bucket the empty
	// string stands for (the handler renders it as local-no-key, Pro's
	// placeholder).
	if len(all.ByKey) != 4 {
		t.Errorf("expected 4 ranked key groups, got %d", len(all.ByKey))
	}

	// 24h window excludes the 48h row and the 90d row.
	day, err := repo.GetSpamRanking(context.Background(), SpamPeriodWindow("24h", now), 50)
	if err != nil {
		t.Fatalf("GetSpamRanking(24h): %v", err)
	}
	if len(day.ByIP) != 1 || day.ByIP[0].IP != "203.0.113.10" || day.ByIP[0].Requests != 3 {
		t.Errorf("24h window wrong: %+v", day.ByIP)
	}
	if day.Totals.Requests != 3 {
		t.Errorf("24h totals wrong: %+v", day.Totals)
	}

	// 7d window includes the 48h row: 198.51.100.9 carries an unknown country.
	week, err := repo.GetSpamRanking(context.Background(), SpamPeriodWindow("7d", now), 50)
	if err != nil {
		t.Fatalf("GetSpamRanking(7d): %v", err)
	}
	if week.Totals.Requests != 4 {
		t.Errorf("7d totals wrong: %+v", week.Totals)
	}
	found := false
	for _, row := range week.ByIP {
		if row.IP == "198.51.100.9" {
			found = true
			if row.Country != "" {
				t.Errorf("expected empty country for the row that never carried one, got %q", row.Country)
			}
		}
	}
	if !found {
		t.Errorf("48h row missing from the 7d window")
	}

	// Limit caps the result set, ordering stays volume-first.
	limited, err := repo.GetSpamRanking(context.Background(), 0, 1)
	if err != nil {
		t.Fatalf("GetSpamRanking(limit=1): %v", err)
	}
	if len(limited.ByIP) != 1 || limited.ByIP[0].IP != "203.0.113.10" {
		t.Errorf("limit=1 wrong: %+v", limited.ByIP)
	}
}

func TestSpamRecentLogOrderAndRetention(t *testing.T) {
	dbh, cleanup := setupTestDB(t)
	defer cleanup()
	if err := EnsureCoreSchema(dbh); err != nil {
		t.Fatalf("core schema: %v", err)
	}
	repo := NewRepo(dbh)

	now := time.Now().UTC()
	old := SpamRequestInsert{Ts: now.Add(-48 * time.Hour).UnixMicro(), ClientIP: "198.51.100.9", MaskedKey: "sk-old…0001", Status: "success", StatusCode: 200}
	new := SpamRequestInsert{Ts: now.UnixMicro(), ClientIP: "203.0.113.10", MaskedKey: "sk-new…0002", Status: "error", StatusCode: 429}
	if err := repo.InsertSpamRequest(old); err != nil {
		t.Fatalf("insert old: %v", err)
	}
	if err := repo.InsertSpamRequest(new); err != nil {
		t.Fatalf("insert new: %v", err)
	}

	recent, err := repo.GetRecentSpamLog(context.Background(), 50)
	if err != nil {
		t.Fatalf("GetRecentSpamLog: %v", err)
	}
	if len(recent) != 2 {
		t.Fatalf("expected 2 rows, got %d", len(recent))
	}
	if recent[0].ClientIP != "203.0.113.10" || recent[1].ClientIP != "198.51.100.9" {
		t.Errorf("recent log not newest-first: %+v", recent)
	}
	for _, row := range recent {
		if row.MaskedKey == "" {
			t.Errorf("recent row lost its masked key: %+v", row)
		}
	}

	// Retention removes only the row past the cutoff, chunked delete included.
	removed, err := repo.PruneSpamRequests(context.Background(), now.Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("PruneSpamRequests: %v", err)
	}
	if removed != 1 {
		t.Errorf("expected 1 pruned row, got %d", removed)
	}
	after, err := repo.GetRecentSpamLog(context.Background(), 50)
	if err != nil {
		t.Fatalf("GetRecentSpamLog after prune: %v", err)
	}
	if len(after) != 1 || after[0].ClientIP != "203.0.113.10" {
		t.Errorf("prune removed the wrong row: %+v", after)
	}
}

// The capture row rides WriteUsageBundle's transaction: a bundle with a Spam
// insert lands both rows or neither.
func TestWriteUsageBundleCarriesSpamRow(t *testing.T) {
	dbh, cleanup := setupTestDB(t)
	defer cleanup()
	if err := EnsureCoreSchema(dbh); err != nil {
		t.Fatalf("core schema: %v", err)
	}
	repo := NewRepo(dbh)

	bundle := UsageBundleWrite{
		Provider: "test", Model: "m", Status: "success",
		Spam: &SpamRequestInsert{
			Ts: time.Now().UTC().UnixMicro(), ClientIP: "203.0.113.10",
			Country: "US", MaskedKey: "sk-abc…1234", Status: "success", StatusCode: 200,
		},
	}
	if err := repo.WriteUsageBundle(bundle); err != nil {
		t.Fatalf("WriteUsageBundle with spam row: %v", err)
	}
	ranking, err := repo.GetSpamRanking(context.Background(), 0, 50)
	if err != nil {
		t.Fatalf("GetSpamRanking: %v", err)
	}
	if len(ranking.ByIP) != 1 || ranking.ByIP[0].IP != "203.0.113.10" || ranking.ByIP[0].Requests != 1 {
		t.Errorf("bundle spam row missing from the ranking: %+v", ranking.ByIP)
	}

	// A bundle without a capture row writes none (fixtures, migrations).
	if err := repo.WriteUsageBundle(UsageBundleWrite{Provider: "test", Model: "m", Status: "success"}); err != nil {
		t.Fatalf("WriteUsageBundle without spam row: %v", err)
	}
	after, err := repo.GetSpamRanking(context.Background(), 0, 50)
	if err != nil {
		t.Fatalf("GetSpamRanking after: %v", err)
	}
	if after.Totals.Requests != 1 {
		t.Errorf("expected the capture total to stay at 1, got %+v", after.Totals)
	}
}
