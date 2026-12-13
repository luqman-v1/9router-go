package executor

// Small readers over a decoded JSON value. Zed's own replies are free-form
// maps, so the aggregation code needs a tolerant way to pull a string, a
// number or a list out of one.

func zedAsString(v any) string {
	s, _ := v.(string)
	return s
}

func zedAsInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	default:
		return 0
	}
}

func zedAsSlice(v any) []any {
	s, _ := v.([]any)
	return s
}
