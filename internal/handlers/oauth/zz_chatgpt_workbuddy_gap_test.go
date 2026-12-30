package oauth

import "testing"

// RED: upstream 91c02d64 adds WorkBuddy to the device-code family
// (state + authUrl, poll by state, code 11217 while pending).
func TestWorkBuddyDeviceFlowSupported(t *testing.T) {
	if !deviceSupported("workbuddy") {
		t.Errorf("deviceSupported(\"workbuddy\") = false, want true (upstream 91c02d64)")
	}
}
