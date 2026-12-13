package executor

import (
	"errors"
	"net/http"
	"testing"

	"9router/proxy/internal/proxy"
)

// TestZenChatLaneBodyAllowedToolsStatus pins the lane's fail-closed mapping: a
// Responses allowed_tools choice that admits no declared tool is a client error
// (400), not the generic 502 the forwarder-error path produces for every other
// conversion failure.
func TestZenChatLaneBodyAllowedToolsStatus(t *testing.T) {
	const body = `{"input":"hi","tools":[{"type":"function","name":"get_weather","parameters":{"type":"object"}}],"tool_choice":{"type":"allowed_tools","mode":"auto","tools":[]}}`

	_, err := zenChatLaneBody([]byte(body))
	if err == nil {
		t.Fatal("err = nil, want a fail-closed error")
	}
	// The lane wraps the sentinel in a 400 UpstreamError, so errors.As finds the
	// status through the wrap; the status is the contract the client sees.
	var ue *proxy.UpstreamError
	if !errors.As(err, &ue) {
		t.Fatalf("err = %v (%T), want *proxy.UpstreamError", err, err)
	}
	if ue.StatusCode != http.StatusBadRequest {
		t.Errorf("StatusCode = %d, want 400", ue.StatusCode)
	}
	// A client error must never cool an account: the credential was not used.
	if !ue.Local {
		t.Error("Local = false, want true for a locally produced refusal")
	}
}
