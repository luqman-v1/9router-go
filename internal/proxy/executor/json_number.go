package executor

// jsonNumber reads a JSON number out of an any-decoded value.
//
// encoding/json/v2 decodes an integer JSON number as int/int64 and a decimal
// one as float64, so a float64-only type assertion silently drops every
// integer-shaped upstream value: token counts, output_index, statusCode,
// quota figures. The byte shape on the wire is identical either way — the
// upstream is free to send 1 rather than 1.0 — which is why this reads all
// three spellings instead of asserting one.
func jsonNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	}
	return 0, false
}
