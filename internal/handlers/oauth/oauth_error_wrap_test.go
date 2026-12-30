package oauth

import (
	"encoding/base64"
	"errors"
	"testing"
)

// OAuth decode and decrypt failures must keep the cause. String formatting with
// %v hides the type, so callers cannot inspect or classify the failure.
func TestOAuthDecodeErrorsWrapCause(t *testing.T) {
	_, err := mimoDecryptCallback("mimo-x25519:!!!", "u")
	if err == nil {
		t.Fatal("mimoDecryptCallback accepted invalid base64")
	}
	var corrupt base64.CorruptInputError
	if !errors.As(err, &corrupt) {
		t.Errorf("mimo verifier error = %v, want a wrapped base64.CorruptInputError", err)
	}
}
