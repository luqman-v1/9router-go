package db

import (
	"context"
	"testing"
	"time"

	"9router/proxy/internal/analyticsrange"
)

// RTK per-filter savings must survive a DB round trip and come back out in the
// summary breakdown, not just the console log.
func TestCompressionAnalytics_RTKCategoryCountsRoundTrip(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	if err := EnsureCoreSchema(database); err != nil {
		t.Fatalf("ensure schema: %v", err)
	}
	repo := NewRepo(database)
	ctx := context.Background()

	rec := CompressionAnalyticsRecord{
		Timestamp:         time.Now().UTC().Format(time.RFC3339),
		Provider:          "anthropic",
		Model:             "claude-sonnet-4",
		Mode:              "rtk",
		OriginalTokens:    1000,
		CompressedTokens:  700,
		TokensSaved:       300,
		DurationMs:        30,
		RequestID:         "req-rtk-1",
		RTKCategoryCounts: `{"git":{"count":2,"tokensSaved":180,"compressedOutputs":2},"test":{"count":1,"tokensSaved":120,"compressedOutputs":1}}`,
	}
	if err := repo.InsertCompressionAnalytics(ctx, rec); err != nil {
		t.Fatalf("insert: %v", err)
	}

	summary, err := repo.GetCompressionAnalyticsSummary(ctx, analyticsrange.Resolve("all", time.Now()))
	if err != nil {
		t.Fatalf("get summary: %v", err)
	}

	git, ok := summary.ByRTKCategory["git"]
	if !ok {
		t.Fatalf("ByRTKCategory has no git entry: %+v", summary.ByRTKCategory)
	}
	if git.Count != 2 || git.TokensSaved != 180 || git.CompressedOutputs != 2 {
		t.Errorf("git stats = %+v, want count=2 tokensSaved=180 outputs=2", git)
	}
	test, ok := summary.ByRTKCategory["test"]
	if !ok || test.TokensSaved != 120 {
		t.Errorf("test stats = %+v, want tokensSaved=120", test)
	}
}
