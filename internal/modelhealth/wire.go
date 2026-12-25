package modelhealth

import (
	"sync"
)

var (
	loopMu sync.RWMutex
	loop   *Loop
)

// PublishLoop records the running loop so the dashboard handler can report
// operator actions to it. Called once at boot, after the loop is built.
func PublishLoop(l *Loop) {
	loopMu.Lock()
	defer loopMu.Unlock()
	loop = l
}

// ActiveLoop returns the running loop, or nil when the feature was never
// started (a test boot, or a process built without the scheduler).
func ActiveLoop() *Loop {
	loopMu.RLock()
	defer loopMu.RUnlock()
	return loop
}

// ResetLoopForTest forgets the published loop so a test that boots the app and
// stops it does not leave a stopped loop behind for the next test to record
// actions against.
func ResetLoopForTest() {
	loopMu.Lock()
	defer loopMu.Unlock()
	loop = nil
}
