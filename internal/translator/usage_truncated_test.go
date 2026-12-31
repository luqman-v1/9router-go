package translator

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

type redactedWrap struct {
	err error
}

func (w redactedWrap) Error() string { return "wrapped error" }
func (w redactedWrap) Unwrap() error { return w.err }

func TestIsTruncatedJSON(t *testing.T) {
	unmarshalErr := func(raw string) error {
		var v any
		return json.Unmarshal([]byte(raw), &v)
	}
	decodeErr := func(raw string) error {
		var v any
		return json.NewDecoder(strings.NewReader(raw)).Decode(&v)
	}

	tests := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "nil error",
			err:  nil,
			want: false,
		},
		{
			name: "bare truncated unmarshal object",
			err:  unmarshalErr(`{"choices":[{"delta":`),
			want: true,
		},
		{
			name: "bare truncated unmarshal string",
			err:  unmarshalErr(`{"content":"unterminated`),
			want: true,
		},
		{
			name: "wrapped truncated unmarshal error",
			err:  fmt.Errorf("decode stream chunk: %w", unmarshalErr(`{"a":`)),
			want: true,
		},
		{
			name: "message-replacing wrapper around truncated unmarshal error",
			err:  redactedWrap{err: unmarshalErr(`{"a":`)},
			want: true,
		},
		{
			name: "message-replacing wrapper around io.ErrUnexpectedEOF",
			err:  redactedWrap{err: io.ErrUnexpectedEOF},
			want: true,
		},
		{
			name: "bare io.ErrUnexpectedEOF",
			err:  io.ErrUnexpectedEOF,
			want: true,
		},
		{
			name: "wrapped io.ErrUnexpectedEOF",
			err:  fmt.Errorf("read frame: %w", io.ErrUnexpectedEOF),
			want: true,
		},
		{
			name: "decoder truncated stream",
			err:  decodeErr(`{"a":`),
			want: true,
		},
		{
			name: "wrapped decoder truncated stream",
			err:  fmt.Errorf("stream decode: %w", decodeErr(`{"a":`)),
			want: true,
		},
		{
			name: "non-truncation syntax error",
			err:  unmarshalErr(`{"a":]}`),
			want: false,
		},
		{
			name: "wrapped non-truncation syntax error",
			err:  fmt.Errorf("decode stream chunk: %w", unmarshalErr(`{"a":]}`)),
			want: false,
		},
		{
			name: "non-JSON error with matching text",
			err:  errors.New("upstream closed with unexpected EOF"),
			want: false,
		},
		{
			name: "non-JSON error with unexpected end of JSON input text",
			err:  errors.New("custom message: unexpected end of JSON input"),
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isTruncatedJSON(tc.err); got != tc.want {
				t.Fatalf("isTruncatedJSON(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
