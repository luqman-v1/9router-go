package providers

import (
	"fmt"
	"testing"
	"unique"
)

// GetCapabilitiesForModel runs on the request path with client-controlled
// model ids, so a scanner sending distinct ids must not grow capsCache without
// bound. Its sibling tokenLimitsCache already resets wholesale at 20000
// entries; capsCache must hold the same line.
func TestCapsCacheBoundedUnderDistinctModelIDs(t *testing.T) {
	capsCacheMu.Lock()
	saved := capsCache
	capsCache = make(map[unique.Handle[string]]Capabilities)
	capsCacheMu.Unlock()
	t.Cleanup(func() {
		capsCacheMu.Lock()
		capsCache = saved
		capsCacheMu.Unlock()
	})

	for i := 0; i < 30001; i++ {
		GetCapabilitiesForModel("openai", fmt.Sprintf("scan/model-%d", i))
	}

	capsCacheMu.RLock()
	defer capsCacheMu.RUnlock()
	if len(capsCache) > 20000 {
		t.Fatalf("capsCache holds %d entries after 30001 distinct ids, want <= 20000 (tokenLimitsCache cap)", len(capsCache))
	}
}
