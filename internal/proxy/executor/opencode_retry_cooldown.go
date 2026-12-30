package executor

import (
	"sync"
	"time"
)

// openCodeRetryCooldown is how long a refusal suppresses the replay after a
// full-shape retry was itself refused.
//
// Upstream's penalty is per egress IP, so replaying on the next request cannot
// succeed and only deepens the penalty. A short window keeps a genuinely
// transient refusal recoverable (its retry still runs on the first request)
// while stopping every subsequent request from re-burning a useless call.
//
// A var so tests can shrink it.
var openCodeRetryCooldown = 30 * time.Second

var (
	openCodeRetryCooldownMu   sync.Mutex
	openCodeRetryRefusedUntil time.Time
)

func openCodeRetryCoolingDown(now time.Time) bool {
	openCodeRetryCooldownMu.Lock()
	defer openCodeRetryCooldownMu.Unlock()
	return now.Before(openCodeRetryRefusedUntil)
}

func noteOpenCodeRetryRefused(now time.Time) {
	openCodeRetryCooldownMu.Lock()
	defer openCodeRetryCooldownMu.Unlock()
	if until := now.Add(openCodeRetryCooldown); until.After(openCodeRetryRefusedUntil) {
		openCodeRetryRefusedUntil = until
	}
}

func resetOpenCodeRetryCooldownForTest() {
	openCodeRetryCooldownMu.Lock()
	defer openCodeRetryCooldownMu.Unlock()
	openCodeRetryRefusedUntil = time.Time{}
}

// ResetOpenCodeRetryCooldownForTesting clears the refusal-retry cooldown.
//
// Exported for the integration suite, which boots the real router in another
// package and therefore cannot reach the unexported seam. The cooldown is
// process-global, so a test that runs after one which ended on a refused replay
// would otherwise start inside a live window and assert the wrong attempt count.
// Production code must never call this.
func ResetOpenCodeRetryCooldownForTesting() {
	resetOpenCodeRetryCooldownForTest()
}
