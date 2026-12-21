package chat

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/translator"
)

// Parallel turns to one model are the normal agent-loop pattern. The request
// id used to be UnixMilli+model, so same-millisecond turns produced one id and
// the requestDetails insert (ON CONFLICT(id) DO NOTHING) silently dropped the
// loser's row (#2826).
func TestUsageRequestIDUniqueUnderParallelTurns(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	handler := NewChatHandler(repo)
	// main_test.go pins synchronous usage writes for the whole package: take
	// the current value and restore it, or every later test turns async.
	prevSync := usageSynchronous.Load()
	SetUsageWritesSynchronousForTest(true)
	defer SetUsageWritesSynchronousForTest(prevSync)

	const n = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	codes := make([]int, n)
	for i := range n {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			handler.LogUsage(context.Background(),
				&UsageLogInfo{Provider: "deepseek", Model: "deepseek/deepseek-chat", Endpoint: "/v1/chat/completions"},
				&translator.OpenAIUsage{PromptTokens: 10, CompletionTokens: 5},
				100, nil, nil)
			codes[idx] = http.StatusOK
		}(i)
	}
	close(start)
	wg.Wait()

	for i, c := range codes {
		if c != http.StatusOK {
			t.Fatalf("turn %d did not complete", i)
		}
	}

	var rows int
	if err := database.QueryRow(`SELECT COUNT(*) FROM requestDetails WHERE model = ?`,
		"deepseek/deepseek-chat").Scan(&rows); err != nil {
		t.Fatalf("count requestDetails: %v", err)
	}
	if rows != n {
		t.Fatalf("%d parallel turns to one model must keep %d requestDetails rows, got %d (a same-millisecond reqID collision dropped a row)", n, n, rows)
	}
}
