package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"9router/proxy/internal/db"
)

// A client that hangs up after the stream has already delivered tokens is a
// canceled request, not a served turn. tryForward used to promote it to
// `completed` as soon as the response buffer was non-empty, which booked a
// billed success row (and a success requestDetails row) for a reply the client
// never received.
//
// The contract this pins: the turn is recorded as a failure, not a served
// success. Exactly one requestDetails row with status "error" and the 499 the
// response carries; no usageHistory row (a failed turn is not billed spend,
// and the quota/budget sums read that table); and no daily error bucket
// (upsertDailyUsageError returns on "canceled", so the daily error
// classification is untouched).
func TestClientCancelAfterPartialOutputRecordsOneCanceledRow(t *testing.T) {
	canceled := make(chan struct{}, 1)
	downstream := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		// The first chunk carries the usage the turn has already cost. The
		// cancel lands after it, so the stream dies before the terminal frame.
		_, _ = w.Write([]byte("data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"deepseek-chat\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Hello\"},\"finish_reason\":null}],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":7,\"total_tokens\":18}}\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
		select {
		case canceled <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections WHERE id IN ('conn-1', 'conn-2')`); err != nil {
		t.Fatalf("clear seeded connections: %v", err)
	}
	seedConnDB(t, database, "deepseek", "conn-cancel-partial", "sk-cancel-partial", srv.URL)

	h := NewChatHandler(db.NewRepo(database))

	// The cancel fires once the gateway has consumed the chunk, which is the
	// condition a client disconnect mid-turn leaves behind: ctx.Err() != nil
	// with the usage from the already-delivered chunk on the context.
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-canceled
		<-downstream
		cancel()
	}()

	body := []byte(`{"model":"deepseek-chat","messages":[{"role":"user","content":"hi"}]}`)
	rec := &signalRecorder{done: downstream}
	_ = h.handleAccountFallback(ctx, rec, "deepseek", "deepseek-chat", "", body, true, false, "/v1/chat/completions")

	var detailRows int
	if err := database.QueryRow(`SELECT COUNT(*) FROM requestDetails WHERE connectionId = 'conn-cancel-partial'`).Scan(&detailRows); err != nil {
		t.Fatalf("count requestDetails: %v", err)
	}
	if detailRows != 1 {
		t.Fatalf("requestDetails rows = %d, want exactly 1", detailRows)
	}

	var detailStatus, detailData string
	if err := database.QueryRow(`SELECT status, data FROM requestDetails WHERE connectionId = 'conn-cancel-partial'`).Scan(&detailStatus, &detailData); err != nil {
		t.Fatalf("read requestDetails: %v", err)
	}
	if detailStatus != "error" {
		t.Errorf("requestDetails.status = %q, want %q", detailStatus, "error")
	}
	// The row has to agree with the response: the client saw 499, so the row
	// says 499, not the 502 an aborted forward would otherwise record.
	if !strings.Contains(detailData, `"status":499`) {
		t.Errorf("requestDetails recorded %s, want the 499 the response carries", detailData)
	}

	// A failed turn is not billed spend: the quota and per-key budget sums read
	// usageHistory, so a failure row there would charge the key for tokens the
	// client never received.
	var usageRows int
	if err := database.QueryRow(`SELECT COUNT(*) FROM usageHistory WHERE connectionId = 'conn-cancel-partial'`).Scan(&usageRows); err != nil {
		t.Fatalf("count usageHistory: %v", err)
	}
	if usageRows != 0 {
		t.Errorf("usageHistory rows = %d, want 0: a canceled turn must not be billed", usageRows)
	}

	// No daily error bucket: a canceled request is not an upstream error, so
	// the daily error classification is unchanged by this path.
	blob, _ := h.Repo.GetUsageDaily(time.Now().UTC().Format("2006-01-02"))
	if blob != "" {
		data := parseDailyData(blob)
		if got := getJSONInt(data, "errors"); got != 0 {
			t.Errorf("daily errors = %d, want 0: a canceled request must not be classified as a daily error", got)
		}
	}
}

// The post-terminal disconnect is the opposite case: the client got its
// answer and left, so the turn is served and the row stays a success. Only a
// cancel that lands before the terminal frame is a failure.
func TestClientCancelAfterTerminalFrameStaysSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"deepseek-chat\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Hello\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":7,\"total_tokens\":18}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections WHERE id IN ('conn-1', 'conn-2')`); err != nil {
		t.Fatalf("clear seeded connections: %v", err)
	}
	seedConnDB(t, database, "deepseek", "conn-cancel-post", "sk-cancel-post", srv.URL)

	h := NewChatHandler(db.NewRepo(database))

	// Cancel only after the whole turn has been forwarded: the upstream
	// already answered 200 with a terminal chunk and [DONE], so the client
	// got everything it asked for.
	ctx, cancel := context.WithCancel(context.Background())
	body := []byte(`{"model":"deepseek-chat","messages":[{"role":"user","content":"hi"}]}`)
	rec := httptest.NewRecorder()
	_ = h.handleAccountFallback(ctx, rec, "deepseek", "deepseek-chat", "", body, true, false, "/v1/chat/completions")
	cancel()

	var rows int
	if err := database.QueryRow(`SELECT COUNT(*) FROM usageHistory WHERE connectionId = 'conn-cancel-post'`).Scan(&rows); err != nil {
		t.Fatalf("count usageHistory: %v", err)
	}
	if rows != 1 {
		t.Fatalf("usageHistory rows = %d, want exactly 1", rows)
	}
	var status string
	if err := database.QueryRow(`SELECT status FROM usageHistory WHERE connectionId = 'conn-cancel-post'`).Scan(&status); err != nil {
		t.Fatalf("read usageHistory: %v", err)
	}
	if status == "canceled" {
		t.Errorf("status = %q, want a served status: the terminal frame reached the client", status)
	}
	if status != "success" {
		t.Errorf("status = %q, want %q", status, "success")
	}
}

// signalRecorder is an httptest.ResponseRecorder that announces the first
// downstream write, so a test can cancel the request only after the gateway
// has consumed a chunk. Reading the recorder's own body from another
// goroutine would race the writer.
type signalRecorder struct {
	rec  httptest.ResponseRecorder
	done chan struct{}
	once sync.Once
}

func (s *signalRecorder) Header() http.Header { return s.rec.Header() }

func (s *signalRecorder) WriteHeader(status int) { s.rec.WriteHeader(status) }

func (s *signalRecorder) Write(b []byte) (int, error) {
	n, err := s.rec.Write(b)
	s.once.Do(func() {
		select {
		case s.done <- struct{}{}:
		default:
		}
	})
	return n, err
}

func (s *signalRecorder) Flush() { s.rec.Flush() }
