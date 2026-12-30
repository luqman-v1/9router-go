package db

import (
	"context"
	"path/filepath"
	"testing"

	"9router/proxy/internal/assessment"
)

func setupAssessmentDB(t *testing.T) *Repo {
	t.Helper()
	path := filepath.Join(t.TempDir(), "data.sqlite")
	database, err := OpenDatabase(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := EnsureCoreSchema(database); err != nil {
		t.Fatalf("core schema: %v", err)
	}
	return NewRepo(database)
}

func TestAssessmentRowRoundTrip(t *testing.T) {
	repo := setupAssessmentDB(t)
	ctx := context.Background()

	p50, p95 := int64(812), int64(2410)
	window := int64(200000)
	in := assessment.ModelAssessment{
		ID:                "kiro/claude-sonnet-4.5",
		ProviderID:        "kiro",
		ModelID:           "claude-sonnet-4.5",
		Status:            assessment.StatusWorking,
		LatencyP50:        &p50,
		LatencyP95:        &p95,
		SuccessRate:       0.75,
		SupportsToolCall:  true,
		SupportsStreaming: true,
		MaxContextWindow:  &window,
		Categories:        []assessment.ModelCategory{assessment.CategoryCoding, assessment.CategoryFast},
		FitnessScores:     map[assessment.ModelCategory]float64{assessment.CategoryCoding: 0.82},
		Tier:              assessment.TierPremium,
		LastError:         "HTTP 429 once",
		ConsecutiveFails:  1,
		ProbeCount:        7,
		CreatedAt:         "2026-12-18T00:00:00Z",
		UpdatedAt:         "2026-12-18T01:00:00Z",
	}
	if err := repo.UpsertAssessment(ctx, in); err != nil {
		t.Fatalf("UpsertAssessment: %v", err)
	}

	got, err := repo.GetAssessment(ctx, "kiro", "claude-sonnet-4.5")
	if err != nil {
		t.Fatalf("GetAssessment: %v", err)
	}
	if got == nil {
		t.Fatal("row missing after upsert")
	}
	if got.Status != assessment.StatusWorking || got.SuccessRate != 0.75 || got.ConsecutiveFails != 1 || got.ProbeCount != 7 {
		t.Fatalf("scalars drifted: %+v", got)
	}
	if got.LatencyP50 == nil || *got.LatencyP50 != 812 || got.LatencyP95 == nil || *got.LatencyP95 != 2410 {
		t.Fatalf("latency percentiles drifted: %v/%v", got.LatencyP50, got.LatencyP95)
	}
	if got.MaxContextWindow == nil || *got.MaxContextWindow != 200000 {
		t.Fatalf("maxContextWindow drifted: %v", got.MaxContextWindow)
	}
	if len(got.Categories) != 2 || got.Categories[0] != assessment.CategoryCoding {
		t.Fatalf("categories drifted: %v", got.Categories)
	}
	if got.FitnessScores[assessment.CategoryCoding] != 0.82 {
		t.Fatalf("fitness drifted: %v", got.FitnessScores)
	}
	if got.LatencyP50 != nil && got.SupportsVision {
		t.Fatalf("unset capability flag came back true: %+v", got)
	}

	// Upsert on the same id replaces the row rather than duplicating it.
	in.Status = assessment.StatusBroken
	in.ConsecutiveFails = 4
	if err := repo.UpsertAssessment(ctx, in); err != nil {
		t.Fatalf("UpsertAssessment 2: %v", err)
	}
	rows, err := repo.ListAssessments(ctx)
	if err != nil {
		t.Fatalf("ListAssessments: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1 after re-upsert", len(rows))
	}
	if rows[0].Status != assessment.StatusBroken || rows[0].ConsecutiveFails != 4 {
		t.Fatalf("re-upsert did not replace: %+v", rows[0])
	}
}

func TestAssessmentNullsAndMissingRows(t *testing.T) {
	repo := setupAssessmentDB(t)
	ctx := context.Background()

	in := assessment.ModelAssessment{
		ID: "p/m", ProviderID: "p", ModelID: "m",
		Status: assessment.StatusUnknown, CreatedAt: "2026-12-18T00:00:00Z", UpdatedAt: "2026-12-18T00:00:00Z",
	}
	if err := repo.UpsertAssessment(ctx, in); err != nil {
		t.Fatalf("UpsertAssessment: %v", err)
	}
	got, err := repo.GetAssessment(ctx, "p", "m")
	if err != nil {
		t.Fatalf("GetAssessment: %v", err)
	}
	if got.LatencyP50 != nil || got.LatencyP95 != nil || got.MaxContextWindow != nil || got.MaxOutputTokens != nil || got.LastTested != nil {
		t.Fatalf("unmeasured fields must read null: %+v", got)
	}

	missing, err := repo.GetAssessment(ctx, "no", "such")
	if err != nil {
		t.Fatalf("GetAssessment missing: %v", err)
	}
	if missing != nil {
		t.Fatalf("missing row = %+v, want nil", missing)
	}
}
