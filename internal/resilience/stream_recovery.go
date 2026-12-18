package resilience

import (
	"os"
	"strings"
	"sync/atomic"
)

// Live switches for the transparent stream-recovery stack (issue #2713).
// Both default OFF: holding the opening SSE window adds up to a holdback
// window of time-to-first-token latency on every streaming request, so a
// feature only runs when an operator opts in.
//
// Precedence is env-wins: a set STREAM_RECOVERY_ENABLED /
// STREAM_LENGTH_CONTINUATION_ENABLED overrides the database setting in either
// direction, so an operator can force a feature on or off without a settings
// write. The database values arrive through UpdateStreamRecoverySettings at
// boot and on every dashboard settings write, so a toggle applies to the next
// request without a restart.
var (
	streamRecoveryLive     atomic.Bool
	lengthContinuationLive atomic.Bool
)

const (
	// EnvStreamRecovery forces the holdback-retry feature on or off.
	EnvStreamRecovery = "STREAM_RECOVERY_ENABLED"
	// EnvLengthContinuation forces the bounded length continuation on or off.
	EnvLengthContinuation = "STREAM_LENGTH_CONTINUATION_ENABLED"
)

// UpdateStreamRecoverySettings applies the database values; a set env var wins.
func UpdateStreamRecoverySettings(streamRecovery, lengthContinuation bool) {
	if v, ok := os.LookupEnv(EnvStreamRecovery); ok {
		streamRecovery = envTruthy(v)
	}
	if v, ok := os.LookupEnv(EnvLengthContinuation); ok {
		lengthContinuation = envTruthy(v)
	}
	streamRecoveryLive.Store(streamRecovery)
	lengthContinuationLive.Store(lengthContinuation)
}

// StreamRecoveryEnabled reports whether the transparent holdback retry of
// truncated upstream streams is on.
func StreamRecoveryEnabled() bool {
	if v, ok := os.LookupEnv(EnvStreamRecovery); ok {
		return envTruthy(v)
	}
	return streamRecoveryLive.Load()
}

// LengthContinuationEnabled reports whether the bounded length continuation
// is on.
func LengthContinuationEnabled() bool {
	if v, ok := os.LookupEnv(EnvLengthContinuation); ok {
		return envTruthy(v)
	}
	return lengthContinuationLive.Load()
}

func envTruthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
