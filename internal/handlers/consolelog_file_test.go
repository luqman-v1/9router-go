package handlers

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"9router/proxy/internal/log"
)

func TestConsoleLogsExportDownloadsTheBuffer(t *testing.T) {
	log.ClearConsoleLogs()
	log.Info("export", "first exported line")
	log.Info("export", "second exported line")

	req := httptest.NewRequest(http.MethodGet, "/translator/console-logs/export", nil)
	rec := httptest.NewRecorder()
	HandleConsoleLogsExport(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("export expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(cd, `attachment; filename="9router-console-logs-`) {
		t.Fatalf("export must be an attachment, got %q", cd)
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("export body is not JSON: %v", err)
	}
	if got["success"] != true {
		t.Fatalf("export body missing success: %v", got)
	}
	count, _ := got["count"].(float64)
	logs, _ := got["logs"].([]any)
	if int(count) != 2 || len(logs) != 2 {
		t.Fatalf("export carried %v entries (count %v), want 2", len(logs), count)
	}
	log.ClearConsoleLogs()
}

func TestConsoleLogsTailReadsTheEndOfTheLogFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	var b strings.Builder
	for i := range 40 {
		fmt.Fprintf(&b, "line-%02d\n", i)
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatalf("write log file: %v", err)
	}
	t.Setenv("LOG_FILE", path)

	req := httptest.NewRequest(http.MethodGet, "/translator/console-logs/tail?limit=7", nil)
	rec := httptest.NewRecorder()
	HandleConsoleLogsTail(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("tail expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("tail body is not JSON: %v", err)
	}
	lines, _ := got["lines"].([]any)
	if len(lines) != 7 {
		t.Fatalf("tail returned %d lines, want 7: %v", len(lines), lines)
	}
	if lines[0] != "line-33" || lines[6] != "line-39" {
		t.Fatalf("tail kept the wrong window: %v", lines)
	}
}

func TestConsoleLogsTailToleratesAMissingLogFile(t *testing.T) {
	t.Setenv("LOG_FILE", filepath.Join(t.TempDir(), "missing.log"))

	req := httptest.NewRequest(http.MethodGet, "/translator/console-logs/tail", nil)
	rec := httptest.NewRecorder()
	HandleConsoleLogsTail(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("tail over a missing file expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("tail body is not JSON: %v", err)
	}
	if lines, _ := got["lines"].([]any); len(lines) != 0 {
		t.Fatalf("a missing log file must read as empty, got %v", lines)
	}
}
