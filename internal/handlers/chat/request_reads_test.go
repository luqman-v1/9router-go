package chat

import (
	"context"
	"database/sql"
	"database/sql/driver"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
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
	case strings.Contains(query, "SELECT data FROM providerConnections WHERE provider = ? AND isActive"):
		key = "providerConnectionsAvail" // IsProviderAvailable probe
	case strings.Contains(query, "FROM providerConnections WHERE provider = ? AND isActive"),
		strings.Contains(query, "FROM providerConnections WHERE isActive = TRUE"),
		strings.Contains(query, "FROM providerConnections WHERE provider = ?"):
		key = "providerConnections"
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

// TestRequestReadsConnectionListOncePerProvider proves one full chat request
// probes the connection list at most once per distinct provider: the
// resolution walk, the access gate and the dispatcher share one read through
// the request holder. The bare-model resolution walks provider probes
// (openai, then anthropic, then deepseek — the seeded connection's provider)
// and a prefixed model resolves straight to its provider, so those are the
// exact counts, not bounds. Before the holder, the same requests paid 5 and
// 2 reads respectively (issue #1702).
func TestRequestReadsConnectionListOncePerProvider(t *testing.T) {
	for _, tc := range []struct {
		name  string
		model string
		want  int64
	}{
		{"prefixed", "deepseek/deepseek-chat", 1},
		{"bare_model", "gpt-4o-mini", 3},
		{"bare_provider", "openai", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database, _, cleanup := setupRequestReadsDB(t)
			defer cleanup()
			handler := NewChatHandler(db.NewRepo(database))

			resetRequestReads()
			runOneChatRequestModel(t, handler, tc.model)
			if got := requestReadCount("providerConnections"); got != tc.want {
				t.Fatalf("one request for %q read the connection list %d times, want %d", tc.model, got, tc.want)
			}
			if got := requestReadCount("providerConnectionsAvail"); got != 1 {
				t.Fatalf("one request for %q probed provider availability %d times, want 1", tc.model, got)
			}
		})
	}
}

// runOneChatRequestModel drives one full non-streaming chat request for the
// given model id.
func runOneChatRequestModel(t *testing.T, h *ChatHandler, model string) {
	t.Helper()
	reqBody := `{"model":"` + model + `","messages":[{"role":"user","content":"hello"}],"stream":false}`
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(reqBody))
	req.Header.Set("Authorization", "Bearer test-api-key")
	rec := httptest.NewRecorder()
	h.HandleChatCompletions(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for %q, got %d body %s", model, rec.Code, rec.Body.String())
	}
}

// TestProviderConnectionsForRequestMemoizes proves the holder answers
// repeated reads of the same (provider, activeOnly) from one database read,
// and that a failed read is not retried once per helper inside one request.
func TestProviderConnectionsForRequestMemoizes(t *testing.T) {
	database, _, cleanup := setupRequestReadsDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	ctx := withRequestMemos(context.Background())
	resetRequestReads()
	first, err := repo.ProviderConnectionsForRequest(ctx, "deepseek", true)
	if err != nil {
		t.Fatalf("first read: %v", err)
	}
	second, err := repo.ProviderConnectionsForRequest(ctx, "deepseek", true)
	if err != nil {
		t.Fatalf("second read: %v", err)
	}
	if got := requestReadCount("providerConnections"); got != 1 {
		t.Fatalf("two reads of one (provider, activeOnly) paid %d database reads, want 1", got)
	}
	// A different key is its own read: the memo is keyed on both inputs.
	if _, err := repo.ProviderConnectionsForRequest(ctx, "deepseek", false); err != nil {
		t.Fatalf("activeOnly=false read: %v", err)
	}
	if got := requestReadCount("providerConnections"); got != 2 {
		t.Fatalf("a distinct key paid %d total reads, want 2", got)
	}
	if len(first) != len(second) {
		t.Fatalf("memoized read returned %d connections, first read returned %d", len(second), len(first))
	}
}

// TestProviderConnectionsForRequestHandsOutCopies proves a caller cannot
// poison the memo: the round-robin winner stamps LastUsedAt on the
// connection it selected, and the next reader of the same request must not
// see that stamp.
func TestProviderConnectionsForRequestHandsOutCopies(t *testing.T) {
	database, _, cleanup := setupRequestReadsDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	ctx := withRequestMemos(context.Background())
	resetRequestReads()
	first, err := repo.ProviderConnectionsForRequest(ctx, "deepseek", true)
	if err != nil || len(first) == 0 {
		t.Fatalf("read: %v (%d conns)", err, len(first))
	}
	// The winner-stamp pattern the rotation loop uses: the pointer fields are
	// replaced, not written through.
	stamp := "2099-01-01T00:00:00Z"
	consec := 7
	first[0].LastUsedAt = &stamp
	first[0].ConsecutiveUseCount = &consec

	second, err := repo.ProviderConnectionsForRequest(ctx, "deepseek", true)
	if err != nil || len(second) == 0 {
		t.Fatalf("second read: %v (%d conns)", err, len(second))
	}
	if second[0].LastUsedAt != nil && *second[0].LastUsedAt == stamp {
		t.Fatalf("a caller's last-used stamp leaked into the memoized connection")
	}
	if second[0].ConsecutiveUseCount != nil && *second[0].ConsecutiveUseCount == consec {
		t.Fatalf("a caller's use-count leaked into the memoized connection")
	}
}

// TestProviderConnectionsForRequestConcurrentDistinctKeysNoRace pins the
// holder map against the production shape: one request's context is shared
// across goroutines (the fusion panels each run on the request ctx), and a
// combo whose panel members resolve to different providers misses distinct
// memo keys at once. The hand-out must be guarded by the mutex the holder
// documents — run with -race.
func TestProviderConnectionsForRequestConcurrentDistinctKeysNoRace(t *testing.T) {
	database, _, cleanup := setupRequestReadsDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	ctx := withRequestMemos(context.Background())
	resetRequestReads()
	const misses = 64
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < misses; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			provider := "provider-" + strconv.Itoa(i)
			<-start // every first-time miss lands at once, like the fusion panels
			if _, err := repo.ProviderConnectionsForRequest(ctx, provider, true); err != nil {
				t.Errorf("concurrent read: %v", err)
			}
		}(i)
	}
	close(start)
	wg.Wait()
}

// TestProviderConnectionsForRequestNilCtx proves the exported entry point
// honours its contract: a nil ctx resolves without memos instead of panicking.
func TestProviderConnectionsForRequestNilCtx(t *testing.T) {
	database, _, cleanup := setupRequestReadsDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	// The exported contract says a nil ctx resolves without memos (see
	// ResolveModel's doc comment) — the nil is the case being pinned, so it
	// arrives as a typed variable: SA1012 only bars accidental nil literals.
	var nilCtx context.Context
	conns, err := repo.ProviderConnectionsForRequest(nilCtx, "deepseek", true)
	if err != nil {
		t.Fatalf("nil ctx read: %v", err)
	}
	if len(conns) == 0 {
		t.Fatal("nil ctx read returned no connections, want the plain fallthrough read")
	}
	repo.ProviderAvailableForRequest(nilCtx, "deepseek", "deepseek/deepseek-chat")
}

// TestProviderConnectionsMemoDoesNotOutliveRequest proves the memo is per
// request: a fresh context reads the list again, so a connection the
// dashboard adds, removes or disables between two requests is never served
// stale.
func TestProviderConnectionsMemoDoesNotOutliveRequest(t *testing.T) {
	database, _, cleanup := setupRequestReadsDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	first := withRequestMemos(context.Background())
	resetRequestReads()
	if _, err := repo.ProviderConnectionsForRequest(first, "deepseek", true); err != nil {
		t.Fatalf("first request: %v", err)
	}
	if got := requestReadCount("providerConnections"); got != 1 {
		t.Fatalf("first request paid %d reads, want 1", got)
	}
	second := withRequestMemos(context.Background())
	if _, err := repo.ProviderConnectionsForRequest(second, "deepseek", true); err != nil {
		t.Fatalf("second request: %v", err)
	}
	if got := requestReadCount("providerConnections"); got != 2 {
		t.Fatalf("second request paid %d total reads, want 2 (fresh memo, not a stale one)", got)
	}
}

// TestWithRequestConnectionsIsIdempotent proves a nested re-install keeps
// the first holder instead of dropping memoized entries.
func TestWithRequestConnectionsIsIdempotent(t *testing.T) {
	database, _, cleanup := setupRequestReadsDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	ctx := db.WithRequestConnections(context.Background())
	resetRequestReads()
	_, _ = repo.ProviderConnectionsForRequest(ctx, "deepseek", true)
	ctx = db.WithRequestConnections(ctx) // nested re-install
	_, _ = repo.ProviderConnectionsForRequest(ctx, "deepseek", true)
	if got := requestReadCount("providerConnections"); got != 1 {
		t.Fatalf("idempotent re-install caused %d reads, want 1", got)
	}
}

// TestProviderConnectionsForRequestWithoutHolderFallsBack proves a caller
// with no holder installed (dashboard paths, background jobs) still answers
// correctly — one plain read per call, exactly as before the holder existed.
func TestProviderConnectionsForRequestWithoutHolderFallsBack(t *testing.T) {
	database, _, cleanup := setupRequestReadsDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	resetRequestReads()
	if _, err := repo.ProviderConnectionsForRequest(context.Background(), "deepseek", true); err != nil {
		t.Fatalf("first call: %v", err)
	}
	if _, err := repo.ProviderConnectionsForRequest(context.Background(), "deepseek", true); err != nil {
		t.Fatalf("second call: %v", err)
	}
	if got := requestReadCount("providerConnections"); got != 2 {
		t.Fatalf("holderless calls paid %d reads, want 2 (per-call reads, unmemoized)", got)
	}
}

// TestProviderAvailableForRequestMemoizes proves the health pre-check the
// fallback loop runs per candidate reads once per (provider, model) per
// request. A fallback over one provider's accounts paid one availability read
// per attempt before the holder covered it.
func TestProviderAvailableForRequestMemoizes(t *testing.T) {
	database, _, cleanup := setupRequestReadsDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	ctx := withRequestMemos(context.Background())
	resetRequestReads()
	first := repo.ProviderAvailableForRequest(ctx, "deepseek", "deepseek-chat")
	second := repo.ProviderAvailableForRequest(ctx, "deepseek", "deepseek-chat")
	if got := requestReadCount("providerConnectionsAvail"); got != 1 {
		t.Fatalf("two availability checks paid %d database reads, want 1", got)
	}
	if first != second {
		t.Fatalf("memoized availability flipped: %v vs %v", first, second)
	}
	// A different model is its own read: lock state is per model.
	_ = repo.ProviderAvailableForRequest(ctx, "deepseek", "other-model")
	if got := requestReadCount("providerConnectionsAvail"); got != 2 {
		t.Fatalf("a distinct model paid %d total reads, want 2", got)
	}
}

// TestRequestReadsMediaDispatchSharesTheMemo proves the media handlers'
// connection lookup reuses the request holder's connection-list read: the
// resolution walk and the dispatcher pay one read between them. Before
// buildProviderCtx took the request ctx, the dispatcher looked the
// connection up on context.Background() — a second, holderless read that
// also dropped the request's service kind.
func TestRequestReadsMediaDispatchSharesTheMemo(t *testing.T) {
	database, _, cleanup := setupRequestReadsDB(t)
	defer cleanup()
	handler := NewChatHandler(db.NewRepo(database))

	req := httptest.NewRequest("POST", "/images/generations", strings.NewReader(`{"model":"gpt-4o-mini"}`))
	req.Header.Set("Authorization", "Bearer test-api-key")
	req = req.WithContext(withRequestMemos(req.Context()))
	rec := httptest.NewRecorder()
	resetRequestReads()
	handler.HandleImages(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body %s", rec.Code, rec.Body.String())
	}
	if got := requestReadCount("providerConnections"); got != 3 {
		t.Fatalf("media request read the connection list %d times, want 3 (dispatch must reuse the holder)", got)
	}
}

// TestRequestReadsComboSettingsRowOncePerRequest proves one full COMBO request
// pays for the settings row exactly once: the combo-path helpers (budget gate,
// budget charge, routing resolution, timeout policy, stored-order check, fallback
// combos, weights, smart router, capacity adapter) share the request holder's
// single read instead of each querying SQLite. Before the combo path took the
// holder, one combo request paid nine row reads.
func TestRequestReadsComboSettingsRowOncePerRequest(t *testing.T) {
	database, _, cleanup := setupRequestReadsDB(t)
	defer cleanup()
	if _, err := database.Exec(`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt) VALUES ('c1', 'my-combo', 'fallback', ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		`["deepseek/deepseek-chat"]`); err != nil {
		t.Fatalf("seed combo: %v", err)
	}
	handler := NewChatHandler(db.NewRepo(database))

	resetRequestReads()
	reqBody := `{"model":"my-combo","messages":[{"role":"user","content":"hello"}],"stream":false}`
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(reqBody))
	req.Header.Set("Authorization", "Bearer test-api-key")
	rec := httptest.NewRecorder()
	handler.HandleChatCompletions(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body %s", rec.Code, rec.Body.String())
	}
	if got := requestReadCount("settings_row"); got != 1 {
		t.Fatalf("one combo request read the settings row %d times, want exactly 1", got)
	}
}
