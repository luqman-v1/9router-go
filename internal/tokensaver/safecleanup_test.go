package tokensaver

import (
	"strings"
	"testing"

	json "encoding/json/v2"
)

// The safe-cleanup pass must fold nothing when there is nothing to fold: a
// body that is already clean comes back byte-identical and unchanged=false,
// so a provider prompt cache keyed on byte identity keeps hitting.
func TestSafeCleanupNoOpReturnsBytesUntouched(t *testing.T) {
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"hello world"}]}`)
	out, changed := ApplySafeCleanup(body)
	if changed {
		t.Fatalf("a clean body must not be rewritten")
	}
	if string(out) != string(body) {
		t.Fatalf("no-op must return the original bytes, got %s", out)
	}
}

func TestSafeCleanupFoldsBlankRunsAndTrailingWhitespace(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"first line   \n\n\n\n\nsecond\t\nline\n"}]}`)
	out, changed := ApplySafeCleanup(body)
	if !changed {
		t.Fatalf("padded content must be folded")
	}
	var decoded struct {
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	got := decoded.Messages[0].Content
	want := "first line\n\nsecond\nline\n"
	if got != want {
		t.Fatalf("folded content = %q, want %q", got, want)
	}
}

func TestSafeCleanupFoldsWhitespaceOnlyLinesIntoBlankRuns(t *testing.T) {
	// Space-only lines are blank lines: strip-then-merge collapses the run to
	// one blank line (the deliberate divergence from OmniRoute's regex order,
	// recorded in safecleanup.go).
	body := []byte(`{"messages":[{"role":"user","content":"a\n   \n\t\t\nb"}]}`)
	out, changed := ApplySafeCleanup(body)
	if !changed {
		t.Fatalf("whitespace-only lines must count as blank")
	}
	var decoded struct {
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got := decoded.Messages[0].Content; got != "a\n\nb" {
		t.Fatalf("folded content = %q, want %q", got, "a\n\nb")
	}
}

// A fenced code block is byte-identical after the fold: blank runs and
// trailing spaces inside it are code, and a minified-JSON line must not be
// reformatted. Without fence awareness this test fails — the interior is
// collapsed like prose.
func TestSafeCleanupLeavesFencedCodeByteIdentical(t *testing.T) {
	inner := "x=1   \n\n\n\n\n{\"a\":1,\"b\":2}   \n    ```not a close\nkeep   \n"
	content := "prose   \n\n\n\nbefore\n```python\n" + inner + "```\nafter\n\n\n"
	body := []byte(`{"messages":[{"role":"assistant","content":` + jsonString(content) + `}]}`)
	out, changed := ApplySafeCleanup(body)
	if !changed {
		t.Fatalf("prose around the fence must fold")
	}
	var decoded struct {
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	got := decoded.Messages[0].Content
	// The fold touches only the prose: the fence — delimiters, interior blank
	// runs, trailing spaces, the deeper-indented pseudo-close — is verbatim.
	want := "prose\n\nbefore\n" + "```python\n" + inner + "```\nafter\n\n"
	if got != want {
		t.Fatalf("folded content:\n got %q\nwant %q", got, want)
	}
}

// jsonString encodes s as one JSON string value (the tests build request
// bodies by hand, so the encoder owns the escaping).
func jsonString(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// A ~~~ fence protects its interior the same way.
func TestSafeCleanupProtectsTildeFences(t *testing.T) {
	inner := "aligned   \n\n\ncode"
	content := "~~~json\n" + inner + "\n~~~\ntail\n\n\n"
	body := []byte(`{"messages":[{"role":"user","content":` + jsonString(content) + `}]}`)
	out, changed := ApplySafeCleanup(body)
	if !changed {
		t.Fatalf("tail prose must fold")
	}
	var decoded struct {
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	gotContent := decoded.Messages[0].Content
	wantContent := "~~~json\n" + inner + "\n~~~\ntail\n\n"
	if gotContent != wantContent {
		t.Fatalf("folded content:\n got %q\nwant %q", gotContent, wantContent)
	}
}

func TestSafeCleanupDropsLaterDuplicateSystemMessages(t *testing.T) {
	body := []byte(`{"messages":[
		{"role":"system","content":"You are helpful.  \n"},
		{"role":"user","content":"hi"},
		{"role":"assistant","content":"hello"},
		{"role":"system","content":"You are helpful.\n"}
	]}`)
	out, changed := ApplySafeCleanup(body)
	if !changed {
		t.Fatalf("a repeated system prompt must be dropped")
	}
	var decoded struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(decoded.Messages) != 3 {
		t.Fatalf("got %d messages, want 3 (the duplicate dropped)", len(decoded.Messages))
	}
	if role, _ := decoded.Messages[0]["role"].(string); role != "system" {
		t.Fatalf("the first system message must survive")
	}
}

func TestSafeCleanupKeepsDistinctSystemMessages(t *testing.T) {
	body := []byte(`{"messages":[
		{"role":"system","content":"You are helpful."},
		{"role":"system","content":"You are a code reviewer."}
	]}`)
	if _, changed := ApplySafeCleanup(body); changed {
		t.Fatalf("distinct system prompts must survive")
	}
}

// The dedup key is the trimmed first 200 runes: two prompts agreeing there are
// the same framework prefix even when their tails differ.
func TestSafeCleanupDedupKeysOnTrimmedPrefix(t *testing.T) {
	long := strings.Repeat("x", 200)
	body := []byte(`{"messages":[
		{"role":"system","content":"` + long + `TAIL ONE"},
		{"role":"system","content":"  ` + long + `TAIL TWO  "}
	]}`)
	out, changed := ApplySafeCleanup(body)
	if !changed {
		t.Fatalf("prompts sharing the trimmed 200-rune prefix must dedup")
	}
	var decoded struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(decoded.Messages) != 1 {
		t.Fatalf("got %d messages, want 1", len(decoded.Messages))
	}
}

func TestSafeCleanupDedupsDeveloperRole(t *testing.T) {
	body := []byte(`{"messages":[
		{"role":"developer","content":"Follow the tool rules."},
		{"role":"user","content":"hi"},
		{"role":"developer","content":"Follow the tool rules.  "}
	]}`)
	out, changed := ApplySafeCleanup(body)
	if !changed {
		t.Fatalf("a repeated developer prompt must be dropped")
	}
	var decoded struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(decoded.Messages) != 2 {
		t.Fatalf("got %d messages, want 2", len(decoded.Messages))
	}
}

// Tool output is never touched: not folded, not deduped, even when it repeats
// a system prompt byte for byte.
func TestSafeCleanupNeverTouchesToolMessages(t *testing.T) {
	padded := "tool result   \n\n\n\nmore"
	body := []byte(`{"messages":[
		{"role":"system","content":"padded   \n\n\n\n"},
		{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"bash","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"c1","content":` + jsonString(padded) + `},
		{"role":"system","content":"padded"}
	]}`)
	out, changed := ApplySafeCleanup(body)
	if !changed {
		t.Fatalf("the duplicate system prompt must still be dropped")
	}
	var decoded struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(decoded.Messages) != 3 {
		t.Fatalf("got %d messages, want 3 (tool message kept)", len(decoded.Messages))
	}
	if got, _ := decoded.Messages[2]["content"].(string); got != padded {
		t.Fatalf("tool content must be untouched, got %q", got)
	}
}

// Array-shaped content (Claude blocks, Responses parts) passes untouched, and
// the Claude top-level system field is not the pass's business.
func TestSafeCleanupSkipsArrayContentAndTopLevelSystem(t *testing.T) {
	body := []byte(`{
		"system":"padded   \n\n\n\n",
		"messages":[
			{"role":"user","content":[{"type":"text","text":"padded   \n\n\n\n"}]}
		]
	}`)
	if out, changed := ApplySafeCleanup(body); changed {
		t.Fatalf("array content and top-level system must be untouched, got %s", out)
	}
}

func TestSafeCleanupWalksResponsesInput(t *testing.T) {
	body := []byte(`{"input":[
		{"type":"message","role":"system","content":"prefix."},
		{"type":"message","role":"user","content":"padded   \n\n\n\n"},
		{"type":"function_call","call_id":"c1","name":"bash","arguments":"{}"},
		{"type":"function_call_output","call_id":"c1","output":"padded   \n\n\n\n"},
		{"type":"message","role":"system","content":"prefix.  "}
	]}`)
	out, changed := ApplySafeCleanup(body)
	if !changed {
		t.Fatalf("Responses input must be cleaned")
	}
	var decoded struct {
		Input []map[string]any `json:"input"`
	}
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(decoded.Input) != 4 {
		t.Fatalf("got %d items, want 4 (duplicate system dropped)", len(decoded.Input))
	}
	if got, _ := decoded.Input[3]["output"].(string); got != "padded   \n\n\n\n" {
		t.Fatalf("function_call_output must be untouched, got %q", got)
	}
	if got, _ := decoded.Input[1]["content"].(string); got != "padded\n\n" {
		t.Fatalf("user content must be folded, got %q", got)
	}
}

// The pass is deterministic: the same input folds to the same bytes twice, so
// a provider prompt cache still hits on the second turn.
func TestSafeCleanupIsDeterministic(t *testing.T) {
	body := []byte(`{"messages":[
		{"role":"system","content":"sys   \n\n\n\n"},
		{"role":"user","content":"z first   \n\n\n\n"},
		{"role":"assistant","content":"a reply   "},
		{"role":"system","content":"sys"}
	]}`)
	first, changed1 := ApplySafeCleanup(body)
	second, changed2 := ApplySafeCleanup(body)
	if !changed1 || !changed2 {
		t.Fatalf("both runs must report a change")
	}
	if string(first) != string(second) {
		t.Fatalf("fold is not deterministic:\n%s\n%s", first, second)
	}
}

// An unparseable body is left alone: the pass never fails a request.
func TestSafeCleanupPassesGarbageThrough(t *testing.T) {
	for _, body := range [][]byte{
		[]byte(`not json`),
		[]byte(`{"messages":"not an array"}`),
		[]byte(`{"messages":[]}`),
		[]byte(`{"other":1}`),
	} {
		out, changed := ApplySafeCleanup(body)
		if changed || string(out) != string(body) {
			t.Fatalf("garbage body %q must pass through, got changed=%v out=%q", body, changed, out)
		}
	}
}
