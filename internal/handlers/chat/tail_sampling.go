package chat

import (
	"context"
	"math/rand/v2"
)

// Defaults for the tail-sampling knobs an operator left unset: keep 10% of
// routine success traces, and treat 5s as the slow-trace threshold.
const (
	defaultTraceTailSampleRate = 0.1
	defaultTraceTailSlowMs     = 5000
)

// keepTailSampledTrace is the tail-sampling decision for one SUCCESS trace: a
// slow trace is kept in full, everything else survives with probability rate.
// roll is the caller's draw in [0,1), split out so the policy is testable
// without stubbing the RNG.
func keepTailSampledTrace(latencyMs, slowMs int64, rate, roll float64) bool {
	if latencyMs >= slowMs {
		return true
	}
	return roll < rate
}

// keepSampledTrace applies the trace tail-sampling policy to one SUCCESS
// trace. Errors and client cancels never reach it — LogFailure persists them
// unconditionally, which is the "keep error traces in full" half of the
// policy. Disabled (the default) keeps today's behaviour: every row the
// observability mode allows is written.
func (h *ChatHandler) keepSampledTrace(ctx context.Context, latencyMs int64) bool {
	settings := h.settingsForRequest(ctx)
	if settings == nil || !settings.TraceTailSamplingEnabled {
		return true
	}
	slowMs := int64(settings.TraceTailSlowMs)
	if slowMs <= 0 {
		slowMs = defaultTraceTailSlowMs
	}
	rate := defaultTraceTailSampleRate
	if settings.TraceTailSampleRate != nil {
		rate = *settings.TraceTailSampleRate
		if rate < 0 {
			rate = 0
		} else if rate > 1 {
			rate = 1
		}
	}
	return keepTailSampledTrace(latencyMs, slowMs, rate, rand.Float64())
}
