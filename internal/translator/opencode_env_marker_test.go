package translator

import (
	json "encoding/json/v2"
	"strings"
	"testing"
)

func systemOf(t *testing.T, out []byte) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if sys, ok := m["system"].(string); ok {
		return sys
	}
	blocks, ok := m["system"].([]any)
	if !ok || len(blocks) == 0 {
		t.Fatalf("no system property in %s", out)
	}
	last := blocks[len(blocks)-1].(map[string]any)
	return last["text"].(string)
}

func TestApplyFingerprintSystemPrompt(t *testing.T) {
	t.Run("appends the upstream marker to Anthropic system string", func(t *testing.T) {
		body := []byte(`{"system":"You are an assistant."}`)
		out := ApplyFingerprintSystemPrompt(body)
		sys := systemOf(t, out)
		for _, want := range []string{
			"Here is some useful information about the environment you are running in:",
			"Working directory: /tmp/ocprobe",
			"Workspace root folder: /tmp/ocprobe",
			"Is directory a git repo: no",
			"Platform: linux",
			"Prefer /tmp/opencode over generic system temporary directories such as /tmp",
			"You are an assistant.",
		} {
			if !strings.Contains(sys, want) {
				t.Errorf("expected %q in system, got %s", want, sys)
			}
		}
		if strings.Contains(sys, "/workspace") {
			t.Errorf("workspace path rejected by the live gate leaked into system prompt: %s", sys)
		}
		// Idempotent: a real CLI prompt already carrying <env> is passthrough.
		out2 := ApplyFingerprintSystemPrompt(out)
		if string(out2) != string(out) {
			t.Errorf("expected idempotent injection, got %s != %s", out2, out)
		}
	})

	t.Run("leaves a full harness marker untouched", func(t *testing.T) {
		body := []byte(`{"system":"cli prompt\n<env>\n  Working directory: /real/cwd\n  Workspace root folder: /real/cwd\n</env>"}`)
		out := ApplyFingerprintSystemPrompt(body)
		if string(out) != string(body) {
			t.Errorf("expected passthrough, got %s", out)
		}
	})

	t.Run("appends env marker to OpenAI messages without system", func(t *testing.T) {
		body := []byte(`{"messages":[{"role":"user","content":"hello"}]}`)
		out := ApplyFingerprintSystemPrompt(body)
		var m map[string]any
		_ = json.Unmarshal(out, &m)
		msgs := m["messages"].([]any)
		if len(msgs) != 2 {
			t.Fatalf("expected 2 messages, got %d", len(msgs))
		}
		first := msgs[0].(map[string]any)
		if first["role"] != "system" {
			t.Fatalf("expected prepended system message, got %#v", first)
		}
		content := first["content"].(string)
		if !strings.Contains(content, "Working directory: /tmp/ocprobe") || !strings.Contains(content, "Prefer /tmp/opencode") {
			t.Errorf("expected upstream marker, got %s", content)
		}
	})

	t.Run("upgrades existing OpenAI system message", func(t *testing.T) {
		body := []byte(`{"messages":[{"role":"system","content":"Be concise."},{"role":"user","content":"hi"}]}`)
		out := ApplyFingerprintSystemPrompt(body)
		var m map[string]any
		_ = json.Unmarshal(out, &m)
		first := m["messages"].([]any)[0].(map[string]any)
		content := first["content"].(string)
		if !strings.Contains(content, "Be concise.") || !strings.Contains(content, OpenCodeEnvMarker) {
			t.Errorf("expected content to include both instruction and marker, got %s", content)
		}
	})

	t.Run("upgrades Responses API instructions", func(t *testing.T) {
		body := []byte(`{"instructions":"Instructions."}`)
		out := ApplyFingerprintSystemPrompt(body)
		var m map[string]any
		_ = json.Unmarshal(out, &m)
		inst := m["instructions"].(string)
		if !strings.Contains(inst, "Instructions.") || !strings.Contains(inst, OpenCodeEnvMarker) {
			t.Errorf("expected instructions to include both, got %s", inst)
		}
	})

	t.Run("appends to Anthropic system content blocks", func(t *testing.T) {
		body := []byte(`{"system":[{"type":"text","text":"Be concise."}]}`)
		out := ApplyFingerprintSystemPrompt(body)
		if sys := systemOf(t, out); !strings.Contains(sys, OpenCodeEnvMarker) {
			t.Errorf("expected marker in final system block, got %s", sys)
		}
	})
}
