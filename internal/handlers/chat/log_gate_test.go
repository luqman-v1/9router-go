package chat

import (
	"testing"

	"9router/proxy/internal/log"
)

// TestInfoEnabledFollowsTheLevel pins the gate the usage line now uses, so a
// caller cannot be left building key-values for a line that never emits.
func TestInfoEnabledFollowsTheLevel(t *testing.T) {
	restore := log.GetLevel()
	defer log.SetLevel(restore)

	log.SetLevel(log.LevelError)
	if log.InfoEnabled() {
		t.Errorf("InfoEnabled() = true at LevelError, want false")
	}
	log.SetLevel(log.LevelInfo)
	if !log.InfoEnabled() {
		t.Errorf("InfoEnabled() = false at LevelInfo, want true")
	}
	log.SetLevel(log.LevelError)
}
