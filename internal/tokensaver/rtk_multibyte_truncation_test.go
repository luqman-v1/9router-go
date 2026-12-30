package tokensaver

import (
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

// The char-truncation stage caps at a BYTE count (maxChars), so on multibyte
// input the cut can land inside a UTF-8 sequence — CJK build logs are 3
// bytes/char, so an arbitrary cap splits a rune about two times in three.
// Slicing mid-rune hands json.Marshal an invalid string, which substitutes
// U+FFFD and silently corrupts the tool output the model reads. The companion
// compaction path already measures runes (compact.go, pinned by
// compact_multibyte_panic_test.go); this pins the same boundary on the raw
// truncation path, for both the maxChars cut and the newline cut.
func TestRTKCharTruncationMultibyteRuneBoundary(t *testing.T) {
	tests := []struct {
		name       string
		in         string
		maxChars   int
		wantPrefix string
	}{
		{
			name: "cut lands mid-rune",
			// 30 bytes of 3-byte runes; maxChars=7 falls inside the third 你.
			in:         strings.Repeat("你好", 5),
			maxChars:   7,
			wantPrefix: "你好",
		},
		{
			name: "newline branch resolves the cut",
			// The newline sits at byte 3, past maxChars/2, so the newline
			// branch picks cutIdx=3.
			in:         "abc\n" + strings.Repeat("你好", 5),
			maxChars:   5,
			wantPrefix: "abc",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := CompressTextWithConfig(tc.in, RTKConfig{MaxChars: tc.maxChars})
			if !utf8.ValidString(got) {
				t.Fatalf("truncated CJK output is not valid UTF-8: %q", got)
			}
			if !strings.HasPrefix(got, tc.wantPrefix) {
				t.Errorf("truncated output = %q, want prefix %q", got, tc.wantPrefix)
			}
			if want := "\n... (output truncated at " + strconv.Itoa(tc.maxChars) + " chars)"; !strings.Contains(got, want) {
				t.Errorf("truncation marker missing: %q", got)
			}
		})
	}
}
