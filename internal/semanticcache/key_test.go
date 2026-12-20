package semanticcache

import (
	json "encoding/json/v2"
	"testing"
	"time"

	"9router/proxy/internal/translator"
)

func imageOnlyRequest(url string) *translator.OpenAIRequest {
	return &translator.OpenAIRequest{
		Model: "gpt-4o",
		Messages: []translator.OpenAIMessage{
			{Role: "user", Content: []translator.OpenAIContentBlock{
				{Type: "image_url", ImageUrl: &translator.OpenAIImageUrl{URL: url}},
			}},
		},
	}
}

// Two multimodal requests that differ only in their image bytes must not share
// a cache key: hashing text alone writes role + separator and no payload, so
// every image-only prompt collapsed onto one entry and served another user's
// image response.
func TestBuildCacheKey_SeparatesNonTextContent(t *testing.T) {
	a := BuildCacheKey("", imageOnlyRequest("data:image/png;base64,AAAAAAAA"), nil, "")
	b := BuildCacheKey("", imageOnlyRequest("data:image/png;base64,BBBBBBBB"), nil, "")

	if a == b {
		t.Fatal("different image payloads produced the same cache key")
	}
	if a != BuildCacheKey("", imageOnlyRequest("data:image/png;base64,AAAAAAAA"), nil, "") {
		t.Fatal("cache key is not deterministic for identical input")
	}
}

func TestBuildCacheKey_SeparatesFilePayloads(t *testing.T) {
	withFile := func(data string) *translator.OpenAIRequest {
		return &translator.OpenAIRequest{
			Model: "gpt-4o",
			Messages: []translator.OpenAIMessage{
				{Role: "user", Content: []translator.OpenAIContentBlock{
					{Type: "file", File: &translator.OpenAIFile{FileData: data}},
				}},
			},
		}
	}

	if BuildCacheKey("", withFile("AAA"), nil, "") == BuildCacheKey("", withFile("BBB"), nil, "") {
		t.Fatal("different file payloads produced the same cache key")
	}
}

// The generic []any content path carries the same payloads as the typed one,
// and is what an unmarshalled request body actually looks like.
func TestBuildCacheKey_SeparatesUntypedImagePayloads(t *testing.T) {
	build := func(url string) *translator.OpenAIRequest {
		return &translator.OpenAIRequest{
			Model: "gpt-4o",
			Messages: []translator.OpenAIMessage{
				{Role: "user", Content: []any{
					map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}},
				}},
			},
		}
	}

	if BuildCacheKey("", build("data:image/png;base64,AAAAAAAA"), nil, "") == BuildCacheKey("", build("data:image/png;base64,BBBBBBBB"), nil, "") {
		t.Fatal("untyped content: different image payloads produced the same cache key")
	}
}

// A parameter that changes the answer must change the key. Two requests whose
// prompts are byte-identical but that pin different max_tokens cannot share a
// cached body: the second caller would silently receive the first one's shorter
// completion.
func TestBuildCacheKey_SeparatesResponseShapingParameters(t *testing.T) {
	base := func() *translator.OpenAIRequest {
		return &translator.OpenAIRequest{
			Model:    "gpt-4o",
			Messages: []translator.OpenAIMessage{{Role: "user", Content: "hello"}},
		}
	}
	withInt := func(v int) *translator.OpenAIRequest {
		r := base()
		r.MaxTokens = &v
		return r
	}

	tests := []struct {
		name string
		a, b *translator.OpenAIRequest
	}{
		{"max_tokens differs", withInt(16), withInt(4096)},
		{"max_tokens set versus omitted", withInt(16), base()},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if BuildCacheKey("", tt.a, nil, "") == BuildCacheKey("", tt.b, nil, "") {
				t.Fatal("requests that produce different completions share a cache key")
			}
		})
	}

	maxCompletion := func(v int) *translator.OpenAIRequest {
		r := base()
		r.MaxCompletionTokens = &v
		return r
	}
	if BuildCacheKey("", maxCompletion(16), nil, "") == BuildCacheKey("", maxCompletion(4096), nil, "") {
		t.Error("max_completion_tokens does not reach the cache key")
	}

	effort := func(e string) *translator.OpenAIRequest {
		r := base()
		r.ReasoningEffort = e
		return r
	}
	if BuildCacheKey("", effort("low"), nil, "") == BuildCacheKey("", effort("high"), nil, "") {
		t.Error("reasoning_effort does not reach the cache key")
	}

	parallel := func(v bool) *translator.OpenAIRequest {
		r := base()
		r.ParallelToolCalls = &v
		return r
	}
	if BuildCacheKey("", parallel(true), nil, "") == BuildCacheKey("", parallel(false), nil, "") {
		t.Error("parallel_tool_calls does not reach the cache key")
	}

	// A request that changes nothing must keep producing the same key, or the
	// cache would never hit.
	stable := BuildCacheKey("", base(), nil, "")
	for range 10 {
		if BuildCacheKey("", base(), nil, "") != stable {
			t.Error("cache key is not stable for identical requests")
			break
		}
	}
}

// top_p and stop change the sampled answer exactly like temperature and
// max_tokens do, so a cache key that omits them serves one caller a body
// produced under another caller's sampling policy.
func TestBuildCacheKey_SeparatesTopPAndStop(t *testing.T) {
	base := func() *translator.OpenAIRequest {
		return &translator.OpenAIRequest{
			Model:    "gpt-4o",
			Messages: []translator.OpenAIMessage{{Role: "user", Content: "hello"}},
		}
	}
	withTopP := func(v float64) *translator.OpenAIRequest {
		r := base()
		r.TopP = &v
		return r
	}
	withStop := func(v any) *translator.OpenAIRequest {
		r := base()
		r.Stop = v
		return r
	}

	if BuildCacheKey("", withTopP(0.9), nil, "") == BuildCacheKey("", withTopP(1.0), nil, "") {
		t.Error("top_p does not reach the cache key")
	}
	if BuildCacheKey("", base(), nil, "") == BuildCacheKey("", withTopP(0), nil, "") {
		t.Error("an absent top_p shares the cache key with an explicit zero")
	}
	if BuildCacheKey("", withStop("END"), nil, "") == BuildCacheKey("", withStop("STOP"), nil, "") {
		t.Error("stop does not reach the cache key")
	}
	if BuildCacheKey("", withStop([]any{"END"}), nil, "") == BuildCacheKey("", withStop([]any{"STOP"}), nil, "") {
		t.Error("a stop sequence list does not reach the cache key")
	}
}

// TTL expiry is evaluated in SQL as a string comparison on storedAt. Plain
// RFC3339 truncates to whole seconds, so a row written in the same second as the
// cutoff compares equal, never sorts before it, and is never deleted — the
// janitor ran while the expired row stayed on disk forever.
func TestStoredAtFormat_SecondPrecisionWouldNeverExpire(t *testing.T) {
	old := time.Now().Add(-50 * time.Millisecond)
	const ttl = 20 * time.Millisecond

	// The bug this guards: second-precision truncation collapses both stamps
	// onto the same string, so `storedAt < cutoff` is false.
	coarseStored := old.UTC().Format(time.RFC3339)
	coarseCutoff := time.Now().Add(-ttl).UTC().Format(time.RFC3339)
	if coarseStored < coarseCutoff {
		t.Skip("wall clock advanced across a second boundary; the coarse case is unobservable here")
	}

	// The shipped format must separate them.
	stored := formatStoredAt(old)
	cutoff := formatStoredAt(time.Now().Add(-ttl))
	if !(stored < cutoff) {
		t.Fatalf("expired entry not pruned: storedAt=%q cutoff=%q", stored, cutoff)
	}
}

func TestParseStoredAt_ReadsBothFormats(t *testing.T) {
	want := time.Date(2026, 10, 7, 15, 4, 5, 123456789, time.UTC)

	got, ok := parseStoredAt(formatStoredAt(want))
	if !ok {
		t.Fatal("fixed-width format did not parse")
	}
	if !got.Equal(want) {
		t.Fatalf("round trip = %s, want %s", got, want)
	}

	// Rows written by older builds are second-precision RFC3339 and must still
	// load, or a restart silently empties the cache.
	legacy, ok := parseStoredAt("2026-10-07T15:04:05Z")
	if !ok {
		t.Fatal("legacy second-precision value did not parse")
	}
	if !legacy.Equal(want.Truncate(time.Second)) {
		t.Fatalf("legacy parse = %s, want %s", legacy, want.Truncate(time.Second))
	}

	if _, ok := parseStoredAt("not a timestamp"); ok {
		t.Fatal("expected a garbage storedAt to be rejected")
	}
}

// The provider-routing steer is a 9router-go client hint that decides which
// providers may answer, so it must reach the semantic key too: without it a
// request steered away from a provider would be answered by that provider's
// stored response.
func TestBuildCacheKeySeparatesSteer(t *testing.T) {
	req := &translator.OpenAIRequest{
		Model:    "gpt-4o",
		Messages: []translator.OpenAIMessage{{Role: "user", Content: "hello"}},
	}
	plain := BuildCacheKey("", req, nil, "")
	ignoreDeepseek := BuildCacheKey("", req, []byte(`{"ignore":["deepseek"]}`), "")
	ignoreGroq := BuildCacheKey("", req, []byte(`{"ignore":["groq"]}`), "")

	if plain == ignoreDeepseek || plain == ignoreGroq {
		t.Error("a steered request shares its semantic key with the unsteered one")
	}
	if ignoreDeepseek == ignoreGroq {
		t.Error("two different steers produced the same semantic key")
	}
	if BuildCacheKey("", req, nil, "") != plain {
		t.Error("semantic key is not deterministic for a nil steer")
	}
}

// A namespace header segments the semantic key per caller on top of session
// scoping; an empty namespace keeps the historical key byte-identical.
func TestBuildCacheKeySeparatesNamespace(t *testing.T) {
	req := &translator.OpenAIRequest{
		Model:    "gpt-4o",
		Messages: []translator.OpenAIMessage{{Role: "user", Content: "hello"}},
	}
	nsA := BuildCacheKey("", req, nil, "tenant-123")
	nsB := BuildCacheKey("", req, nil, "tenant-456")
	plain := BuildCacheKey("", req, nil, "")

	if nsA == nsB {
		t.Error("two namespaces share one semantic key")
	}
	if nsA == plain {
		t.Error("a namespaced request shares its key with the unnamespaced one")
	}
	if BuildCacheKey("", req, nil, "") != plain {
		t.Error("semantic key is not stable for an empty namespace")
	}
}

// Content is free text that routinely contains newlines, so bare separators
// let one message read as two: [system "a", user "b"] hashed to the same
// stream as [system "a\nuser:b"] and served one conversation's body to the
// other. Length framing must make every segment self-delimiting.
func TestBuildCacheKey_FramesVariableLengthSegments(t *testing.T) {
	two := &translator.OpenAIRequest{
		Model: "gpt-4o",
		Messages: []translator.OpenAIMessage{
			{Role: "system", Content: "a"},
			{Role: "user", Content: "b"},
		},
	}
	one := &translator.OpenAIRequest{
		Model: "gpt-4o",
		Messages: []translator.OpenAIMessage{
			{Role: "system", Content: "a\nuser:b"},
		},
	}
	if BuildCacheKey("", two, nil, "") == BuildCacheKey("", one, nil, "") {
		t.Error("a single message embedding role prefixes shares the key with the two-message conversation it mimics")
	}

	withReasoning := &translator.OpenAIRequest{
		Model: "gpt-4o",
		Messages: []translator.OpenAIMessage{
			{Role: "user", ReasoningContent: "r", Content: "b"},
		},
	}
	embedded := &translator.OpenAIRequest{
		Model: "gpt-4o",
		Messages: []translator.OpenAIMessage{
			{Role: "user", Content: "reasoning:r\nb"},
		},
	}
	if BuildCacheKey("", withReasoning, nil, "") == BuildCacheKey("", embedded, nil, "") {
		t.Error("an embedded reasoning: sub-label shares the key with a real reasoning field")
	}
}

// response_format and n shape the completion while leaving the prompt bytes
// identical, so the key must fold them: a json_object request must not be
// served the plain-text body cached for its field-less twin. Both ride real
// wire bodies — the vendor shape of response_format varies — so the requests
// are decoded, not built by hand.
func TestBuildCacheKey_SeparatesResponseFormatAndCount(t *testing.T) {
	decode := func(body string) *translator.OpenAIRequest {
		t.Helper()
		var req translator.OpenAIRequest
		if err := json.Unmarshal([]byte(body), &req); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		return &req
	}
	const head = `{"model":"gpt-4o","messages":[{"role":"user","content":"hello"}]`

	plain := decode(head + "}")
	withFormat := decode(head + `,"response_format":{"type":"json_object"}}`)
	withN := decode(head + `,"n":3}`)

	if BuildCacheKey("", plain, nil, "") == BuildCacheKey("", withFormat, nil, "") {
		t.Error("a response_format request shares the cache key with a plain one")
	}
	if BuildCacheKey("", plain, nil, "") == BuildCacheKey("", withN, nil, "") {
		t.Error("an n=3 request shares the cache key with a plain one")
	}
}
