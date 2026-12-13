package providers

import "testing"

// "auto" is Kiro's router mode, not a catalog model: nothing else resolves it,
// so the table has to carry it or image turns on kiro/auto are stripped.
func TestKiroAutoResolvesVision(t *testing.T) {
	if caps := GetCapabilitiesForModel("kiro", "auto"); !caps.Vision {
		t.Fatalf("kiro/auto Vision = false, want true (%+v)", caps)
	}
}
