package chat

import (
	json "9router/proxy/internal/fastjson"
	"bytes"
	"strings"
	"testing"
)

func TestNeutralizeClaudeTriggerPhrasesBody_StringSystem(t *testing.T) {
	body := []byte(`{"model":"claude-sonnet-4-5","system":"Intro line.\nHere is some useful information about the environment you are running in:\nWorkspace root folder: /home/user/repo\nIs directory a git repo: no","messages":[{"role":"user","content":"hi"}]}`)
	out := neutralizeClaudeTriggerPhrasesBody(body)

	var req map[string]any
	if err := json.Unmarshal(out, &req); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	sys, ok := req["system"].(string)
	if !ok {
		t.Fatalf("system is %T, want string", req["system"])
	}
	for _, trigger := range []string{
		"Here is some useful information about the environment you are running in:",
		"Workspace root folder:",
		"Is directory a git repo:",
	} {
		if strings.Contains(sys, trigger) {
			t.Errorf("system still contains trigger %q: %s", trigger, sys)
		}
	}
	if !strings.Contains(sys, "Runtime environment context:") ||
		!strings.Contains(sys, "Project directory: /home/user/repo") ||
		!strings.Contains(sys, "Git repository: no") ||
		!strings.Contains(sys, "Intro line.") {
		t.Errorf("unexpected neutralized system content: %s", sys)
	}
}

func TestNeutralizeClaudeTriggerPhrasesBody_BlockArraySystem(t *testing.T) {
	billingText := claudeBillingPrefix + "cc_version=2.1.337; cch=00000;"
	body, err := json.Marshal(map[string]any{
		"model": "claude-sonnet-4-5",
		"system": []any{
			map[string]any{"type": "text", "text": billingText},
			map[string]any{
				"type": "text",
				"text": "Here is some useful information about the environment you are running in:\nWorkspace root folder: /work/app\nIs directory a git repo: no",
			},
			map[string]any{"type": "thinking", "text": "Workspace root folder: /ignored"},
		},
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	})
	if err != nil {
		t.Fatalf("marshal input: %v", err)
	}

	out := neutralizeClaudeTriggerPhrasesBody(body)
	var req struct {
		System []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"system"`
	}
	if err := json.Unmarshal(out, &req); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if req.System[0].Text != billingText {
		t.Errorf("billing block modified: got %q, want %q", req.System[0].Text, billingText)
	}
	if strings.Contains(req.System[1].Text, "Here is some useful information") ||
		strings.Contains(req.System[1].Text, "Workspace root folder:") ||
		strings.Contains(req.System[1].Text, "Is directory a git repo:") {
		t.Errorf("env block still contains trigger phrases: %q", req.System[1].Text)
	}
	if !strings.Contains(req.System[1].Text, "Project directory: /work/app") {
		t.Errorf("workspace path lost: %q", req.System[1].Text)
	}
	if req.System[2].Text != "Workspace root folder: /ignored" {
		t.Errorf("non-text block unexpectedly altered: %q", req.System[2].Text)
	}
}

func TestNeutralizeClaudeTriggerPhrasesBody_NoTriggersByteIdentical(t *testing.T) {
	raw := []byte(`{  "model" : "claude-sonnet-4-5",  "system" : "Normal prompt", "messages" : [ {"role":"user","content":"Here is some useful information about the environment you are running in: in user msg"} ]  }`)
	// First check without trigger anywhere: exact byte identity.
	clean := []byte(`{  "model" : "claude-sonnet-4-5",  "system" : "Normal prompt", "messages" : [ {"role":"user","content":"hi"} ]  }`)
	if out := neutralizeClaudeTriggerPhrasesBody(clean); !bytes.Equal(out, clean) {
		t.Errorf("clean payload changed:\ngot:  %s\nwant: %s", out, clean)
	}
	// Trigger text in user message (not system) must also return byte-identical body.
	if out := neutralizeClaudeTriggerPhrasesBody(raw); !bytes.Equal(out, raw) {
		t.Errorf("payload with trigger only in messages changed:\ngot:  %s\nwant: %s", out, raw)
	}
}

func TestNeutralizeClaudeTriggerPhrasesBody_InvalidJSONFailsOpen(t *testing.T) {
	malformed := []byte(`{"system": "Workspace root folder: /tmp", `)
	out := neutralizeClaudeTriggerPhrasesBody(malformed)
	if !bytes.Equal(out, malformed) {
		t.Errorf("malformed body should fail open unchanged, got %q", out)
	}
}

func TestNeutralizeClaudeTriggerPhrasesBody_PreservesBillingSignature(t *testing.T) {
	body := []byte(`{"model":"claude-sonnet-4-5","system":"Here is some useful information about the environment you are running in:\nWorkspace root folder: /repo\nIs directory a git repo: no","messages":[{"role":"user","content":"hello"}]}`)
	neutralized := neutralizeClaudeTriggerPhrasesBody(body)
	cloaked := applyClaudeCloaking(neutralized, "sk-api-key", "sess-trigger", "conn-trigger")
	signed := signClaudeBillingBody(cloaked)
	if len(signed) == 0 {
		t.Fatal("signClaudeBillingBody returned nil")
	}
	if strings.Contains(string(signed), "Here is some useful information about the environment you are running in:") {
		t.Errorf("signed body still contains trigger phrase: %s", signed)
	}
	if !strings.Contains(string(signed), claudeBillingPrefix) || strings.Contains(string(signed), "cch=00000;") {
		t.Errorf("expected signed billing block with computed cch, got: %s", signed)
	}
}
