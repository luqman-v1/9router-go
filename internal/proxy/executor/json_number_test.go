package executor

import (
	json "encoding/json/v2"
	"testing"
)

// jsonNumber reads all three spellings an upstream JSON number can arrive in:
// float64 for a decimal, int/int64 for an integer (this harness's v2 decoder),
// and a string-shaped number is not a number. A float64-only read dropped
// integer-shaped values outright — token counts, output_index, statusCode,
// quota figures — because the wire shape is identical either way.
func TestJSONNumberReadsBothJSONNumberShapes(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want float64
	}{
		{"decimal", `1.5`, 1.5},
		{"integer", `2`, 2},
		{"zero", `0`, 0},
		{"large", `9007199254740993`, 9007199254740993},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var v any
			if err := json.Unmarshal([]byte(tc.raw), &v); err != nil {
				t.Fatalf("unmarshal %s: %v", tc.raw, err)
			}
			got, ok := jsonNumber(v)
			if !ok {
				t.Fatalf("jsonNumber(%s) missed the value (%T)", tc.raw, v)
			}
			if got != tc.want {
				t.Errorf("jsonNumber(%s) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
	for _, raw := range []string{`"2"`, `null`, `true`, `[1]`, `{"a":1}`} {
		var v any
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			t.Fatalf("unmarshal %s: %v", raw, err)
		}
		if got, ok := jsonNumber(v); ok {
			t.Errorf("jsonNumber(%s) = %v, want the miss it had", raw, got)
		}
	}
}
