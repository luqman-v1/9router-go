package guardrails

import "context"

// Switch is the global kill-switch both taps consult.
//
// A policy row is an explicit operator decision, so the default is on: a
// configured policy must not be silently ignored because a setting was never
// written. But a false positive that blocks real traffic needs an off switch
// that does not require deleting the policy, which would take the audit trail
// and the configuration with it.
//
// The switch takes the request context so its implementation can share the
// request's one settings-row read instead of querying SQLite on every tap and
// every failover attempt.
//
// A nil Switch means on.
type Switch func(ctx context.Context) bool

// Enabled reports whether the taps should act. A nil switch is on.
func (s Switch) Enabled(ctx context.Context) bool {
	return s == nil || s(ctx)
}
