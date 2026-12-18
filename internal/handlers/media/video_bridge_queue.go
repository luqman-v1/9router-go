package media

import (
	"context"
	"errors"
	"sync"
)

// videoExtractionQueue is the bounded extraction queue from OmniRoute's
// videoBridgeBrokerQueue: at most `concurrency` extractions run at once, at
// most `maxPending` wait, and the waiting bytes may not exceed
// `maxQueuedBytes` — a request that would exceed any bound is refused
// immediately (errVideoQueueCapacity → 503) instead of piling up.

var errVideoQueueCapacity = errors.New("video extraction queue capacity exceeded")

type videoExtractionQueue struct {
	slots chan struct{}

	mu             sync.Mutex
	pending        int
	queuedBytes    int64
	maxPending     int
	maxQueuedBytes int64
}

func newVideoExtractionQueue(concurrency, maxPending int, maxQueuedBytes int64) *videoExtractionQueue {
	if concurrency < 1 {
		concurrency = 1
	}
	return &videoExtractionQueue{
		slots:          make(chan struct{}, concurrency),
		maxPending:     maxPending,
		maxQueuedBytes: maxQueuedBytes,
	}
}

// Run enqueues fn under the queue's bounds and blocks until it ran (or the
// request went away, or the queue was full). fn receives ctx so a long
// extraction observes the same deadline/abort the caller does.
func (q *videoExtractionQueue) Run(ctx context.Context, byteSize int64, fn func(context.Context) error) error {
	if byteSize < 0 {
		return errors.New("video extraction byte size is invalid")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	q.mu.Lock()
	if q.pending >= q.maxPending || q.queuedBytes+byteSize > q.maxQueuedBytes {
		q.mu.Unlock()
		return errVideoQueueCapacity
	}
	q.pending++
	q.queuedBytes += byteSize
	q.mu.Unlock()

	select {
	case q.slots <- struct{}{}:
	case <-ctx.Done():
		q.leave(byteSize)
		return ctx.Err()
	}
	// Off the pending list and onto the worker: the bounds only count
	// requests still waiting, matching the reference pump().
	q.leave(byteSize)
	defer func() { <-q.slots }()
	return fn(ctx)
}

func (q *videoExtractionQueue) leave(size int64) {
	q.mu.Lock()
	q.pending--
	q.queuedBytes -= size
	q.mu.Unlock()
}

func (q *videoExtractionQueue) pendingCount() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.pending
}

func (q *videoExtractionQueue) activeCount() int {
	return len(q.slots)
}
