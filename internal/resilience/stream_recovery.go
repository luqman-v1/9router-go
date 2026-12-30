package resilience

import (
	"os"
	"strings"
	"sync/atomic"
)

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
