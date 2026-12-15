package handlers

import (
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/shutdown"
	"9router/proxy/internal/tracing"
)

// consolePingInterval matches the Next dashboard's 25s keepalive so proxies
// that idle-out connections keep the SSE stream alive.
const consolePingInterval = 25 * time.Second

// HandleConsoleLogsGet returns the buffered console log entries (translator
// console-logs GET). Each entry carries the level and arrival time known at
// emit time, so the dashboard can colour and timestamp rows without re-parsing
// rendered text. Upstream Next returned bare strings here; the Svelte
// dashboard is the only consumer of this endpoint.
func HandleConsoleLogsGet(w http.ResponseWriter, r *http.Request) {
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"logs":    log.ConsoleEntries(),
	})
}

// HandleDebugTraces returns recent request spans + p50/p95/p99 latency per
// provider+model. Optional ?n= query caps the span list.
func HandleDebugTraces(w http.ResponseWriter, r *http.Request) {
	n := 0
	if q := r.URL.Query().Get("n"); q != "" {
		if v, err := strconv.Atoi(q); err == nil && v > 0 {
			n = v
		}
	}
	body, err := tracing.JSON(n)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(body)
}

// HandleConsoleLogsExport downloads the buffered console entries as one JSON
// document. The buffer is the dashboard's live view (consoleMaxLines deep), so
// the export is a snapshot of what the console page shows rather than the whole
// app log file — the tail endpoint covers that. The response is an attachment
// so a browser saves it instead of rendering it.
func HandleConsoleLogsExport(w http.ResponseWriter, r *http.Request) {
	entries := log.ConsoleEntries()
	stamp := time.Now().UTC().Format("2006-01-02")
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="9router-console-logs-%s.json"`, stamp))
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"count":   len(entries),
		"logs":    entries,
	})
}

// HandleConsoleLogsTail returns the end of the app log file, bounded by ?limit=
// (default 500, max 2000). It reads from the end in doubling windows, so a
// large file costs only the bytes the answer needs. A missing file reads as an
// empty tail rather than an error: the operator asked what is there, and the
// answer is nothing.
func HandleConsoleLogsTail(w http.ResponseWriter, r *http.Request) {
	limit := 500
	if q := r.URL.Query().Get("limit"); q != "" {
		if v, err := strconv.Atoi(q); err == nil && v > 0 {
			limit = min(v, 2000)
		}
	}
	path := log.AppLogFilePath()
	lines, err := log.TailFileLines(path, limit)
	if err != nil {
		// Only a read failure lands here; a missing file was handled by the
		// empty tail above.
		if os.IsNotExist(err) {
			lines = nil
		} else {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to read the app log file")
			return
		}
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"path":    path,
		"count":   len(lines),
		"lines":   lines,
	})
}

// HandleConsoleLogsDelete clears the buffered console logs.
func HandleConsoleLogsDelete(w http.ResponseWriter, r *http.Request) {
	log.ClearConsoleLogs()
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"success": true})
}

// HandleConsoleLogsLevelGet returns the current server log level so the
// dashboard console-log page can show it without a restart.
func HandleConsoleLogsLevelGet(w http.ResponseWriter, r *http.Request) {
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"level":   log.LevelString(),
	})
}

// HandleConsoleLogsLevelPut changes the server log level at runtime
// (no restart needed). Body: {"level": "debug"|"info"|"warn"|"error"}.
func HandleConsoleLogsLevelPut(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer r.Body.Close()

	var req struct {
		Level string `json:"level"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.Level == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing log level")
		return
	}
	lvl, ok := log.ParseLevel(req.Level)
	if !ok {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid log level (debug, info, warn, error)")
		return
	}
	log.SetLevel(lvl)
	level := log.LevelString()
	log.Info("server", "log level changed", "level", level)
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"level":   level,
	})
}

// consoleProviderFilter builds the predicate the stream applies to every
// entry. The ?provider= param is additive: absent, every entry streams
// exactly as before. Ported from 9Router Pro pro.20 (opt86).
//
// A console line names its provider as a JSON field when LOG_FORMAT=json and
// as a space-separated key=value pair in the default text shape, so both
// spellings are matched — as whole tokens, so provider=opencode never keeps
// an opencode-zen line.
func consoleProviderFilter(r *http.Request) func(log.ConsoleEntry) bool {
	provider := strings.TrimSpace(r.URL.Query().Get("provider"))
	if provider == "" {
		return func(log.ConsoleEntry) bool { return true }
	}
	jsonPair := `"provider":"` + provider + `"`
	textPrefix := "provider=" + provider
	return func(e log.ConsoleEntry) bool {
		if strings.Contains(e.Line, jsonPair) {
			return true
		}
		for i := 0; ; {
			j := strings.Index(e.Line[i:], textPrefix)
			if j < 0 {
				return false
			}
			end := i + j + len(textPrefix)
			if end == len(e.Line) || e.Line[end] == ' ' {
				return true
			}
			i = end
		}
	}
}

// HandleConsoleLogsStream streams live console output over SSE. On connect it
// sends the buffered entries as an "init" event, then one "line" event per
// captured entry as they arrive and a "clear" event on buffer clear, with a
// keepalive ping every 25s. Every payload carries {time, level, line}, so the
// dashboard never has to guess a severity from the message text.
func HandleConsoleLogsStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	send := func(v map[string]any) bool {
		b, err := json.Marshal(v)
		if err != nil {
			return false
		}
		if _, err := w.Write([]byte("data: " + string(b) + "\n\n")); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	// Buffered entries first.
	matches := consoleProviderFilter(r)
	buffered := log.ConsoleEntries()
	filtered := make([]log.ConsoleEntry, 0, len(buffered))
	for _, e := range buffered {
		if matches(e) {
			filtered = append(filtered, e)
		}
	}
	if len(filtered) > 0 {
		if !send(map[string]any{"type": "init", "entries": filtered}) {
			return
		}
	}

	ch, cancel := log.SubscribeConsole()
	defer cancel()

	ping := time.NewTicker(consolePingInterval)
	defer ping.Stop()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-shutdown.Done():
			// Server is stopping: close the endless stream now instead of
			// holding server.Shutdown until its deadline (the browser tab
			// behind this connection never goes idle on its own).
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			switch ev.Kind() {
			case "clear":
				if !send(map[string]any{"type": "clear"}) {
					return
				}
			default:
				if !matches(ev.Entry()) {
					continue
				}
				if !send(map[string]any{"type": "line", "entry": ev.Entry()}) {
					return
				}
			}
		case <-ping.C:
			if _, err := w.Write([]byte(": ping\n\n")); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
