package chat

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// ctxReader is a real upstream body reader: it blocks until the context is
// done, then fails the way a net/http body does.
type ctxReader struct{ ctx context.Context }

func (r ctxReader) Read(p []byte) (int, error) {
	<-r.ctx.Done()
	return 0, r.ctx.Err()
}

// At the peek deadline with zero content and no upstream bytes, the turn must
// fail over to the next account: a retryable no-completion failure the
// account/model loop rotates on, not a terminal context error and not an
// empty committed stream. Pro pro.19 opt84.
func TestHandleStreamResponse_PeekDeadlineFailsOverToNextAccount(t *testing.T) {
	h := &ChatHandler{}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()

	rec := httptest.NewRecorder()
	err := h.handleStreamResponse(ctx, rec, ctxReader{ctx}, false, time.Now(), &streamMetrics{})

	var ue *upstreamError
	if !errors.As(err, &ue) {
		t.Fatalf("deadline with no upstream bytes returned %T (%v), want a retryable *upstreamError the loop rotates on", err, err)
	}
	if ue.StatusCode != http.StatusBadGateway {
		t.Errorf("status = %d, want 502", ue.StatusCode)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("nothing may be committed before the refusal, client saw %q", rec.Body.String())
	}
}

// The other direction, pinned same-test: the gateway's own request deadline
// still answers as a 504 without rotating accounts (the account was never
// exercised), and a client hangup still ends the turn.
func TestHandleStreamResponse_PeekDeadlineContract(t *testing.T) {
	h := &ChatHandler{}

	reqCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	marked, cancelMarked := WithTotalRequestDeadline(reqCtx, 30*time.Millisecond)
	defer cancelMarked()
	err := h.handleStreamResponse(marked, httptest.NewRecorder(), ctxReader{marked}, false, time.Now(), &streamMetrics{})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("request deadline returned %T (%v), want context.DeadlineExceeded so the caller answers 504 without rotating", err, err)
	}

	cancelCtx, cancelCanceled := context.WithCancel(context.Background())
	cancelCanceled()
	err = h.handleStreamResponse(cancelCtx, httptest.NewRecorder(), ctxReader{cancelCtx}, false, time.Now(), &streamMetrics{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled client returned %T (%v), want context.Canceled", err, err)
	}
}
