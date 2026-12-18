package db

import (
	"path/filepath"
	"testing"
)

func newEvalTestDB(t *testing.T) *Repo {
	t.Helper()
	database, err := OpenDatabase(filepath.Join(t.TempDir(), "evals.sqlite"))
	if err != nil {
		t.Fatalf("OpenDatabase: %v", err)
	}
	t.Cleanup(func() { database.Close() })
	// EnsureCoreSchema includes keiRouterTables, where the eval tables live.
	if err := EnsureCoreSchema(database); err != nil {
		t.Fatalf("EnsureCoreSchema: %v", err)
	}
	return NewRepo(database)
}

func evalTestCases() []EvalCase {
	return []EvalCase{
		{
			ID:   "c-1",
			Name: "Math",
			Input: EvalCaseInput{Messages: []EvalMessage{
				{Role: "user", Content: "What is 2+2?"},
			}},
			Expected: EvalCaseExpected{Strategy: "contains", Value: "4"},
			Tags:     []string{"math"},
		},
		{
			ID:   "c-2",
			Name: "Regex",
			Input: EvalCaseInput{Messages: []EvalMessage{
				{Role: "user", Content: "Say ok"},
			}, MaxTokens: 64},
			Expected: EvalCaseExpected{Strategy: "regex", Value: `"status"\s*:\s*"ok"`},
		},
	}
}

func TestSaveCustomEvalSuiteRoundTrip(t *testing.T) {
	repo := newEvalTestDB(t)

	saved, err := repo.SaveCustomEvalSuite("my-suite", "My Suite", "desc", evalTestCases())
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if saved.ID != "my-suite" || saved.Name != "My Suite" || saved.Description != "desc" {
		t.Errorf("saved suite header = %+v", saved)
	}
	if saved.Source != "custom" {
		t.Errorf("source = %q, want custom", saved.Source)
	}
	if len(saved.Cases) != 2 || saved.Cases[0].ID != "c-1" || saved.Cases[1].Input.MaxTokens != 64 {
		t.Errorf("saved cases = %+v", saved.Cases)
	}
	if saved.Cases[0].Tags == nil || len(saved.Cases[0].Tags) != 1 || saved.Cases[0].Tags[0] != "math" {
		t.Errorf("tags round-trip failed: %+v", saved.Cases[0].Tags)
	}

	got, err := repo.GetCustomEvalSuite("my-suite")
	if err != nil || got == nil {
		t.Fatalf("get: %v, %v", got, err)
	}
	if got.Cases[1].Expected.Value != `"status"\s*:\s*"ok"` {
		t.Errorf("regex value round-trip failed: %q", got.Cases[1].Expected.Value)
	}

	list, err := repo.ListCustomEvalSuites()
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %d suites, err %v", len(list), err)
	}

	// Saving the same id again updates the row instead of duplicating it.
	if _, err := repo.SaveCustomEvalSuite("my-suite", "Renamed", "", evalTestCases()); err != nil {
		t.Fatalf("resave: %v", err)
	}
	list, _ = repo.ListCustomEvalSuites()
	if len(list) != 1 || list[0].Name != "Renamed" {
		t.Fatalf("after resave: %d suites named %q", len(list), list[0].Name)
	}

	deleted, err := repo.DeleteCustomEvalSuite("my-suite")
	if err != nil || !deleted {
		t.Fatalf("delete: %v %v", deleted, err)
	}
	if got, _ := repo.GetCustomEvalSuite("my-suite"); got != nil {
		t.Fatalf("suite survived delete")
	}
	deleted, err = repo.DeleteCustomEvalSuite("my-suite")
	if err != nil || deleted {
		t.Fatalf("second delete = (%v, %v), want (false, nil)", deleted, err)
	}
}

func TestSaveCustomEvalSuite_GeneratesCaseIDs(t *testing.T) {
	repo := newEvalTestDB(t)
	cases := evalTestCases()
	cases[0].ID = ""
	cases[1].ID = ""
	saved, err := repo.SaveCustomEvalSuite("gen", "Gen", "", cases)
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if saved.Cases[0].ID == "" || saved.Cases[1].ID == "" || saved.Cases[0].ID == saved.Cases[1].ID {
		t.Fatalf("case ids not generated/unique: %q %q", saved.Cases[0].ID, saved.Cases[1].ID)
	}
}

func TestSaveCustomEvalSuite_RejectsInvalid(t *testing.T) {
	tests := []struct {
		name    string
		id      string
		suite   string
		cases   []EvalCase
		wantErr bool
	}{
		{"empty name", "", "  ", evalTestCases(), true},
		{"no cases", "", "Suite", nil, true},
		{"case without name", "", "Suite", []EvalCase{{Input: EvalCaseInput{Messages: []EvalMessage{{Role: "user", Content: "x"}}}, Expected: EvalCaseExpected{Strategy: "contains", Value: "x"}}}, true},
		{"case without messages", "", "Suite", []EvalCase{{Name: "n", Expected: EvalCaseExpected{Strategy: "contains", Value: "x"}}}, true},
		{"contains without value", "", "Suite", []EvalCase{{Name: "n", Input: EvalCaseInput{Messages: []EvalMessage{{Role: "user", Content: "x"}}}, Expected: EvalCaseExpected{Strategy: "contains"}}}, true},
		{"custom strategy not savable", "", "Suite", []EvalCase{{Name: "n", Input: EvalCaseInput{Messages: []EvalMessage{{Role: "user", Content: "x"}}}, Expected: EvalCaseExpected{Strategy: "custom", Value: "x"}}}, true},
		{"unknown strategy", "", "Suite", []EvalCase{{Name: "n", Input: EvalCaseInput{Messages: []EvalMessage{{Role: "user", Content: "x"}}}, Expected: EvalCaseExpected{Strategy: "fuzzy", Value: "x"}}}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := newEvalTestDB(t)
			_, err := repo.SaveCustomEvalSuite(tt.id, tt.suite, "", tt.cases)
			if (err != nil) != tt.wantErr {
				t.Errorf("SaveCustomEvalSuite error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestSaveEvalRunAndList(t *testing.T) {
	repo := newEvalTestDB(t)

	run := &EvalRun{
		SuiteID:     "golden-set",
		SuiteName:   "Golden Set",
		TargetType:  "suite-default",
		TargetID:    "",
		TargetLabel: "Suite defaults",
		Total:       2, Passed: 1, Failed: 1, PassRate: 50,
		AvgLatencyMs: 120,
		Results: []EvalCaseResult{
			{CaseID: "gs-01", CaseName: "Greeting", Passed: true, DurationMs: 100, ActualSnippet: "hello"},
			{CaseID: "gs-02", CaseName: "Math", Passed: false, DurationMs: 140, Error: "no match"},
		},
	}
	if err := repo.SaveEvalRun(run); err != nil {
		t.Fatalf("save run: %v", err)
	}
	if run.ID == "" || run.CreatedAt == "" {
		t.Fatalf("run id/created_at not stamped: %+v", run)
	}

	runs, err := repo.ListEvalRuns(20)
	if err != nil || len(runs) != 1 {
		t.Fatalf("list runs: %d, err %v", len(runs), err)
	}
	got := runs[0]
	if got.SuiteID != "golden-set" || got.Passed != 1 || got.Failed != 1 || got.PassRate != 50 {
		t.Errorf("run summary round-trip failed: %+v", got)
	}
	if len(got.Results) != 2 || got.Results[1].Error != "no match" || got.Results[0].ActualSnippet != "hello" {
		t.Errorf("run results round-trip failed: %+v", got.Results)
	}

	// Limit and ordering: the newest run first.
	second := &EvalRun{SuiteID: "coding-proficiency", SuiteName: "Coding", TargetType: "model", TargetID: "m", TargetLabel: "Model: m", Total: 1, Passed: 1, PassRate: 100, Results: []EvalCaseResult{}}
	if err := repo.SaveEvalRun(second); err != nil {
		t.Fatalf("save second: %v", err)
	}
	runs, _ = repo.ListEvalRuns(1)
	if len(runs) != 1 || runs[0].SuiteID != "coding-proficiency" {
		t.Fatalf("limit/order failed: %+v", runs)
	}
}
