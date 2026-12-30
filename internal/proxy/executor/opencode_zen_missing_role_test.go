package executor

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"9router/proxy/internal/proxy"
)

// TestZenChatLaneBodyMissingRoleStatus pins the lane's mapping for a bridged
// Responses request whose input carries a message item with no role: it is a
// client error (400), not the generic 502 the forwarder-error path produces for
// every other conversion failure.
func TestZenChatLaneBodyMissingRoleStatus(t *testing.T) {
	const body = `{"input":[{"type":"message","content":"hi"}]}`

	_, err := zenChatLaneBody([]byte(body))
	if err == nil {
		t.Fatal("err = nil, want a refusal")
	}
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
	if !strings.Contains(err.Error(), "Missing required parameter: 'input[0].role'") {
		t.Errorf("err = %q, want it to name input[0].role", err.Error())
	}
}

// TestZenChatLaneBodyValidRolesConvert is the control: a well-formed Responses
// input is still bridged by the same lane, so the gate rejects roleless items
// only.
func TestZenChatLaneBodyValidRolesConvert(t *testing.T) {
	const body = `{"input":[{"type":"message","role":"user","content":"hi"}]}`

	got, err := zenChatLaneBody([]byte(body))
	if err != nil {
		t.Fatalf("zenChatLaneBody() error = %v, want nil", err)
	}
	if len(got) == 0 {
		t.Error("converted body is empty")
	}
}
