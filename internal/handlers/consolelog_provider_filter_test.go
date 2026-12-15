package handlers

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/log"
)

// collectInit drives the console log stream just far enough to capture the
// buffered init batch: the handler writes it before the select loop, so a
// context that is already canceled ends the stream right after.
func collectInit(t *testing.T, url string) []log.ConsoleEntry {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, url, nil)
	ctx, cancel := context.WithCancel(req.Context())
	cancel()
	HandleConsoleLogsStream(rec, req.WithContext(ctx))
	if rec.Code != http.StatusOK {
		t.Fatalf("stream status = %d, want 200", rec.Code)
	}

	body := rec.Body.String()
	idx := strings.Index(body, "data: ")
	if idx < 0 {
		t.Fatalf("no SSE data frame in %q", body)
	}
	frame := body[idx+len("data: "):]
	if end := strings.Index(frame, "\n\n"); end >= 0 {
		frame = frame[:end]
	}
	var got struct {
		Type    string `json:"type"`
		Entries []struct {
			Time  string `json:"time"`
			Level string `json:"level"`
			Line  string `json:"line"`
		} `json:"entries"`
	}
	if err := json.Unmarshal([]byte(frame), &got); err != nil {
		t.Fatalf("unmarshal init frame %q: %v", frame, err)
	}
	if got.Type != "init" {
		t.Fatalf("first frame type = %q, want init", got.Type)
	}
	out := make([]log.ConsoleEntry, len(got.Entries))
	for i, e := range got.Entries {
		out[i] = log.ConsoleEntry{Line: e.Line}
	}
	return out
}

// The provider filter is additive: absent, every buffered entry streams
// exactly as before.
func TestHandleConsoleLogsStreamUnfilteredByDefault(t *testing.T) {
	log.ClearConsoleLogs()
	defer log.ClearConsoleLogs()
	log.Info("fallback", "switching account", "provider", "openai")
	log.Info("fallback", "switching account", "provider", "deepseek")

	entries := collectInit(t, "/api/console/logs/stream")
	if len(entries) != 2 {
		t.Fatalf("unfiltered stream entries = %d, want 2: %+v", len(entries), entries)
	}
}

// ?provider= keeps the stream to one provider's lines, both in the buffered
// init batch and live. Pro pro.20 opt86.
func TestHandleConsoleLogsStreamProviderFilter(t *testing.T) {
	log.ClearConsoleLogs()
	defer log.ClearConsoleLogs()
	log.Info("fallback", "switching account", "provider", "openai")
	log.Info("fallback", "switching account", "provider", "deepseek")
	log.Info("fallback", "switching account", "provider", "opencode-zen")

	entries := collectInit(t, "/api/console/logs/stream?provider=openai")
	if len(entries) != 1 {
		t.Fatalf("filtered entries = %d, want 1: %+v", len(entries), entries)
	}
	if !strings.Contains(entries[0].Line, "provider=openai") {
		t.Errorf("kept entry does not name the provider: %q", entries[0].Line)
	}
	if strings.Contains(entries[0].Line, "deepseek") {
		t.Errorf("other provider leaked through: %q", entries[0].Line)
	}

	// A prefix must not match a longer provider name.
	zen := collectInit(t, "/api/console/logs/stream?provider=opencode-zen")
	if len(zen) != 1 || !strings.Contains(zen[0].Line, "provider=opencode-zen") {
		t.Fatalf("provider-prefix filter matched wrong entries: %+v", zen)
	}
}

// The live path matches the same two line shapes the buffer does: a JSON
// field under LOG_FORMAT=json, a key=value pair in the default text shape.
func TestConsoleProviderFilterLineShapes(t *testing.T) {
	for _, tc := range []struct {
		line     string
		provider string
		want     bool
	}{
		{`INF [proxy] x provider=openai`, "openai", true},
		{`INF [proxy] x provider=openai y=1`, "openai", true},
		{`INF [proxy] x provider=opencode-zen`, "openai", false},
		{`INF [proxy] x provider=deepseek`, "openai", false},
		{`{"tag":"proxy","provider":"openai"}`, "openai", true},
		{`{"tag":"proxy","provider":"opencode-zen"}`, "openai", false},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/console/logs/stream?provider="+tc.provider, nil)
		if got := consoleProviderFilter(req)(log.ConsoleEntry{Line: tc.line}); got != tc.want {
			t.Errorf("filter(%q, %q) = %v, want %v", tc.line, tc.provider, got, tc.want)
		}
	}
}
