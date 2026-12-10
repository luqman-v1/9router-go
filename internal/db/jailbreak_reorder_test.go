package db

import "testing"

func TestReorderJailbreakPresets_SkipsMissingWithoutWipingDefault(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(database)

	if err := repo.SaveJailbreakDoc(&JailbreakDoc{ID: "default", Name: "Default", Prompt: "keep default prompt"}); err != nil {
		t.Fatalf("save default: %v", err)
	}
	if err := repo.SaveJailbreakPreset(&JailbreakDoc{ID: "coder", Name: "Coder", Prompt: "coder prompt"}); err != nil {
		t.Fatalf("save coder: %v", err)
	}

	if err := repo.ReorderJailbreakPresets([]string{"deleted-preset", "coder"}); err != nil {
		t.Fatalf("ReorderJailbreakPresets: %v", err)
	}

	def, err := repo.GetJailbreakDoc()
	if err != nil {
		t.Fatalf("GetJailbreakDoc: %v", err)
	}
	if def.Prompt != "keep default prompt" {
		t.Fatalf("default preset prompt was overwritten: got %q, want %q", def.Prompt, "keep default prompt")
	}
	coder, err := repo.GetJailbreakPreset("coder")
	if err != nil {
		t.Fatalf("GetJailbreakPreset(coder): %v", err)
	}
	if coder.Order != 2 {
		t.Fatalf("coder order = %d, want 2", coder.Order)
	}
}
