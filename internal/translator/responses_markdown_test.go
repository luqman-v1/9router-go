package translator

import (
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

// A plain "```" closing fence is emitted, not held, so it is not glued to the
// following text; a trailing marker with no following chunk is flushed whole.
func TestHoldMarkdownBoundary_ClosingFenceAndTrailingFlush(t *testing.T) {
	deltas, done := collectTextDeltas(t, []string{"```", "plain text"})
	if joined := strings.Join(deltas, ""); joined != "```plain text" || done != "```plain text" {
		t.Errorf("closing fence: deltas=%q done=%q, want %q", deltas, done, "```plain text")
	}

	deltas, done = collectTextDeltas(t, []string{"done **"})
	if joined := strings.Join(deltas, ""); joined != "done **" || done != "done **" {
		t.Errorf("trailing marker: deltas=%q done=%q, want %q", deltas, done, "done **")
	}
}

// A plain answer with no Markdown opener is passed through unchanged.
func TestHoldMarkdownBoundary_PlainTextUnchanged(t *testing.T) {
	deltas, done := collectTextDeltas(t, []string{"hello ", "world"})
	if joined := strings.Join(deltas, ""); joined != "hello world" || done != "hello world" {
		t.Errorf("deltas=%q done=%q, want %q", deltas, done, "hello world")
	}
}

// A fence-info run longer than maxMarkdownHold must not grow the held buffer
// without bound: the overflow is emitted and only the trailing cap is held.
func TestHoldMarkdownBoundary_FenceInfoCapBoundsHold(t *testing.T) {
	long := "```" + strings.Repeat("x", maxMarkdownHold*4)
	emit, hold := holdMarkdownBoundary(long)
	if len(hold) > maxMarkdownHold {
		t.Errorf("held %d chars, want <= %d", len(hold), maxMarkdownHold)
	}
	if emit+hold != long {
		t.Errorf("emit+hold = %q, want the whole input %q", emit+hold, long)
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
