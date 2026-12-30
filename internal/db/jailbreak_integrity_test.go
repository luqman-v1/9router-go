package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestSaveJailbreakPresetContextHonorsCancellation(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(database)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := repo.SaveJailbreakPresetContext(ctx, &JailbreakDoc{ID: "canceled", Prompt: "SHOULD NOT LAND"})
	if err == nil {
		t.Fatal("SaveJailbreakPresetContext succeeded with a canceled context")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	var count int
	if err := database.QueryRow(
		`SELECT COUNT(*) FROM kv WHERE scope = ? AND key = ?`,
		jailbreakScope, jailbreakDocPrefix+"canceled",
	).Scan(&count); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if count != 0 {
		t.Fatalf("canceled save wrote %d rows, want 0", count)
	}
}

func TestDeleteJailbreakPresetCleansManyBindingsInChunks(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(database)

	if err := repo.SaveJailbreakPreset(&JailbreakDoc{ID: "bulk", Name: "Bulk", Prompt: "BULK RULE"}); err != nil {
		t.Fatalf("save preset: %v", err)
	}
	if err := repo.SaveJailbreakPreset(&JailbreakDoc{ID: "keep", Name: "Keep", Prompt: "KEEP RULE"}); err != nil {
		t.Fatalf("save keep preset: %v", err)
	}
	if err := repo.SetJailbreakModelPreset("bulk/model-0000", "bulk", true); err != nil {
		t.Fatalf("bind warm model: %v", err)
	}
	if doc, err := repo.ResolveJailbreakDoc("", "bulk/model-0000"); err != nil || doc == nil {
		t.Fatalf("warm resolve: doc=%+v err=%v", doc, err)
	}

	const extra = jailbreakDeleteChunkSize + 37 // forces more than one DELETE chunk
	tx, err := database.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	for i := 1; i <= extra; i++ {
		raw, _ := json.Marshal(JailbreakModelConfig{Enabled: true, PresetID: "bulk"})
		key := jailbreakModelPrefix + fmt.Sprintf("bulk/model-%04d", i)
		if _, err := tx.ExecContext(context.Background(),
			`INSERT INTO kv (scope, key, value) VALUES (?, ?, ?)`,
			jailbreakScope, key, string(raw)); err != nil {
			_ = tx.Rollback()
			t.Fatalf("insert binding %d: %v", i, err)
		}
	}
	if _, err := tx.ExecContext(context.Background(),
		`INSERT INTO kv (scope, key, value) VALUES (?, ?, ?)`,
		jailbreakScope, jailbreakModelPrefix+"keep/model-1", `{"enabled":true,"presetId":"keep"}`); err != nil {
		_ = tx.Rollback()
		t.Fatalf("insert keep binding: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit seed bindings: %v", err)
	}

	if err := repo.DeleteJailbreakPreset("bulk"); err != nil {
		t.Fatalf("delete preset: %v", err)
	}
	var remaining int
	if err := database.QueryRow(
		`SELECT COUNT(*) FROM kv WHERE scope = ? AND key LIKE ?`,
		jailbreakScope, jailbreakModelPrefix+"%",
	).Scan(&remaining); err != nil {
		t.Fatalf("count remaining bindings: %v", err)
	}
	if remaining != 1 {
		t.Fatalf("remaining bindings = %d, want 1 (the keep binding)", remaining)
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
	t.Run("canonical default key preserves timestamps", func(t *testing.T) {
		database, cleanup := setupTestDB(t)
		defer cleanup()
		repo := NewRepo(database)

		if err := repo.SaveJailbreakPreset(&JailbreakDoc{ID: "default", Name: "Default", Prompt: "DEFAULT RULE"}); err != nil {
			t.Fatalf("save default: %v", err)
		}
		if err := repo.SaveJailbreakPreset(&JailbreakDoc{ID: "coder", Name: "Coder", Prompt: "CODER RULE"}); err != nil {
			t.Fatalf("save coder: %v", err)
		}
		before, err := repo.GetJailbreakPreset("default")
		if err != nil {
			t.Fatalf("get default before reorder: %v", err)
		}
		if err := repo.ReorderJailbreakPresets([]string{"default", "coder"}); err != nil {
			t.Fatalf("reorder: %v", err)
		}
		def, err := repo.GetJailbreakPreset("default")
		if err != nil {
			t.Fatalf("get default: %v", err)
		}
		if def.Order != 1 || def.Prompt != "DEFAULT RULE" {
			t.Fatalf("default after reorder = %+v, want order 1 and prompt preserved", def)
		}
		if def.UpdatedAt != before.UpdatedAt {
			t.Errorf("reorder changed updatedAt from %q to %q", before.UpdatedAt, def.UpdatedAt)
		}
		coder, err := repo.GetJailbreakPreset("coder")
		if err != nil {
			t.Fatalf("get coder: %v", err)
		}
		if coder.Order != 2 {
			t.Fatalf("coder order = %d, want 2", coder.Order)
		}
	})

	t.Run("legacy doc:default row", func(t *testing.T) {
		database, cleanup := setupTestDB(t)
		defer cleanup()
		repo := NewRepo(database)
		raw, _ := json.Marshal(JailbreakDoc{ID: "default", Name: "Default", Prompt: "LEGACY RULE"})
		if _, err := database.Exec(
			`INSERT INTO kv (scope, key, value) VALUES (?, ?, ?)`,
			jailbreakScope, jailbreakDocPrefix+"default", string(raw)); err != nil {
			t.Fatalf("insert legacy default: %v", err)
		}
		if err := repo.ReorderJailbreakPresets([]string{"default"}); err != nil {
			t.Fatalf("reorder legacy default: %v", err)
		}
		doc, found, err := repo.lookupJailbreakDocByKey(jailbreakDocPrefix + "default")
		if err != nil || !found {
			t.Fatalf("read legacy default: found=%v err=%v", found, err)
		}
		if doc.Order != 1 || doc.Prompt != "LEGACY RULE" {
			t.Fatalf("legacy default after reorder = %+v, want order 1 and prompt preserved", doc)
		}
	})
}

func TestListJailbreakModelConfigsPropagatesPresetQueryError(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(database)
	if err := database.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	_, err := repo.ListJailbreakModelConfigs()
	if err == nil {
		t.Fatal("ListJailbreakModelConfigs swallowed a preset query error")
	}
	if !strings.Contains(err.Error(), "list jailbreak presets") {
		t.Fatalf("error = %v, want wrapped list jailbreak presets failure", err)
	}
}

func TestListJailbreakModelConfigsDoesNotDeleteOrphansOnRead(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(database)

	if err := repo.SaveJailbreakPreset(&JailbreakDoc{ID: "keep", Name: "Keep", Prompt: "KEEP RULE"}); err != nil {
		t.Fatalf("save keep preset: %v", err)
	}
	orphanKey := jailbreakModelPrefix + "ghost/model"
	if _, err := database.Exec(
		`INSERT INTO kv (scope, key, value) VALUES (?, ?, ?)`,
		jailbreakScope, orphanKey, `{"enabled":true,"presetId":"missing-preset"}`,
	); err != nil {
		t.Fatalf("insert orphan binding: %v", err)
	}
	if err := repo.SetJailbreakModelPreset("keep/model", "keep", true); err != nil {
		t.Fatalf("bind keep model: %v", err)
	}

	cfgs, err := repo.ListJailbreakModelConfigs()
	if err != nil {
		t.Fatalf("list configs: %v", err)
	}
	if _, ok := cfgs["ghost/model"]; ok {
		t.Errorf("orphan binding was listed: %+v", cfgs["ghost/model"])
	}
	if cfg, ok := cfgs["keep/model"]; !ok || !cfg.Enabled || cfg.PresetID != "keep" {
		t.Errorf("valid binding = %+v, want enabled keep binding", cfg)
	}
	var stored string
	if err := database.QueryRow(
		`SELECT value FROM kv WHERE scope = ? AND key = ?`,
		jailbreakScope, orphanKey,
	).Scan(&stored); err != nil {
		t.Fatalf("orphan binding was deleted by a read: %v", err)
	}
}
