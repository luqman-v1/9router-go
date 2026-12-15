package healthz

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/log"
)

// ── Stall recorder (OmniRoute healthzLag.ts) ───────────────────────────

const (
	// A /health answer that lands this long after the process was asked for
	// it is already sick: OmniRoute's HEALTHZ_SLOW_LAG_MS, the threshold
	// under which its healthz lag is not worth a warning.
	slowLagThresholdMs = 200
	// slowLagWarnEvery rate-limits the warning so a probe hammering
	// /health during one stall logs one line, not one per request.
	slowLagWarnEvery = 10 * time.Second

	// defaultStallThresholdMs is the tick overshoot that counts as a stall:
	// OmniRoute's EVENT_LOOP_STALL_THRESHOLD_MS. Go has no single-threaded
	// event loop, so the honest native measurement is the drift of a 1s
	// ticker — a goroutine the runtime could not wake on time means the
	// process was starving (GC, CPU quota, lock convoy), and the /health
	// goroutine would be late for the same reason.
	defaultStallThresholdMs = 5000
	// stallTickInterval is the recorder's cadence; the drift is measured
	// past it, so a healthy tick contributes zero.
	stallTickInterval = time.Second
	// EnvStallThresholdMs overrides the stall threshold in milliseconds; 0
	// disables the recorder.
	EnvStallThresholdMs = "9ROUTER_HEALTHZ_STALL_THRESHOLD_MS"
)

// parseStallThresholdMs maps the env override onto the recorder. Unset,
// empty or unparseable reads as the default; a literal 0 disables.
func parseStallThresholdMs(raw string) int64 {
	if raw == "" {
		return defaultStallThresholdMs
	}
	ms, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || ms < 0 {
		return defaultStallThresholdMs
	}
	return ms
}

// StallStats is the recorder's state, readable from the health endpoint so
// the numbers a stall produced outlive the log line.
type StallStats struct {
	Count int   `json:"count"`
	MaxMs int64 `json:"maxMs"`
}

var (
	stallMu           sync.Mutex
	stallCount        int
	stallMaxMs        int64
	stallPeakMs       int64 // worst overshoot since the last /health sample
	lastSlowLagWarnAt time.Time
)

// recordTick folds one recorder tick into the stats and returns the measured
// overshoot when it passed the threshold. Ticks that only the runtime was
// late on (< threshold) still feed the slow-lag peak a /health probe reads.
func recordTick(drift, threshold time.Duration) (time.Duration, bool) {
	if drift <= 0 {
		return 0, false
	}
	ms := drift.Milliseconds()
	stallMu.Lock()
	defer stallMu.Unlock()
	if ms > stallPeakMs {
		stallPeakMs = ms
	}
	if drift < threshold {
		return 0, false
	}
	stallCount++
	if ms > stallMaxMs {
		stallMaxMs = ms
	}
	return drift, true
}

// StartStallRecorder runs the drift recorder for the life of the process.
// Idempotent by construction: the caller starts it once in OnStart.
func StartStallRecorder(ctx context.Context) {
	thresholdMs := parseStallThresholdMs(os.Getenv(EnvStallThresholdMs))
	if thresholdMs == 0 {
		return
	}
	threshold := time.Duration(thresholdMs) * time.Millisecond
	go func() {
		ticker := time.NewTicker(stallTickInterval)
		defer ticker.Stop()
		last := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case at := <-ticker.C:
				drift := at.Sub(last) - stallTickInterval
				last = at
				if d, stalled := recordTick(drift, threshold); stalled {
					log.Warn("healthz",
						fmt.Sprintf("scheduler stalled %s (this process could not wake a 1s ticker on time)", d))
				}
			}
		}
	}()
}

// StallSnapshot reads the recorder's counters.
func StallSnapshot() StallStats {
	stallMu.Lock()
	defer stallMu.Unlock()
	return StallStats{Count: stallCount, MaxMs: stallMaxMs}
}

// SampleSlowLag returns the worst overshoot since the previous sample and
// resets it: a long uptime must not dilute a recent stall (OmniRoute's
// consumeEventLoopPeakMs).
func SampleSlowLag() int64 {
	stallMu.Lock()
	defer stallMu.Unlock()
	peak := stallPeakMs
	stallPeakMs = 0
	return peak
}

// ObserveSlowLag warns once per slowLagWarnEvery when the process has been
// overshooting since the last health probe. It is what turns "HTTP 200 is
// not healthy" from a slogan into a log line the operator can grep.
func ObserveSlowLag(now time.Time) bool {
	stallMu.Lock()
	defer stallMu.Unlock()
	if stallPeakMs < slowLagThresholdMs {
		return false
	}
	if !lastSlowLagWarnAt.IsZero() && now.Sub(lastSlowLagWarnAt) < slowLagWarnEvery {
		return false
	}
	lastSlowLagWarnAt = now
	log.Warn("healthz", fmt.Sprintf(
		"GET /health event-loop lag %dms (HTTP 200 is not healthy; busy != ready)", stallPeakMs))
	return true
}

// HealthBody renders the public /health payload. The stall counters ride it
// so every prober and the dashboard's own fetch see the starvation this
// endpoint would otherwise be blind to.
func HealthBody() []byte {
	s := StallSnapshot()
	return []byte(fmt.Sprintf(`{"status":"ok","stall":{"count":%d,"maxMs":%d}}`, s.Count, s.MaxMs))
}
