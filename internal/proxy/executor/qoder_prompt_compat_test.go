package executor

import (
	"context"
	"strings"
	"testing"
)

func TestQoderAsAgentSDK(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"You are Claude Code, Anthropic's official CLI for Claude. hi", "You are a Claude agent, built on Anthropic's Claude Agent SDK. hi"},
		{"You are Claude Code, Anthropic's official CLI for Claude, running within the Claude Agent SDK. hi", "You are a Claude agent, built on Anthropic's Claude Agent SDK. hi"},
		{"no change here", "no change here"},
	}
	for _, c := range cases {
		got := qoderAsAgentSDK(c.in)
		if got != c.want {
			t.Errorf("got %q want %q", got, c.want)
		}
	}
}

func TestQoderHarnessComma(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"You are an AI agent powered by DeepSeek Harness.", "You are an AI agent, powered by DeepSeek Harness."},
		{"You are the assistant running on X", "You are the assistant, running on X"},
		{"You are a agent built on Y", "You are a agent, built on Y"},
	}
	for _, c := range cases {
		got := qoderHarnessComma(c.in)
		if got != c.want {
			t.Errorf("got %q want %q", got, c.want)
		}
	}
}

func TestQoderNeutralKimi(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		// Opener at the start of a line is neutralized.
		{"You are Kimi Code, an interactive general AI agent running on a user's computer.", "You are a coding agent, an interactive general AI agent running on a user's computer."},
		{"You are Kimi, an interactive agent.", "You are a coding agent, an interactive agent."},
		// Leading whitespace is preserved.
		{"  You are Kimi Code, an agent.", "  You are a coding agent, an agent."},
		// A later mention is not the opener and stays.
		{"The Kimi Code desktop app renders Markdown.", "The Kimi Code desktop app renders Markdown."},
		// Only the line-start identity is rewritten; a mid-line mention stays.
		{"Built on Kimi Code. You are Kimi Code, an agent.", "Built on Kimi Code. You are Kimi Code, an agent."},
		// A second line's opener is also a line start and is rewritten.
		{"Built on Kimi Code.\nYou are Kimi Code, an agent.", "Built on Kimi Code.\nYou are a coding agent, an agent."},
		{"no change here", "no change here"},
	}
	for _, c := range cases {
		got := qoderNeutralKimi(c.in)
		if got != c.want {
			t.Errorf("qoderNeutralKimi(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestQoderNameAlone(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		// A capitalized name before a comma splits into two sentences.
		{"You are ZCode, an interactive agent", "You are ZCode. You are an interactive agent"},
		{"You are Codex, based on GPT-5.", "You are Codex. You are based on GPT-5."},
		// Qoder's own names are left alone.
		{"You are Qoder, an agent", "You are Qoder, an agent"},
		{"You are Lingma, based on Qwen", "You are Lingma, based on Qwen"},
		{"You are QwenWork, a coding agent", "You are QwenWork, a coding agent"},
		// Lowercase forms stay.
		{"You are opencode, an agent", "You are opencode, an agent"},
		// A non-descriptor clause stays.
		{"You are Dev, and this is fine", "You are Dev, and this is fine"},
		// Qoder's own name with a qualifier stays whole: the exclusion is on
		// the first token, matching upstream's `(?!Qoder\b|...)` lookahead.
		{"You are Qoder Code, an agent", "You are Qoder Code, an agent"},
		// Already-split sentences are untouched.
		{"no change here", "no change here"},
	}
	for _, c := range cases {
		got := qoderNameAlone(c.in)
		if got != c.want {
			t.Errorf("qoderNameAlone(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestQoderNameAloneIdempotent(t *testing.T) {
	// Rewriting an already-rewritten prompt must be a no-op; the split
	// introduces ". You are", which the pattern cannot match again.
	for _, in := range []string{
		"You are ZCode, an interactive agent",
		"You are Qoder Code, an agent",
		"You are Codex, based on GPT-5.",
	} {
		once := qoderNameAlone(in)
		if twice := qoderNameAlone(once); twice != once {
			t.Errorf("qoderNameAlone not idempotent for %q: %q -> %q", in, once, twice)
		}
	}
}

func TestQoderPromptPipelineOrder(t *testing.T) {
	// Composition runs neutralKimi innermost, then asAgentSDK, harnessComma,
	// nameAlone outermost — the upstream order.
	in := "You are Kimi Code, an interactive general AI agent running on a user's computer."
	out := qoderNameAlone(qoderHarnessComma(qoderAsAgentSDK(qoderNeutralKimi(in))))
	if !strings.HasPrefix(out, "You are a coding agent, an interactive general AI agent") {
		t.Fatalf("neutralKimi did not run first: %s", out)
	}
	// A ZCode opener still splits even after the Kimi rewrite pass.
	in2 := "You are ZCode, an interactive agent"
	out2 := qoderNameAlone(qoderHarnessComma(qoderAsAgentSDK(qoderNeutralKimi(in2))))
	if out2 != "You are ZCode. You are an interactive agent" {
		t.Fatalf("nameAlone did not run last: %s", out2)
	}
}

func TestQoderPromptLeavesUserMessageUntouched(t *testing.T) {
	// The rewrites apply to the hoisted system text only; a user message that
	// happens to read like an identity line goes as written.
	creds := qoderFixture(t)
	body := []byte(`{"model":"qd/qfmodel","messages":[{"role":"system","content":"You are Kimi Code, an agent."},{"role":"user","content":"You are ZCode, an interactive agent"}],"stream":false}`)
	config := qoderCachedModelConfig(creds, QoderRegionIntl, "qfmodel")
	if config == nil {
		t.Fatal("no model_config")
	}
	built, err := buildQoderChatRequestWithAttachments(context.Background(), body, config, creds, 1700000000000, QoderRegionIntl, nil, nil)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	sys, _ := built.Payload["system"].(string)
	if !strings.HasPrefix(sys, "You are a coding agent, an agent.") {
		t.Fatalf("system opener not neutralized: %s", sys)
	}
	msgs, _ := built.Payload["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("messages = %d, want 2 (leading system + user)", len(msgs))
	}
	sysMsg, _ := msgs[0].(map[string]any)
	if sysMsg["role"] != "system" || sysMsg["content"] != sys {
		t.Fatalf("messages[0] = %v, want role:system matching rewritten system %q", sysMsg, sys)
	}
	m, _ := msgs[1].(map[string]any)
	if got, _ := m["content"].(string); got != "You are ZCode, an interactive agent" {
		t.Fatalf("user message rewritten: %q", got)
	}
}

func TestQoderPromptCompatApplied(t *testing.T) {
	// Ensure composition order matches upstream: asAgentSDK then harnessComma.
	in := "You are Claude Code, Anthropic's official CLI for Claude. You are an AI agent powered by DeepSeek Harness."
	out := qoderHarnessComma(qoderAsAgentSDK(in))
	if !strings.Contains(out, "You are a Claude agent, built on Anthropic's Claude Agent SDK.") {
		t.Fatalf("missing agent sdk line: %s", out)
	}
	if !strings.Contains(out, "You are an AI agent, powered by DeepSeek Harness.") {
		t.Fatalf("missing comma: %s", out)
	}
}

func TestQoderPromptCompatInBuiltPayload(t *testing.T) {
	creds := qoderFixture(t)
	body := []byte(`{"model":"qd/qfmodel","messages":[{"role":"system","content":"You are Claude Code, Anthropic's official CLI for Claude. You are an AI agent powered by DeepSeek Harness."},{"role":"user","content":"hi"}],"stream":false}`)
	config := qoderCachedModelConfig(creds, QoderRegionIntl, "qfmodel")
	if config == nil {
		t.Fatal("no model_config")
	}
	built, err := buildQoderChatRequestWithAttachments(context.Background(), body, config, creds, 1700000000000, QoderRegionIntl, nil, nil)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	sys, _ := built.Payload["system"].(string)
	if !strings.Contains(sys, "You are a Claude agent, built on Anthropic's Claude Agent SDK.") {
		t.Fatalf("missing agent sdk line: %s", sys)
	}
	if !strings.Contains(sys, "You are an AI agent, powered by DeepSeek Harness.") {
		t.Fatalf("missing comma: %s", sys)
	}
}
