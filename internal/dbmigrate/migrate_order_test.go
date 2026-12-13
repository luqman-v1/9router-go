package dbmigrate

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestMigrationFiles_UnknownTablesSortedAfterImportOrder(t *testing.T) {
	dir := t.TempDir()
	files := []string{
		"aaa_custom.jsonl",
		"zzz_legacy.jsonl",
		"settings.jsonl",
		"providerConnections.jsonl",
		"accounts.jsonl",
		"usage_history.jsonl",
		"notes.txt",
	}
	for _, name := range files {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	got, err := migrationFiles(dir)
	if err != nil {
		t.Fatalf("migrationFiles() error = %v", err)
	}

	want := []string{
		"providerConnections",
		"accounts",
		"settings",
		"usage_history",
		"aaa_custom",
		"zzz_legacy",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("migrationFiles() = %v, want %v", got, want)
	}
}
