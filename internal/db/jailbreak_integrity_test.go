package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func integrityRepo(t *testing.T) (*Repo, *sql.DB) {
	t.Helper()
	database, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)
	return NewRepo(database), database
}

func mustOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestSaveJailbreakPresetContextHonorsCancellation(t *testing.T) {
	repo, database := integrityRepo(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := repo.SaveJailbreakPresetContext(ctx, &JailbreakDoc{ID: "canceled", Prompt: "SHOULD NOT LAND"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM kv WHERE scope = ? AND key = ?`, jailbreakScope, jailbreakDocPrefix+"canceled").Scan(&count); err != nil || count != 0 {
		t.Fatalf("canceled save wrote %d rows (err=%v), want 0", count, err)
	}
}

func TestDeleteJailbreakPresetCleansManyBindings(t *testing.T) {
	repo, database := integrityRepo(t)
	for _, p := range []struct{ id, prompt string }{{"bulk", "BULK RULE"}, {"keep", "KEEP RULE"}} {
		mustOK(t, repo.SaveJailbreakPreset(&JailbreakDoc{ID: p.id, Name: p.id, Prompt: p.prompt}))
	}
	mustOK(t, repo.SetJailbreakModelPreset("bulk/model-0000", "bulk", true))
	if doc, err := repo.ResolveJailbreakDoc("", "bulk/model-0000"); err != nil || doc == nil {
		t.Fatalf("warm resolve: doc=%+v err=%v", doc, err)
	}
	tx, err := database.BeginTx(context.Background(), nil)
	mustOK(t, err)
	for i := 1; i <= 437; i++ {
		key := jailbreakModelPrefix + fmt.Sprintf("bulk/model-%04d", i)
		_, err := tx.Exec(`INSERT INTO kv (scope, key, value) VALUES (?, ?, ?)`, jailbreakScope, key, `{"enabled":true,"presetId":"bulk"}`)
		mustOK(t, err)
	}
	_, err = tx.Exec(`INSERT INTO kv (scope, key, value) VALUES (?, ?, ?)`, jailbreakScope, jailbreakModelPrefix+"keep/model-1", `{"enabled":true,"presetId":"keep"}`)
	mustOK(t, err)
	mustOK(t, tx.Commit())
	mustOK(t, repo.DeleteJailbreakPreset("bulk"))
	var remaining int
	if err := database.QueryRow(`SELECT COUNT(*) FROM kv WHERE scope = ? AND key LIKE ?`, jailbreakScope, jailbreakModelPrefix+"%").Scan(&remaining); err != nil || remaining != 1 {
		t.Fatalf("remaining bindings = %d (err=%v), want 1", remaining, err)
	}
	if doc, err := repo.GetJailbreakPreset("bulk"); err != nil || doc.Prompt != "" {
		t.Fatalf("deleted preset still readable: doc=%+v err=%v", doc, err)
	}
	if doc, err := repo.ResolveJailbreakDoc("", "bulk/model-0000"); err != nil || doc != nil {
		t.Fatalf("deleted binding still resolves: doc=%+v err=%v", doc, err)
	}
	if doc, err := repo.ResolveJailbreakDoc("", "keep/model-1"); err != nil || doc == nil || doc.ID != "keep" {
		t.Fatalf("unrelated binding lost: doc=%+v err=%v", doc, err)
	}
}

func TestReorderJailbreakPresetsUpdatesPresetKeys(t *testing.T) {
	repo, _ := integrityRepo(t)
	for _, p := range []struct{ id, prompt string }{{"default", "DEFAULT RULE"}, {"coder", "CODER RULE"}} {
		mustOK(t, repo.SaveJailbreakPreset(&JailbreakDoc{ID: p.id, Name: p.id, Prompt: p.prompt}))
	}
	before, err := repo.GetJailbreakPreset("default")
	mustOK(t, err)
	mustOK(t, repo.ReorderJailbreakPresets([]string{"default", "coder"}))
	def, err := repo.GetJailbreakPreset("default")
	if err != nil || def.Order != 1 || def.Prompt != "DEFAULT RULE" || def.UpdatedAt != before.UpdatedAt {
		t.Fatalf("default after reorder = %+v (err=%v), before=%+v", def, err, before)
	}
	if coder, err := repo.GetJailbreakPreset("coder"); err != nil || coder.Order != 2 {
		t.Fatalf("coder after reorder = %+v (err=%v), want order 2", coder, err)
	}
}

func TestReorderLegacyDefaultRow(t *testing.T) {
	repo, database := integrityRepo(t)
	raw, _ := json.Marshal(JailbreakDoc{ID: "default", Name: "Default", Prompt: "LEGACY RULE"})
	_, err := database.Exec(`INSERT INTO kv (scope, key, value) VALUES (?, ?, ?)`, jailbreakScope, jailbreakDocPrefix+"default", string(raw))
	mustOK(t, err)
	mustOK(t, repo.ReorderJailbreakPresets([]string{"default"}))
	doc, found, err := repo.lookupJailbreakDocByKey(jailbreakDocPrefix + "default")
	if err != nil || !found || doc.Order != 1 || doc.Prompt != "LEGACY RULE" {
		t.Fatalf("legacy default after reorder = %+v found=%v err=%v", doc, found, err)
	}
}

func TestListJailbreakModelConfigsPropagatesPresetQueryError(t *testing.T) {
	repo, database := integrityRepo(t)
	mustOK(t, database.Close())
	_, err := repo.ListJailbreakModelConfigs()
	if err == nil || !strings.Contains(err.Error(), "list jailbreak presets") {
		t.Fatalf("error = %v, want wrapped list jailbreak presets failure", err)
	}
}

func TestListJailbreakModelConfigsDoesNotDeleteOrphansOnRead(t *testing.T) {
	repo, database := integrityRepo(t)
	mustOK(t, repo.SaveJailbreakPreset(&JailbreakDoc{ID: "keep", Name: "Keep", Prompt: "KEEP RULE"}))
	orphanKey := jailbreakModelPrefix + "ghost/model"
	_, err := database.Exec(`INSERT INTO kv (scope, key, value) VALUES (?, ?, ?)`, jailbreakScope, orphanKey, `{"enabled":true,"presetId":"missing-preset"}`)
	mustOK(t, err)
	mustOK(t, repo.SetJailbreakModelPreset("keep/model", "keep", true))
	cfgs, err := repo.ListJailbreakModelConfigs()
	mustOK(t, err)
	if _, ok := cfgs["ghost/model"]; ok {
		t.Errorf("orphan binding was listed: %+v", cfgs["ghost/model"])
	}
	if cfg, ok := cfgs["keep/model"]; !ok || !cfg.Enabled || cfg.PresetID != "keep" {
		t.Errorf("valid binding = %+v, want enabled keep binding", cfg)
	}
	var stored string
	if err := database.QueryRow(`SELECT value FROM kv WHERE scope = ? AND key = ?`, jailbreakScope, orphanKey).Scan(&stored); err != nil {
		t.Fatalf("orphan binding was deleted by a read: %v", err)
	}
}
