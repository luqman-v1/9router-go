package tokensaver

// RTKCategoryCount is one filter's savings over the tool outputs of a request:
// how many outputs the filter compressed, and how many estimated tokens that
// saved. CompressedOutputs doubles as the filter's hit count, because an
// output is only counted once a filter actually shortened it.
type RTKCategoryCount struct {
	Count             int64 `json:"count"`
	TokensSaved       int64 `json:"tokensSaved"`
	CompressedOutputs int64 `json:"compressedOutputs"`
}

// RTKCategoryCounts sums RTK savings per filter for one request. It is the
// per-filter half of the persisted compression stats: the totals live on the
// compression analytics row, these counters say which filters earned them.
type RTKCategoryCounts map[string]RTKCategoryCount

// Add records one compressed output for filter. A map that was never written
// to is allocated here, so a caller can hand over a nil-valued pointer.
func (c *RTKCategoryCounts) Add(filter string, savedTokens int) {
	if *c == nil {
		*c = make(RTKCategoryCounts)
	}
	entry := (*c)[filter]
	entry.Count++
	entry.CompressedOutputs++
	entry.TokensSaved += int64(savedTokens)
	(*c)[filter] = entry
}

// Merge folds other into c.
func (c *RTKCategoryCounts) Merge(other RTKCategoryCounts) {
	if len(other) == 0 {
		return
	}
	if *c == nil {
		*c = make(RTKCategoryCounts, len(other))
	}
	for filter, entry := range other {
		cur := (*c)[filter]
		cur.Count += entry.Count
		cur.CompressedOutputs += entry.CompressedOutputs
		cur.TokensSaved += entry.TokensSaved
		(*c)[filter] = cur
	}
}
