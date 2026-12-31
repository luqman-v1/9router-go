package translator

import (
	"errors"
	"fmt"
	"io"
	"testing"

	jsonv2 "encoding/json/v2"
)

// v2TruncationErr runs the real decoder on a truncated payload, the same way
// the stream rejoin path receives its error.
func v2TruncationErr(t *testing.T, in string) error {
	t.Helper()
	var chunk map[string]any
	err := jsonv2.Unmarshal([]byte(in), &chunk)
	if err == nil {
		t.Fatalf("input %q parsed, want a truncation error", in)
	}
	return err
}

// isTruncatedJSON must decide on the error's identity, not its text: the
// rejoin path wraps the decoder error before classification could ever see
// it, and every v2 truncation shape unwraps to io.ErrUnexpectedEOF.
func TestIsTruncatedJSON(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"truncated object", v2TruncationErr(t, `{"id":"x","choices":[{"delta":`), true},
		{"truncated string", v2TruncationErr(t, `{"id":"x","ch`), true},
		{"truncated number", v2TruncationErr(t, `{"usage":{"total_tokens":12`), true},
		{"empty input", v2TruncationErr(t, ``), true},
		{"io unexpected EOF", io.ErrUnexpectedEOF, true},
		{"wrapped truncation", fmt.Errorf("unmarshal stream chunk: %w", v2TruncationErr(t, `{"id":"x","choices":[{"delta":`)), true},
		{"non-truncation syntax", v2TruncationErr(t, `{"id":"x" bad`), false},
		{"plain error", errors.New("boom"), false},
	}
	for _, tt := range cases {
		if got := isTruncatedJSON(tt.err); got != tt.want {
			t.Errorf("%s: isTruncatedJSON = %v, want %v", tt.name, got, tt.want)
		}
	}
}
