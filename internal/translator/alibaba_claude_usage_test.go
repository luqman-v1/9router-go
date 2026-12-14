package translator

import "testing"

// Alibaba Token Plan and the Alibaba-compatible gateways answer the Claude
// Messages lane with a different usage split than Anthropic's own:
// message_start reports input_tokens as the cache-INCLUSIVE total with no cache
// breakdown, and message_delta reports the NON-CACHED portion beside the cache
// fields. Upstream ports that as mergeUsage's preferNextInput branch
// (decolua/9router dbe446d05) plus canonicalizeUsage in formatDoneLine.
//
// The canonical convention the rest of the gateway stores and bills from is:
// prompt_tokens is cache-INCLUSIVE, cached_tokens and
// cache_creation_input_tokens are the subsets of it. That is exactly the shape
// requestDetailTokens and the usageHistory row carry, so the assertions below
// are the row's numbers, not an intermediate form.

const (
	// alibabaStart is the Alibaba message_start: a total with no breakdown.
	alibabaStart = `{"type":"message_start","message":{"id":"msg_1","usage":{"input_tokens":120,"output_tokens":1}}}`
	// alibabaDelta is the Alibaba message_delta: the non-cached portion (20)
	// beside the cache read (100), and the real output.
	alibabaDelta = `{"type":"message_delta","usage":{"input_tokens":20,"output_tokens":5,"cache_read_input_tokens":100,"cache_creation_input_tokens":0}}`
)

func TestAccumulateClaudeStreamUsage_AlibabaCachePattern(t *testing.T) {
	u := AccumulateClaudeStreamUsage(nil, []byte(alibabaStart))
	u = AccumulateClaudeStreamUsage(u, []byte(alibabaDelta))
	if u == nil {
		t.Fatal("expected usage after the delta")
	}
	// 120 non-cached-and-cached total: the start said it, the delta's parts
	// (20 + 100) sum to it, and the prompt must not be folded twice.
	if u.PromptTokens != 120 {
		t.Errorf("PromptTokens = %d, want 120 (the cache-inclusive total, not 120 + 100)", u.PromptTokens)
	}
	// The cache read must survive: without it every cached token is billed at
	// the full input rate and the row charts a zero cache hit rate.
	if u.CachedTokens != 100 {
		t.Errorf("CachedTokens = %d, want 100", u.CachedTokens)
	}
	if got := u.GetCachedTokens(); got != 100 {
		t.Errorf("GetCachedTokens() = %d, want 100", got)
	}
	if u.CompletionTokens != 5 {
		t.Errorf("CompletionTokens = %d, want 5", u.CompletionTokens)
	}
	// The row's total_tokens is computed from these two, so pin the sum too.
	if u.PromptTokens+u.CompletionTokens != 125 {
		t.Errorf("total = %d, want 125", u.PromptTokens+u.CompletionTokens)
	}
}

// TestAccumulateClaudeStreamUsage_AlibabaCacheWrite pins the same rule when the
// delta's breakdown carries a cache WRITE: the write must be adopted beside the
// read and stay inside the prompt total.
func TestAccumulateClaudeStreamUsage_AlibabaCacheWrite(t *testing.T) {
	start := `{"type":"message_start","message":{"usage":{"input_tokens":80,"output_tokens":1}}}`
	delta := `{"type":"message_delta","usage":{"input_tokens":30,"output_tokens":7,"cache_read_input_tokens":50,"cache_creation_input_tokens":10}}`
	u := AccumulateClaudeStreamUsage(nil, []byte(start))
	u = AccumulateClaudeStreamUsage(u, []byte(delta))
	if u == nil {
		t.Fatal("expected usage after the delta")
	}
	if u.PromptTokens != 90 {
		t.Errorf("PromptTokens = %d, want 90 (30 + 50 + 10)", u.PromptTokens)
	}
	if u.CachedTokens != 50 || u.CacheCreationInputTokens != 10 {
		t.Errorf("cache = %d/%d, want 50/10", u.CachedTokens, u.CacheCreationInputTokens)
	}
	if u.CompletionTokens != 7 {
		t.Errorf("CompletionTokens = %d, want 7", u.CompletionTokens)
	}
}

// TestAccumulateClaudeStreamUsage_AnthropicSplitUnchanged is the regression
// guard: a provider that reports the breakdown at message_start (Anthropic's
// own wire, and every other Claude-compatible gateway) must keep the start's
// cache counts and its cache-exclusive input folded once.
func TestAccumulateClaudeStreamUsage_AnthropicSplitUnchanged(t *testing.T) {
	start := `{"type":"message_start","message":{"usage":{"input_tokens":100,"output_tokens":1,"cache_read_input_tokens":200,"cache_creation_input_tokens":30}}}`
	u := AccumulateClaudeStreamUsage(nil, []byte(start))
	u = AccumulateClaudeStreamUsage(u, []byte(`{"type":"message_delta","usage":{"output_tokens":50}}`))
	if u == nil {
		t.Fatal("expected usage after the delta")
	}
	if u.PromptTokens != 330 {
		t.Errorf("PromptTokens = %d, want 330 (100 + 200 + 30)", u.PromptTokens)
	}
	if u.CachedTokens != 200 || u.CacheCreationInputTokens != 30 {
		t.Errorf("cache = %d/%d, want 200/30", u.CachedTokens, u.CacheCreationInputTokens)
	}
	if u.CompletionTokens != 50 {
		t.Errorf("CompletionTokens = %d, want 50", u.CompletionTokens)
	}
}

// TestAccumulateClaudeStreamUsage_AlibabaIdempotent pins that a repeated or
// duplicated delta — a provider that re-emits usage on the final frame — lands
// on the same numbers rather than folding the cache a second time.
func TestAccumulateClaudeStreamUsage_AlibabaIdempotent(t *testing.T) {
	u := AccumulateClaudeStreamUsage(nil, []byte(alibabaStart))
	u = AccumulateClaudeStreamUsage(u, []byte(alibabaDelta))
	again := AccumulateClaudeStreamUsage(u, []byte(alibabaDelta))
	if again.PromptTokens != u.PromptTokens || again.CachedTokens != u.CachedTokens ||
		again.CacheCreationInputTokens != u.CacheCreationInputTokens || again.CompletionTokens != u.CompletionTokens {
		t.Errorf("repeated delta changed the usage: first %#v, then %#v", u, again)
	}
	if again.PromptTokens != 120 || again.CachedTokens != 100 {
		t.Errorf("after the repeat: prompt/cached = %d/%d, want 120/100", again.PromptTokens, again.CachedTokens)
	}
}

// TestAccumulateClaudeStreamUsage_DeltaPartsExceedStartTotal pins the floor the
// rule keeps: a delta whose parts describe a larger prompt than the start's
// total wins, because the max-merge is what stops a truncated message_start
// from under-reporting the bill.
func TestAccumulateClaudeStreamUsage_DeltaPartsExceedStartTotal(t *testing.T) {
	start := `{"type":"message_start","message":{"usage":{"input_tokens":10,"output_tokens":1}}}`
	delta := `{"type":"message_delta","usage":{"input_tokens":400,"output_tokens":5,"cache_read_input_tokens":300,"cache_creation_input_tokens":0}}`
	u := AccumulateClaudeStreamUsage(nil, []byte(start))
	u = AccumulateClaudeStreamUsage(u, []byte(delta))
	if u.PromptTokens != 700 {
		t.Errorf("PromptTokens = %d, want 700 (400 + 300)", u.PromptTokens)
	}
	if u.CachedTokens != 300 || u.CompletionTokens != 5 {
		t.Errorf("cached/completion = %d/%d, want 300/5", u.CachedTokens, u.CompletionTokens)
	}
}

// TestParseResponseUsage_AlibabaDelta pins the accounting path the QwenCloud
// Claude lane actually takes: the relay forwards the Messages stream untouched,
// so the delta's own usage object is what the gateway stores and bills from
// (forwardResponse.go's passthrough branch reads ParseResponseUsage first).
// The canonical row shape is the one requestDetailTokens marshals.
func TestParseResponseUsage_AlibabaDelta(t *testing.T) {
	u := ParseResponseUsage([]byte(alibabaDelta))
	if u == nil {
		t.Fatal("expected parsed usage")
	}
	if u.PromptTokens != 120 {
		t.Errorf("PromptTokens = %d, want 120 (the non-cached 20 plus the 100 cache read)", u.PromptTokens)
	}
	if u.CachedTokens != 100 {
		t.Errorf("CachedTokens = %d, want 100", u.CachedTokens)
	}
	if u.CompletionTokens != 5 {
		t.Errorf("CompletionTokens = %d, want 5", u.CompletionTokens)
	}
	// The message_start of the same stream is the total on its own, nested
	// under "message" the way Anthropic nests it: ParseResponseUsage declines
	// it and the accumulator takes it, so the two paths cover one stream
	// without either double-counting.
	if start := ParseResponseUsage([]byte(alibabaStart)); start != nil {
		t.Errorf("start usage = %#v, want ParseResponseUsage to decline it (no top-level usage key)", start)
	}
	if start := AccumulateClaudeStreamUsage(nil, []byte(alibabaStart)); start == nil || start.PromptTokens != 120 || start.CachedTokens != 0 {
		t.Errorf("start usage = %#v, want prompt 120 with no cache", start)
	}
}

// TestAccumulateClaudeStreamUsage_DeltaWithoutBreakdownKeepsTotal pins the
// other side of the guard: a delta that reports only the output leaves the
// start's total alone, so a provider that never states a cache breakdown is
// not talked into one.
func TestAccumulateClaudeStreamUsage_DeltaWithoutBreakdownKeepsTotal(t *testing.T) {
	u := AccumulateClaudeStreamUsage(nil, []byte(alibabaStart))
	u = AccumulateClaudeStreamUsage(u, []byte(`{"type":"message_delta","usage":{"input_tokens":20,"output_tokens":5}}`))
	if u.PromptTokens != 120 || u.CachedTokens != 0 || u.CompletionTokens != 5 {
		t.Errorf("prompt/cached/completion = %d/%d/%d, want 120/0/5", u.PromptTokens, u.CachedTokens, u.CompletionTokens)
	}
}
