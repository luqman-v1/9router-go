package chat

import (
	"context"
	"database/sql"
	"database/sql/driver"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"modernc.org/sqlite"

	"9router/proxy/internal/db"
	"9router/proxy/internal/dbtest"
)

// requestReads counts the exact SQL statements a request path pays for, so a
// test turns "was it faster?" into "how many times did we ask?".
var requestReads struct {
	mu     sync.Mutex
	counts map[string]*atomic.Int64
}

func resetRequestReads() {
	requestReads.mu.Lock()
	requestReads.counts = map[string]*atomic.Int64{}
	requestReads.mu.Unlock()
}

func countRequestRead(query string) {
	requestReads.mu.Lock()
	defer requestReads.mu.Unlock()
	var key string
	switch {
	case strings.Contains(query, "FROM settings WHERE id = 1"):
		key = "settings_row"
	case strings.Contains(query, "FROM providerNodes WHERE"):
		key = "providerNodes_point" // GetProviderLimits point lookup, expected
	case strings.Contains(query, "FROM providerNodes"):
		key = "providerNodes"
	case strings.Contains(query, "FROM kv WHERE scope = ? AND key = ?"):
		key = "kv_point"
	default:
		return
	}
	c, ok := requestReads.counts[key]
	if !ok {
		c = &atomic.Int64{}
		requestReads.counts[key] = c
	}
	c.Add(1)
}

func requestReadCount(key string) int64 {
	requestReads.mu.Lock()
	defer requestReads.mu.Unlock()
	if c, ok := requestReads.counts[key]; ok {
		return c.Load()
	}
	return 0
}

type requestReadsDriver struct{ inner *sqlite.Driver }

func (d *requestReadsDriver) Open(name string) (driver.Conn, error) {
	conn, err := d.inner.Open(name)
	if err != nil {
		return nil, err
	}
	return &requestReadsConn{Conn: conn}, nil
}

type requestReadsConn struct{ driver.Conn }

func (c *requestReadsConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	countRequestRead(query)
	if q, ok := c.Conn.(driver.QueryerContext); ok {
		return q.QueryContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

func (c *requestReadsConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	countRequestRead(query)
	if e, ok := c.Conn.(driver.ExecerContext); ok {
		return e.ExecContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

func init() { sql.Register("sqlite_request_reads", &requestReadsDriver{inner: &sqlite.Driver{}}) }

// setupRequestReadsDB builds the chat test schema on a database whose driver
// counts the request-path reads, seeds one key and one mock-backed connection.
func setupRequestReadsDB(t *testing.T) (*sql.DB, *httptest.Server, func()) {
	t.Helper()
	database, err := sql.Open("sqlite_request_reads", t.TempDir()+"/reads.sqlite")
	if err != nil {
		t.Fatalf("open counting sqlite: %v", err)
	}
	if err := dbtest.CreateTables(database); err != nil {
		database.Close()
		t.Fatalf("CreateTables: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO apiKeys (id, key, name, isActive, createdAt) VALUES ('1', 'test-api-key', 'Test Key', 1, '2026-07-18T00:00:00Z')`); err != nil {
		database.Close()
		t.Fatalf("seed apiKeys: %v", err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"id":"resp-1","choices":[{"message":{"content":"hi"}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`))
	}))
	customData, _ := json.Marshal(map[string]any{"apiKey": "sk-mock", "baseUrl": upstream.URL})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES ('conn-mock', 'deepseek', 'apikey', 'Mock', 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, string(customData)); err != nil {
		upstream.Close()
		database.Close()
		t.Fatalf("seed providerConnections: %v", err)
	}
	return database, upstream, func() { upstream.Close(); database.Close() }
}

// runOneChatRequest drives one full non-streaming HandleChatCompletions call
// and reports success.
func runOneChatRequest(t *testing.T, h *ChatHandler) {
	t.Helper()
	reqBody := `{"model":"deepseek/deepseek-chat","messages":[{"role":"user","content":"hello"}],"stream":false}`
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(reqBody))
	req.Header.Set("Authorization", "Bearer test-api-key")
	rec := httptest.NewRecorder()
	h.HandleChatCompletions(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body %s", rec.Code, rec.Body.String())
	}
}

// TestRequestReadsSettingsRowOncePerRequest proves one full chat request pays
// for the settings row exactly once: the typed readers and the raw readers
// (guardrail kill-switch, provider header overrides) share one read through
// the request holder. Before the holder covered the raw readers, one request
// paid five row reads.
func TestRequestReadsSettingsRowOncePerRequest(t *testing.T) {
	database, _, cleanup := setupRequestReadsDB(t)
	defer cleanup()
	handler := NewChatHandler(db.NewRepo(database))

	resetRequestReads()
	runOneChatRequest(t, handler)
	if got := requestReadCount("settings_row"); got != 1 {
		t.Fatalf("one request read the settings row %d times, want exactly 1", got)
	}
}

// TestRequestReadsResolvesModelOncePerRequest proves the access gate and the
// dispatcher share one resolveModel walk: the providerNodes scan runs once per
// request, not once per resolution.
func TestRequestReadsResolvesModelOncePerRequest(t *testing.T) {
	database, _, cleanup := setupRequestReadsDB(t)
	defer cleanup()
	handler := NewChatHandler(db.NewRepo(database))

	resetRequestReads()
	runOneChatRequest(t, handler)
	if got := requestReadCount("providerNodes"); got != 1 {
		t.Fatalf("one request scanned providerNodes %d times, want exactly 1", got)
	}
}

// TestResolveModelForRequestMemoHit proves the second resolution of the same
// id on the same request context is a memo hit, not another providerNodes walk.
func TestResolveModelForRequestMemoHit(t *testing.T) {
	database, _, cleanup := setupRequestReadsDB(t)
	defer cleanup()
	handler := NewChatHandler(db.NewRepo(database))

	ctx := withRequestMemos(context.Background())
	resetRequestReads()
	first, err := handler.resolveModelForRequest(ctx, providerPreferences{}, "deepseek/deepseek-chat")
	if err != nil || first == nil {
		t.Fatalf("first resolution: %v %v", first, err)
	}
	before := requestReadCount("providerNodes")
	second, err := handler.resolveModelForRequest(ctx, providerPreferences{}, "deepseek/deepseek-chat")
	if err != nil || second == nil {
		t.Fatalf("second resolution: %v %v", second, err)
	}
	if got := requestReadCount("providerNodes") - before; got != 0 {
		t.Fatalf("memoized resolution re-scanned providerNodes %d times, want 0", got)
	}
	if second.Provider != first.Provider || second.Model != first.Model {
		t.Fatalf("memo returned a different model: %+v vs %+v", second, first)
	}
	// The memo hands out a copy: a caller replacing a field must not poison
	// the next caller.
	second.ComboModels = []string{"tampered"}
	third, _ := handler.resolveModelForRequest(ctx, providerPreferences{}, "deepseek/deepseek-chat")
	if len(third.ComboModels) != 0 {
		t.Fatalf("memoized ModelInfo was mutated through a handed-out copy: %+v", third.ComboModels)
	}
}

// TestRequestMemosDoNotOutliveTheRequest proves the memos are per request: a
// fresh context reads the row again, so a settings change written between two
// requests is never served stale.
func TestRequestMemosDoNotOutliveTheRequest(t *testing.T) {
	database, _, cleanup := setupRequestReadsDB(t)
	defer cleanup()
	handler := NewChatHandler(db.NewRepo(database))

	first := withRequestMemos(context.Background())
	resetRequestReads()
	handler.totalRequestTimeout(first)
	if got := requestReadCount("settings_row"); got != 1 {
		t.Fatalf("first request read the row %d times, want 1", got)
	}
	second := withRequestMemos(context.Background())
	resetRequestReads()
	handler.totalRequestTimeout(second)
	if got := requestReadCount("settings_row"); got != 1 {
		t.Fatalf("second request read the row %d times, want 1 (fresh memo, not a stale one)", got)
	}
}

// TestWithRequestSettingsIsIdempotent proves a nested re-install keeps the
// first holder instead of shadowing it with an empty one — handleMessagesSingleModel
// re-installs on a context the entry point already prepared.
func TestWithRequestSettingsIsIdempotent(t *testing.T) {
	database, _, cleanup := setupRequestReadsDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	ctx := db.WithRequestSettings(context.Background())
	resetRequestReads()
	repo.SettingsForRequest(ctx)
	ctx = db.WithRequestSettings(ctx) // nested re-install
	repo.SettingsForRequest(ctx)
	repo.SettingsRawForRequest(ctx)
	if got := requestReadCount("settings_row"); got != 1 {
		t.Fatalf("idempotent re-install caused %d row reads, want 1", got)
	}
}
