package thinking

import (
	"os"
	"strings"
)

// ReplayPolicy is the per-provider thinking-replay configuration seam
// (issue #3093, upstream decolua/9router 128e7a342): Scope binds stored
// signed turns, Recovery gates the rejected-thinking retry ladder. It is a
// pure seam — every default reproduces today's behavior exactly.
//
// Resolution today: per-provider env override > bare env default > hard
// defaults. Endpoint overrides and a dashboard settings surface are not
// wired yet; Protocol and CaptureInExecutor are carried for shape parity
// with upstream and drive nothing until then.
type ReplayPolicy struct {
	Enabled           bool   // replay machinery on; always true until an input can turn it off
	Scope             string // ReplayScopeConnection (default) | ReplayScopeSession
	Recovery          string // ReplayRecoveryDefault (today's 400 ladder) | ReplayRecoveryNone
	Protocol          string // upstream protocol tag; resolved but undriven
	CaptureInExecutor bool   // upstream captureInExecutor; resolved but undriven
}

const (
	ReplayScopeConnection = "connection"
	ReplayScopeSession    = "session"

	ReplayRecoveryDefault = "default" // today's behavior: retry once on the 400 rejection
	ReplayRecoveryNone    = "none"    // never retry the rejected thinking
)

// Bootstrap env knobs until a settings surface lands (residual gap of
// #3093): "provider=value[,...]" overrides one provider; a pairless bare
// value is the default for every provider ("9ROUTER_REPLAY_SCOPE=session").
const (
	ReplayScopeEnv    = "9ROUTER_REPLAY_SCOPE"
	ReplayRecoveryEnv = "9ROUTER_REPLAY_RECOVERY"
)

func normalizeReplayScope(s string) (string, bool) {
	switch s {
	case ReplayScopeConnection, ReplayScopeSession:
		return s, true
	}
	return "", false
}

func normalizeReplayRecovery(s string) (string, bool) {
	switch s {
	case ReplayRecoveryDefault, ReplayRecoveryNone:
		return s, true
	}
	return "", false
}

// replayEnvEntry reads one env knob: the "provider=value" pair for provider
// wins; a pairless bare value is the default for every provider.
func replayEnvEntry(raw, provider string) string {
	var bare string
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if key, value, ok := strings.Cut(part, "="); ok {
			if strings.EqualFold(strings.TrimSpace(key), provider) {
				return strings.TrimSpace(value)
			}
			continue
		}
		bare = part
	}
	return bare
}

// ReplayScopeForProvider resolves the store binding scope for a provider.
func ReplayScopeForProvider(provider string) string {
	if scope, ok := normalizeReplayScope(replayEnvEntry(os.Getenv(ReplayScopeEnv), provider)); ok {
		return scope
	}
	return ReplayScopeConnection
}

// ReplayRecoveryForProvider resolves the rejected-thinking recovery policy.
func ReplayRecoveryForProvider(provider string) string {
	if recovery, ok := normalizeReplayRecovery(replayEnvEntry(os.Getenv(ReplayRecoveryEnv), provider)); ok {
		return recovery
	}
	return ReplayRecoveryDefault
}

// ReplayRecoveryGlobal is the pairless form of ReplayRecoveryEnv, for helpers
// that carry no provider identity: "none" there disables the ladder on every
// lane that does not carry its own provider entry.
func ReplayRecoveryGlobal() string {
	raw := strings.TrimSpace(os.Getenv(ReplayRecoveryEnv))
	if raw == "" || strings.Contains(raw, "=") {
		return ReplayRecoveryDefault
	}
	if recovery, ok := normalizeReplayRecovery(raw); ok {
		return recovery
	}
	return ReplayRecoveryDefault
}

// ResolveReplayPolicy resolves the replay policy for a request to provider.
func ResolveReplayPolicy(provider string) ReplayPolicy {
	return ReplayPolicy{
		Enabled:  true,
		Scope:    ReplayScopeForProvider(provider),
		Recovery: ReplayRecoveryForProvider(provider),
	}
}

// RecoveryActive reports whether the rejected-thinking retry ladder may run.
func (p ReplayPolicy) RecoveryActive() bool { return p.Recovery != ReplayRecoveryNone }
