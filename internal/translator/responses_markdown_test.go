package translator

import (
	"reflect"
	"strings"
	"testing"
)

// collectTextDeltas replays content chunks through the streaming translator and
// returns every response.output_text.delta in order plus the final
// output_text.done text.
func collectTextDeltas(t *testing.T, chunks []string) (deltas []string, done string) {
	t.Helper()
	s := respState()
	for _, c := range chunks {
		events := TranslateOpenAIToResponses(&OpenAIChunk{
			Choices: []OpenAIChoice{{Delta: OpenAIDelta{Content: c}}},
		}, s)
		for _, ev := range events {
			if ev.Event == "response.output_text.delta" {
				deltas = append(deltas, ev.Data["delta"].(string))
			}
		}
	}
	events := FlushResponses(s)
	for _, ev := range events {
		if ev.Event == "response.output_text.delta" {
			deltas = append(deltas, ev.Data["delta"].(string))
		}
		if ev.Event == "response.output_text.done" {
			done = ev.Data["text"].(string)
		}
	}
	return deltas, done
}

// A Markdown opener split across two chunks must be emitted in one piece: no
// single text_delta may carry a partial opener, and the concatenation equals
// the full text. Without hold-back the first chunk emits a bare "see `" (or
// "a **") as its own delta, which is the regression this pins.
func TestHoldMarkdownBoundary_SplitMarkersAreNeverPartialDeltas(t *testing.T) {
	tests := []struct {
		name       string
		chunks     []string
		wantConcat string
		badDelta   string // a partial opener that must not appear as a whole delta
	}{
		{
			name:       "split inline code opener",
			chunks:     []string{"see `", "code` here"},
			wantConcat: "see `code` here",
			badDelta:   "see `",
		},
		{
			name:       "split bold opener",
			chunks:     []string{"a **", "bold** b"},
			wantConcat: "a **bold** b",
			badDelta:   "a **",
		},
		{
			// The fence delimiter and the start of its info string arrive
			// together; the rest of the info string is the next chunk. The
			// partial info string must be held so "```go" is one delta.
			name:       "split triple fence info string",
			chunks:     []string{"before\n```g", "o\nx := 1\n```\nafter"},
			wantConcat: "before\n```go\nx := 1\n```\nafter",
			badDelta:   "before\n```g",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			deltas, done := collectTextDeltas(t, tt.chunks)
			joined := strings.Join(deltas, "")
			if joined != tt.wantConcat {
				t.Errorf("concatenated deltas = %q, want %q", joined, tt.wantConcat)
			}
			if done != tt.wantConcat {
				t.Errorf("output_text.done text = %q, want %q", done, tt.wantConcat)
			}
			for _, d := range deltas {
				if d == tt.badDelta {
					t.Errorf("a partial opener was emitted as its own delta: %q", d)
				}
			}
		})
	}
}

// A plain "```" closing fence is emitted as its own delta, not held, so it is
// not glued to the following chunk; a trailing marker with no following chunk
// is flushed whole. Asserting deltas[0] == "```" is the regression guard: a
// cap that holds a 3-backtick run (maxMarkdownHold < 3) fails here.
func TestHoldMarkdownBoundary_ClosingFenceAndTrailingFlush(t *testing.T) {
	deltas, done := collectTextDeltas(t, []string{"```", "plain text"})
	if len(deltas) == 0 || deltas[0] != "```" {
		t.Fatalf("closing fence: deltas[0] = %q, want %q (a 3-backtick run must be emitted, not held)", deltas, "```")
	}
	if joined := strings.Join(deltas, ""); joined != "```plain text" || done != "```plain text" {
		t.Errorf("closing fence: deltas=%q done=%q, want %q", deltas, done, "```plain text")
	}

	deltas, done = collectTextDeltas(t, []string{"done **"})
	if joined := strings.Join(deltas, ""); joined != "done **" || done != "done **" {
		t.Errorf("trailing marker: deltas=%q done=%q, want %q", deltas, done, "done **")
	}
}

// A fence-info opener split as "before\n```g" + "o\n..." must hold "```g"
// intact: no delta may be a bare "`" or "“" fragment of the fence delimiter.
func TestHoldMarkdownBoundary_FenceInfoHeldIntact(t *testing.T) {
	deltas, done := collectTextDeltas(t, []string{"before\n```g", "o\nx := 1\n```\nafter"})
	for _, d := range deltas {
		if d == "`" || d == "``" {
			t.Errorf("fence delimiter split into a partial delta: %q (deltas=%q)", d, deltas)
		}
	}
	want := "before\n```go\nx := 1\n```\nafter"
	if joined := strings.Join(deltas, ""); joined != want || done != want {
		t.Errorf("fence-info: deltas=%q done=%q, want %q", deltas, done, want)
	}
}

// A plain answer with no Markdown opener is passed through unchanged.
func TestHoldMarkdownBoundary_PlainTextUnchanged(t *testing.T) {
	deltas, done := collectTextDeltas(t, []string{"hello ", "world"})
	if joined := strings.Join(deltas, ""); joined != "hello world" || done != "hello world" {
		t.Errorf("deltas=%q done=%q, want %q", deltas, done, "hello world")
	}
}

// A fence-info run longer than maxMarkdownHold is emitted whole rather than
// held, so no broken half-fence is buffered and the hold cannot grow unbounded.
func TestHoldMarkdownBoundary_FenceInfoCapEmitsWhole(t *testing.T) {
	long := "```" + strings.Repeat("x", maxMarkdownHold*4)
	emit, hold := holdMarkdownBoundary(long)
	if hold != "" {
		t.Errorf("held %q, want no hold for an over-cap info run", hold)
	}
	if emit != long {
		t.Errorf("emit = %q, want the whole input %q", emit, long)
	}
}

// An inline/asterisk run longer than the cap is a complete run, not a split
// opener, so it is emitted whole and nothing is held.
func TestHoldMarkdownBoundary_LongRunEmittedWhole(t *testing.T) {
	for _, in := range []string{strings.Repeat("`", maxMarkdownHold+1), strings.Repeat("*", maxMarkdownHold+1)} {
		emit, hold := holdMarkdownBoundary(in)
		if hold != "" {
			t.Errorf("input %q held %q, want no hold for a complete run", in, hold)
		}
		if emit != in {
			t.Errorf("input %q emitted %q, want whole", in, emit)
		}
	}
}

// A stream whose whole answer is a holdable opener holds every byte until the
// close, so the flush is the only thing that can emit it. Iterating the
// announced items alone loses the answer: this is the data-loss regression.
func TestHoldMarkdownBoundary_HoldOnlyStreamFlushedWhole(t *testing.T) {
	for _, chunks := range [][]string{
		{"```g"},
		{"**"},
		{"`", "`"},
	} {
		want := strings.Join(chunks, "")
		deltas, done := collectTextDeltas(t, chunks)
		if joined := strings.Join(deltas, ""); joined != want {
			t.Errorf("chunks %q: concatenated deltas = %q, want %q", chunks, joined, want)
		}
		if done != want {
			t.Errorf("chunks %q: output_text.done = %q, want %q", chunks, done, want)
		}
	}
}

// A chunk that carries a whole fenced block plus the next block's partial
// opener must hold that trailing run. Matching the leftmost fence line instead
// lets the partial opener through as its own delta, which is the #1753 symptom.
func TestHoldMarkdownBoundary_EarlierCompleteFenceStillHoldsTrailingOpener(t *testing.T) {
	tests := []struct {
		name   string
		chunks []string
		want   string
		bad    string
	}{
		{
			name:   "one chunk carries block and opener",
			chunks: []string{"```py\nx = 1\n```p", "y\n```\ndone"},
			want:   "```py\nx = 1\n```py\n```\ndone",
			bad:    "```py\nx = 1\n```p",
		},
		{
			name:   "opener split across three chunks",
			chunks: []string{"```go", "\nx := 1\n```p", "y\n```\ndone"},
			want:   "```go\nx := 1\n```py\n```\ndone",
			bad:    "```go\nx := 1\n```p",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			deltas, done := collectTextDeltas(t, tt.chunks)
			if joined := strings.Join(deltas, ""); joined != tt.want {
				t.Errorf("concatenated deltas = %q, want %q", joined, tt.want)
			}
			if done != tt.want {
				t.Errorf("output_text.done = %q, want %q", done, tt.want)
			}
			for _, d := range deltas {
				if d == tt.bad {
					t.Errorf("a partial fence opener was emitted as its own delta: %q", d)
				}
			}
		})
	}
}

// Lifecycle order is part of the contract: the flushed hold is a delta inside
// the open content part, so it must precede output_text.done, and the terminal
// event stays last. A tool call closes the message before the call is announced.
func TestHoldMarkdownBoundary_LifecycleOrderWithFlush(t *testing.T) {
	s := respState()
	var events []ResponsesEvent
	for _, c := range []string{"answer **"} {
		events = append(events, TranslateOpenAIToResponses(&OpenAIChunk{
			Choices: []OpenAIChoice{{Delta: OpenAIDelta{Content: c}}},
		}, s)...)
	}
	events = append(events, FlushResponses(s)...)

	want := []string{
		"response.created",
		"response.in_progress",
		"response.output_item.added",
		"response.content_part.added",
		"response.output_text.delta",
		"response.output_text.delta",
		"response.output_text.done",
		"response.content_part.done",
		"response.output_item.done",
		"response.completed",
	}
	if got := eventNames(events); !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %q, want %q", got, want)
	}

	var deltas []string
	for _, ev := range events {
		if ev.Event == "response.output_text.delta" {
			deltas = append(deltas, ev.Data["delta"].(string))
		}
	}
	if strings.Join(deltas, "") != "answer **" {
		t.Errorf("deltas = %q, want %q", deltas, "answer **")
	}
	if done := findEvent(t, events, "response.output_text.done"); done["text"] != "answer **" {
		t.Errorf("output_text.done text = %v, want %q", done["text"], "answer **")
	}
}

// A complete fence line followed by ordinary trailing text is not an opener:
// the fence rule must not fire, and the text is emitted whole. Matching the
// last match without requiring it to end the text held this tail instead.
func TestHoldMarkdownBoundary_CompletedFenceThenTextEmitted(t *testing.T) {
	text := "```py\nx = 1\n```\nplain tail"
	emit, hold := holdMarkdownBoundary(text)
	if hold != "" {
		t.Errorf("held %q, want no hold after a completed fence line", hold)
	}
	if emit != text {
		t.Errorf("emit = %q, want the whole input %q", emit, text)
	}
}

// A trailing bold opener after a completed fence line is still held: the fence
// rule must not fire and suppress the asterisk rule.
func TestHoldMarkdownBoundary_CompletedFenceThenBoldOpenerHeld(t *testing.T) {
	text := "```py\nx = 1\n```\nbold **"
	emit, hold := holdMarkdownBoundary(text)
	if hold != "**" {
		t.Errorf("hold = %q, want %q", hold, "**")
	}
	if emit != "```py\nx = 1\n```\nbold " {
		t.Errorf("emit = %q, want the text before the opener", emit)
	}
}

// A tool-only turn announces no message item and holds nothing, so the
// tool-transition closeMessage must emit no message lifecycle events at all.
func TestHoldMarkdownBoundary_ToolOnlyEmitsNoMessageEvents(t *testing.T) {
	s := respState()
	events := TranslateOpenAIToResponses(&OpenAIChunk{
		Choices: []OpenAIChoice{{Delta: OpenAIDelta{ToolCalls: []OpenAIToolCallStream{{
			Index:    intPtr(0),
			ID:       "call_1",
			Function: &OpenAIFunctionStream{Name: "get_weather", Arguments: "{}"},
		}}}}},
	}, s)

	// The tool item's own output_item.added is expected; no message item,
	// content part or text events may appear.
	for _, name := range []string{
		"response.content_part.added",
		"response.output_text.delta",
		"response.output_text.done",
		"response.content_part.done",
	} {
		if hasEvent(events, name) {
			t.Errorf("tool-only turn emitted %q", name)
		}
	}
	added := findEvent(t, events, "response.output_item.added")
	if item := added["item"].(map[string]any); item["type"] != "function_call" {
		t.Errorf("announced item type = %v, want function_call", item["type"])
	}
	want := []string{
		"response.created",
		"response.in_progress",
		"response.output_item.added",
		"response.function_call_arguments.delta",
	}
	if got := eventNames(events); !reflect.DeepEqual(got, want) {
		t.Errorf("events = %q, want %q", got, want)
	}
}

// Text held at the tool transition is flushed before the call is announced,
// and the message closes exactly once.
func TestHoldMarkdownBoundary_HoldFlushedBeforeToolCall(t *testing.T) {
	s := respState()
	var events []ResponsesEvent
	events = append(events, TranslateOpenAIToResponses(&OpenAIChunk{
		Choices: []OpenAIChoice{{Delta: OpenAIDelta{Content: "answer **"}}},
	}, s)...)
	events = append(events, TranslateOpenAIToResponses(&OpenAIChunk{
		Choices: []OpenAIChoice{{Delta: OpenAIDelta{ToolCalls: []OpenAIToolCallStream{{
			Index:    intPtr(0),
			ID:       "call_1",
			Function: &OpenAIFunctionStream{Name: "get_weather", Arguments: "{}"},
		}}}}},
	}, s)...)

	want := []string{
		"response.created",
		"response.in_progress",
		"response.output_item.added",
		"response.content_part.added",
		"response.output_text.delta",
		"response.output_text.delta",
		"response.output_text.done",
		"response.content_part.done",
		"response.output_item.done",
		"response.output_item.added",
		"response.function_call_arguments.delta",
	}
	if got := eventNames(events); !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %q, want %q", got, want)
	}
	if n := len(filterEvents(events, "response.output_text.done")); n != 1 {
		t.Errorf("output_text.done emitted %d times, want 1", n)
	}
}

// filterEvents counts the events with the given name.
func filterEvents(events []ResponsesEvent, name string) []ResponsesEvent {
	var out []ResponsesEvent
	for _, ev := range events {
		if ev.Event == name {
			out = append(out, ev)
		}
	}
	return out
}

// A held opener flushes before a named length truncation closes the message.
// Without usage the finish chunk closes the item but defers the terminal event
// to FlushResponses, which is the lifecycle a client sees.
func TestHoldMarkdownBoundary_FlushesBeforeLengthTerminal(t *testing.T) {
	s := respState()
	events := TranslateOpenAIToResponses(&OpenAIChunk{
		Choices: []OpenAIChoice{{Delta: OpenAIDelta{Content: "answer **"}}},
	}, s)
	// "answer " is emittable; the trailing "**" opener is what must be held.
	if got := strings.Join(textDeltas(events), ""); got != "answer " {
		t.Fatalf("deltas before flush = %q, want %q", got, "answer ")
	}
	if hold := s.MsgHoldBuf[0]; hold != "**" {
		t.Fatalf("held suffix = %q, want %q", hold, "**")
	}
	finish := "length"
	events = append(events, TranslateOpenAIToResponses(&OpenAIChunk{
		Choices: []OpenAIChoice{{FinishReason: &finish}},
	}, s)...)
	if hasEvent(events, "response.incomplete") || hasEvent(events, "response.completed") {
		t.Fatalf("terminal event emitted before the flush: %q", eventNames(events))
	}
	events = append(events, FlushResponses(s)...)

	if joined := strings.Join(textDeltas(events), ""); joined != "answer **" {
		t.Errorf("deltas = %q, want %q", joined, "answer **")
	}
	if done := findEvent(t, events, "response.output_text.done"); done["text"] != "answer **" {
		t.Errorf("output_text.done = %v, want %q", done["text"], "answer **")
	}
	names := eventNames(events)
	doneIdx, terminalIdx := indexOfEvent(names, "response.output_text.done"), indexOfEvent(names, "response.incomplete")
	if doneIdx < 0 || terminalIdx < 0 || doneIdx > terminalIdx {
		t.Errorf("event order = %q, want output_text.done before response.incomplete", names)
	}
	details := findEvent(t, events, "response.incomplete")["response"].(map[string]any)["incomplete_details"].(map[string]any)
	if details["reason"] != responsesIncompleteMaxOutputTokens {
		t.Errorf("incomplete reason = %v, want %v", details["reason"], responsesIncompleteMaxOutputTokens)
	}
}

// indexOfEvent returns the position of name in events, or -1.
func indexOfEvent(events []string, name string) int {
	for i, ev := range events {
		if ev == name {
			return i
		}
	}
	return -1
}

// textDeltas returns the payload of every text delta in events.
func textDeltas(events []ResponsesEvent) []string {
	var out []string
	for _, ev := range events {
		if ev.Event == "response.output_text.delta" {
			out = append(out, ev.Data["delta"].(string))
		}
	}
	return out
}
