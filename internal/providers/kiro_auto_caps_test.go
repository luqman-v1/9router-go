package providers

import "testing"

func TestKiroAutoCapabilitiesVision(t *testing.T) {
	if caps := GetCapabilitiesForModel("kiro", "auto"); !caps.Vision {
		t.Fatalf("GetCapabilitiesForModel(\"kiro\", \"auto\").Vision = false, want true")
	}
	if caps := GetCapabilitiesForModel(ResolveAlias("kr"), "auto"); !caps.Vision {
		t.Fatalf("GetCapabilitiesForModel(ResolveAlias(\"kr\"), \"auto\").Vision = false, want true")
	}
}
