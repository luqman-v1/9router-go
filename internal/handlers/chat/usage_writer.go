package chat

import (
	"sync"
	"sync/atomic"
	"time"

	"9router/proxy/internal/log"
)

const usageWriteQueueDepth = 256

type usageWriteJob func()

var (
	usageWriteOnce     sync.Once
	usageWriteQueue    chan usageWriteJob
	usageWritesDropped atomic.Int64
	// usageSynchronous runs every job inline at enqueue time. The integration
	// harness sets it: its assertions read usage rows straight after the HTTP
	// response, and teaching every one of them to drain would hide the exact
	// ordering the production path guarantees anyway.
	usageSynchronous atomic.Bool
)

func ensureUsageWorker() {
	usageWriteOnce.Do(func() {
		usageWriteQueue = make(chan usageWriteJob, usageWriteQueueDepth)
		go func() {
			for job := range usageWriteQueue {
				job()
			}
		}()
	})
}

func enqueueUsageWrite(job usageWriteJob) {
	if job == nil {
		return
	}
	if usageSynchronous.Load() {
		job()
		return
	}
	ensureUsageWorker()
	select {
	case usageWriteQueue <- job:
	default:
		dropped := usageWritesDropped.Add(1)
		log.Warn("usage", "write queue full, dropping usage row", "dropped_total", dropped)
	}
}

// FlushUsageWrites waits until every usage write enqueued before the call has
// landed, or the timeout expires. It is the drain hook for graceful shutdown
// and for tests that opt into the asynchronous path. Reports whether the
// drain completed.
func FlushUsageWrites(timeout time.Duration) bool {
	if usageSynchronous.Load() {
		return true
	}
	// A gateway that never served a request has no worker and nothing to drain.
	if usageWriteQueue == nil {
		return true
	}
	done := make(chan struct{})
	select {
	case usageWriteQueue <- func() { close(done) }:
	case <-time.After(timeout):
		return false
	}
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

// SetUsageWritesSynchronousForTest toggles inline execution. The integration
// harness turns it on at boot; the async-specific tests turn it off and flush
// explicitly.
func SetUsageWritesSynchronousForTest(sync bool) {
	usageSynchronous.Store(sync)
}

// UsageWritesDropped reports how many usage jobs were discarded because the
// queue was full since process start.
func UsageWritesDropped() int64 {
	return usageWritesDropped.Load()
}
