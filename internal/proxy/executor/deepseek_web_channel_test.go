package executor

import "testing"

func TestDeepSeekStreamAccumulator_EmptyFragmentSwitchesChannel(t *testing.T) {
	t.Run("think_to_empty_response_then_append", func(t *testing.T) {
		acc := newDeepSeekStreamAccumulator("deepseek-r1")
		acc.consume([]byte(`{"p":"response/fragments","v":[{"type":"THINK","content":"reasoning..."}]}`))
		acc.consume([]byte(`{"p":"response/fragments","v":[{"type":"RESPONSE","content":""}]}`))
		acc.consume([]byte(`{"p":"response/fragments/-1/content","o":"APPEND","v":"final answer"}`))

		if got := acc.thinkingText(); got != "reasoning..." {
			t.Fatalf("thinkingText() = %q, want %q", got, "reasoning...")
		}
		if got := acc.contentText(); got != "final answer" {
			t.Fatalf("contentText() = %q, want %q", got, "final answer")
		}
	})

	t.Run("response_to_empty_think_then_append", func(t *testing.T) {
		acc := newDeepSeekStreamAccumulator("deepseek-r1")
		acc.consume([]byte(`{"p":"response/fragments","v":[{"type":"RESPONSE","content":"prefix"}]}`))
		acc.consume([]byte(`{"p":"response/fragments","v":[{"type":"THINK","content":""}]}`))
		acc.consume([]byte(`{"p":"response/fragments/-1/content","o":"APPEND","v":"inner thought"}`))

		if got := acc.contentText(); got != "prefix" {
			t.Fatalf("contentText() = %q, want %q", got, "prefix")
		}
		if got := acc.thinkingText(); got != "inner thought" {
			t.Fatalf("thinkingText() = %q, want %q", got, "inner thought")
		}
	})

	t.Run("think_to_empty_answer_then_append", func(t *testing.T) {
		acc := newDeepSeekStreamAccumulator("deepseek-r1")
		acc.consume([]byte(`{"p":"response/fragments","v":[{"type":"THINK","content":"step 1"}]}`))
		acc.consume([]byte(`{"p":"response/fragments","v":[{"type":"ANSWER","content":""}]}`))
		acc.consume([]byte(`{"p":"response/fragments/-1/content","o":"APPEND","v":"result"}`))

		if got := acc.thinkingText(); got != "step 1" {
			t.Fatalf("thinkingText() = %q, want %q", got, "step 1")
		}
		if got := acc.contentText(); got != "result" {
			t.Fatalf("contentText() = %q, want %q", got, "result")
		}
	})
}
