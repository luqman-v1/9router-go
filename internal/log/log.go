package log

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"log"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	consoleMaxLines = 200
	consoleBufSize  = 256
)

// ConsoleEntry is one captured line plus the metadata known at emit time.
// Time is the arrival wall clock, not a logger stamp: the text format carries
// no timestamp, so this is what makes rows readable after a page reload. JSON
// lines keep the authoritative "time" field inside Line, which the dashboard
// prefers whenever both are present.
type ConsoleEntry struct {
	Time  time.Time
	Level Level
	Line  string
}

func (e ConsoleEntry) MarshalJSON() ([]byte, error) {
	b := make([]byte, 0, len(e.Line)+64)
	b = append(b, `{"time":`...)
	b = strconv.AppendQuote(b, e.Time.UTC().Format(time.RFC3339Nano))
	b = append(b, `,"level":"`...)
	b = append(b, e.Level.String()...)
	b = append(b, `","line":`...)
	line, err := json.Marshal(e.Line)
	if err != nil {
		return nil, fmt.Errorf("log.ConsoleEntry.MarshalJSON: %w", err)
	}
	return append(append(b, line...), '}'), nil
}

type consoleEvent struct {
	kind  string // "line" | "clear"
	entry ConsoleEntry
}

func (e consoleEvent) Kind() string { return e.kind }

func (e consoleEvent) Entry() ConsoleEntry { return e.entry }

var (
	consoleMu   sync.Mutex
	consoleLogs []ConsoleEntry
	consoleSubs = map[int]chan consoleEvent{}
	consoleNext int
)

var ansiSGR = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func stripANSI(line string) string {
	if !strings.Contains(line, "\x1b[") {
		return line
	}
	return ansiSGR.ReplaceAllString(line, "")
}

func captureConsole(l Level, raw string) {
	entry := ConsoleEntry{Time: time.Now(), Level: l, Line: stripANSI(raw)}
	consoleMu.Lock()
	consoleLogs = append(consoleLogs, entry)
	if len(consoleLogs) > consoleMaxLines {
		consoleLogs = consoleLogs[len(consoleLogs)-consoleMaxLines:]
	}
	subs := make([]chan consoleEvent, 0, len(consoleSubs))
	for _, ch := range consoleSubs {
		subs = append(subs, ch)
	}
	consoleMu.Unlock()
	for _, ch := range subs {
		select {
		case ch <- consoleEvent{kind: "line", entry: entry}:
		default: // drop for slow subscriber, never block logging
		}
	}
}

// ConsoleEntries returns a copy of the buffered console entries.
func ConsoleEntries() []ConsoleEntry {
	consoleMu.Lock()
	defer consoleMu.Unlock()
	out := make([]ConsoleEntry, len(consoleLogs))
	copy(out, consoleLogs)
	return out
}

// ClearConsoleLogs empties the buffer and notifies subscribers.
func ClearConsoleLogs() {
	consoleMu.Lock()
	consoleLogs = consoleLogs[:0]
	subs := make([]chan consoleEvent, 0, len(consoleSubs))
	for _, ch := range consoleSubs {
		subs = append(subs, ch)
	}
	consoleMu.Unlock()
	for _, ch := range subs {
		select {
		case ch <- consoleEvent{kind: "clear"}:
		default:
		}
	}
}

// SubscribeConsole returns a channel of live log events. The caller must call
// cancel when done to stop delivery.
func SubscribeConsole() (<-chan consoleEvent, func()) {
	consoleMu.Lock()
	defer consoleMu.Unlock()
	id := consoleNext
	consoleNext++
	ch := make(chan consoleEvent, consoleBufSize)
	consoleSubs[id] = ch
	cancel := func() {
		consoleMu.Lock()
		delete(consoleSubs, id)
		consoleMu.Unlock()
	}
	return ch, cancel
}

// RequestIDContextKey is the typed context key for request IDs.
// Shared between middleware and log packages to ensure context value lookups match.
type RequestIDContextKey string

// RequestIDKey is the context key used to store request IDs.
const RequestIDKey RequestIDContextKey = "requestID"

// Level represents a log level.
type Level int

const (
	LevelDebug Level = iota
	LevelInfo
	LevelWarn
	LevelError
)

var (
	currentLevel Level
	isJSONFormat bool
	levelMu      sync.RWMutex
	levelNames   = map[string]Level{
		"debug": LevelDebug,
		"info":  LevelInfo,
		"warn":  LevelWarn,
		"error": LevelError,
	}
	levelPrefix = map[Level]string{
		LevelDebug: "DBG",
		LevelInfo:  "INF",
		LevelWarn:  "WRN",
		LevelError: "ERR",
	}
	levelColor = map[Level]string{
		LevelDebug: "\033[36m", // cyan
		LevelInfo:  "\033[32m", // green
		LevelWarn:  "\033[33m", // yellow
		LevelError: "\033[31m", // red
	}
	colorReset   = "\033[0m"
	colorEnabled bool
)

func (l Level) String() string {
	for name, lv := range levelNames {
		if lv == l {
			return name
		}
	}
	return "info"
}

func init() {
	currentLevel = LevelInfo
	if lvl := os.Getenv("LOG_LEVEL"); lvl != "" {
		if l, ok := levelNames[strings.ToLower(lvl)]; ok {
			currentLevel = l
		}
	}

	if fmtEnv := os.Getenv("LOG_FORMAT"); strings.ToLower(fmtEnv) == "json" {
		isJSONFormat = true
	}

	if fi, _ := os.Stdout.Stat(); fi != nil && (fi.Mode()&os.ModeCharDevice) != 0 {
		colorEnabled = os.Getenv("NO_COLOR") == "" && !isJSONFormat
	}
}

// SetLevel changes the log level at runtime.
func SetLevel(l Level) {
	levelMu.Lock()
	defer levelMu.Unlock()
	currentLevel = l
}

// GetLevel returns the current log level.
func GetLevel() Level {
	levelMu.RLock()
	defer levelMu.RUnlock()
	return currentLevel
}

// LevelString returns the lowercase name of the current log level
// ("debug", "info", "warn", or "error").
func LevelString() string {
	lvl := GetLevel()
	for name, l := range levelNames {
		if l == lvl {
			return name
		}
	}
	return "info"
}

// ParseLevel parses a log level name (case-insensitive, surrounding
// whitespace tolerated). It reports false for unknown names.
func ParseLevel(s string) (Level, bool) {
	l, ok := levelNames[strings.ToLower(strings.TrimSpace(s))]
	return l, ok
}

// SetJSONFormat toggles JSON vs Text log format.
func SetJSONFormat(enable bool) {
	levelMu.Lock()
	defer levelMu.Unlock()
	isJSONFormat = enable
}

func shouldLog(l Level) bool {
	levelMu.RLock()
	defer levelMu.RUnlock()
	return l >= currentLevel
}

// MaskSecret masks sensitive credentials (e.g. "sk-proj-12345678" -> "sk-p...5678").
func MaskSecret(secret string) string {
	if len(secret) <= 8 {
		return "***"
	}
	return secret[:4] + "..." + secret[len(secret)-4:]
}

// Debug logs a debug-level message.
func Debug(tag, msg string, kv ...any) {
	if !shouldLog(LevelDebug) {
		return
	}
	output(LevelDebug, tag, msg, kv...)
}

// Info logs an info-level message.
func Info(tag, msg string, kv ...any) {
	if !shouldLog(LevelInfo) {
		return
	}
	output(LevelInfo, tag, msg, kv...)
}

// InfoEnabled reports whether an Info line would be emitted at the current
// level. It exists for callers whose key-values are expensive to build — the
// per-request usage line appends two metric calls and a formatted compression
// summary onto its slice — so they can skip building KV pairs that shouldLog
// would discard. Cheap and read-locked, like shouldLog itself.
func InfoEnabled() bool {
	return shouldLog(LevelInfo)
}

// Warn logs a warning-level message.
func Warn(tag, msg string, kv ...any) {
	if !shouldLog(LevelWarn) {
		return
	}
	output(LevelWarn, tag, msg, kv...)
}

// Error logs an error-level message.
func Error(tag, msg string, kv ...any) {
	if !shouldLog(LevelError) {
		return
	}
	output(LevelError, tag, msg, kv...)
}

// DebugCtx logs a debug-level message with request ID from context if present.
func DebugCtx(ctx context.Context, tag, msg string, kv ...any) {
	if !shouldLog(LevelDebug) {
		return
	}
	outputCtx(ctx, LevelDebug, tag, msg, kv...)
}

// InfoCtx logs an info-level message with request ID from context if present.
func InfoCtx(ctx context.Context, tag, msg string, kv ...any) {
	if !shouldLog(LevelInfo) {
		return
	}
	outputCtx(ctx, LevelInfo, tag, msg, kv...)
}

// WarnCtx logs a warning-level message with request ID from context if present.
func WarnCtx(ctx context.Context, tag, msg string, kv ...any) {
	if !shouldLog(LevelWarn) {
		return
	}
	outputCtx(ctx, LevelWarn, tag, msg, kv...)
}

// ErrorCtx logs an error-level message with request ID from context if present.
func ErrorCtx(ctx context.Context, tag, msg string, kv ...any) {
	if !shouldLog(LevelError) {
		return
	}
	outputCtx(ctx, LevelError, tag, msg, kv...)
}

func outputCtx(ctx context.Context, l Level, tag, msg string, kv ...any) {
	if ctx != nil {
		if reqID, ok := ctx.Value(RequestIDKey).(string); ok && reqID != "" {
			kv = append([]any{"req_id", reqID}, kv...)
		}
	}
	output(l, tag, msg, kv...)
}

func output(l Level, tag, msg string, kv ...any) {
	levelMu.RLock()
	jsonMode := isJSONFormat
	levelMu.RUnlock()

	if jsonMode {
		entry := map[string]any{
			"time":  time.Now().UTC().Format(time.RFC3339Nano),
			"level": levelPrefix[l],
			"tag":   tag,
			"msg":   msg,
		}
		if len(kv) > 0 {
			if len(kv)%2 != 0 {
				kv = append(kv, "")
			}
			for i := 0; i < len(kv); i += 2 {
				key := fmt.Sprint(kv[i])
				entry[key] = kv[i+1]
			}
		}
		b, err := json.Marshal(entry)
		if err == nil {
			line := redactSecrets(string(b))
			captureConsole(l, line)
			log.Println(line)
			return
		}
	}

	prefix := levelPrefix[l]
	var b strings.Builder
	b.Grow(len(prefix) + len(tag) + len(msg) + 80)
	if colorEnabled {
		b.WriteString(levelColor[l])
	}
	b.WriteString(prefix)
	if colorEnabled {
		b.WriteString(colorReset)
	}
	b.WriteString(" [")
	b.WriteString(tag)
	b.WriteString("] ")
	b.WriteString(msg)

	if len(kv) > 0 {
		if len(kv)%2 != 0 {
			kv = append(kv, "")
		}
		for i := 0; i < len(kv); i += 2 {
			b.WriteString(" ")
			b.WriteString(fmt.Sprint(kv[i]))
			b.WriteString("=")
			b.WriteString(fmt.Sprint(kv[i+1]))
		}
	}

	line := redactSecrets(b.String())
	captureConsole(l, line)
	log.Println(line)
}

// secretValuePattern matches credential-shaped key/value pairs in a log line.
var secretValuePattern = regexp.MustCompile(`(?i)((?:api[_-]?key|access[_-]?token|refresh[_-]?token|token|secret|password|authorization)["']?\s*[:=]\s*"?(?:bearer\s+)?)([A-Za-z0-9._~+/=-]{8,})`)

// redactSecrets keeps credential-shaped values out of an emitted log line.
func redactSecrets(line string) string {
	return secretValuePattern.ReplaceAllString(line, "${1}***")
}
