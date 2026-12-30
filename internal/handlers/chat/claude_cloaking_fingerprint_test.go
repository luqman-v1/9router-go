package chat

import (
	json "9router/proxy/internal/fastjson"
	"strings"
	"testing"
)

// RED-first suite for the billing/identity delta of upstream 85e9243f:
// entrypoint "cli", a build hash sampled from the first user message, the
// signed cch, the connection-bound identity, and the Claude Code identity
// system line.

func TestApplyClaudeCloakingBillingShape(t *testing.T) {
	body := []byte(`{"model":"claude-opus-5-5","messages":[{"role":"user","content":"hello world"}]}`)
	out := applyClaudeCloaking(body, "sk-ant-oat-token", "session-1", "conn-1")

	var req map[string]any
	if err := json.Unmarshal(out, &req); err != nil {
		t.Fatalf("cloaked body does not parse: %v\n%s", err, out)
	}
	text := billingTextOf(t, req)
	want := "x-anthropic-billing-header: cc_version=2.1.337.576; cc_entrypoint=cli; cch=00000;"
	if text != want {
		t.Errorf("billing = %q,\nwant %q", text, want)
	}
}

func TestApplyClaudeCloakingInjectsIdentityLine(t *testing.T) {
	body := []byte(`{"model":"claude-opus-5-5","system":"be brief","messages":[{"role":"user","content":"hi"}]}`)
	out := applyClaudeCloaking(body, "sk-ant-oat-token", "session-1", "conn-1")

	var req map[string]any
	if err := json.Unmarshal(out, &req); err != nil {
		t.Fatalf("cloaked body does not parse: %v\n%s", err, out)
	}
	sys := req["system"].([]any)
	if len(sys) < 3 {
		t.Fatalf("system = %v, want [billing, identity, client system]", sys)
	}
	first, _ := sys[0].(map[string]any)
	second, _ := sys[1].(map[string]any)
	if !strings.HasPrefix(first["text"].(string), "x-anthropic-billing-header:") {
		t.Errorf("system[0] is not the billing block: %v", first)
	}
	if second["text"] != claudeCodeIdentityPrompt {
		t.Errorf("system[1] = %v, want the Claude Code identity line", second["text"])
	}
	third, _ := sys[2].(map[string]any)
	if third["text"] != "be brief" {
		t.Errorf("client system text lost: %v", third)
	}
}

func TestApplyClaudeCloakingKeepsClientIdentityLine(t *testing.T) {
	body := []byte(`{"model":"claude-opus-5-5","system":[{"type":"text","text":"` +
		claudeCodeIdentityPrompt + `"}],"messages":[{"role":"user","content":"hi"}]}`)
	out := applyClaudeCloaking(body, "sk-ant-oat-token", "session-1", "conn-1")

	var req map[string]any
	if err := json.Unmarshal(out, &req); err != nil {
		t.Fatalf("cloaked body does not parse: %v\n%s", err, out)
	}
	count := 0
	for _, block := range req["system"].([]any) {
		if m, ok := block.(map[string]any); ok && m["text"] == claudeCodeIdentityPrompt {
			count++
		}
	}
	if count != 1 {
		t.Errorf("identity line appears %d times, want exactly 1", count)
	}
}

func TestApplyClaudeCloakingRebuildsIdentity(t *testing.T) {
	// A client-sent session UUID and parent session survive the rebuild; a
	// gateway session key that is not a UUID maps to a stable derived UUID.
	clientSession := "11111111-2222-4333-8444-555555555555"
	body := []byte(`{"model":"claude-opus-5-5","metadata":{"user_id":"{\"device_id\":\"client-device\",` +
		`\"account_uuid\":\"99999999-8888-4777-8666-555555555555\",\"session_id\":\"` + clientSession +
		`\",\"parent_session_id\":\"66666666-5555-4444-8333-222222222222\"}"},` +
		`"messages":[{"role":"user","content":"hi"}]}`)
	out := applyClaudeCloaking(body, "sk-ant-oat-token", "not-a-uuid-session", "conn-1")

	var req map[string]any
	if err := json.Unmarshal(out, &req); err != nil {
		t.Fatalf("cloaked body does not parse: %v\n%s", err, out)
	}
	meta := req["metadata"].(map[string]any)
	userID := meta["user_id"].(string)
	var identity struct {
		DeviceID        string `json:"device_id"`
		AccountUUID     string `json:"account_uuid"`
		SessionID       string `json:"session_id"`
		ParentSessionID string `json:"parent_session_id"`
	}
	if err := json.Unmarshal([]byte(userID), &identity); err != nil {
		t.Fatalf("user_id is not the CLI JSON shape: %q", userID)
	}
	if identity.SessionID != clientSession {
		t.Errorf("session_id = %q, want the client's own %q", identity.SessionID, clientSession)
	}
	if identity.ParentSessionID != "66666666-5555-4444-8333-222222222222" {
		t.Errorf("parent_session_id = %q, want it preserved", identity.ParentSessionID)
	}
	if identity.DeviceID == "" || identity.DeviceID == "client-device" {
		t.Errorf("device_id = %q, want a gateway-derived connection identity", identity.DeviceID)
	}
	if identity.AccountUUID == "" {
		t.Error("account_uuid empty")
	}
}

func TestApplyClaudeCloakingStablePerConnection(t *testing.T) {
	body := []byte(`{"model":"claude-opus-5-5","messages":[{"role":"user","content":"turn one"}]}`)
	first := applyClaudeCloaking(body, "sk-ant-oat-token", "session-1", "conn-1")
	second := applyClaudeCloaking(body, "sk-ant-oat-token", "session-1", "conn-1")

	var a, b map[string]any
	if err := json.Unmarshal(first, &a); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := json.Unmarshal(second, &b); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if billingTextOf(t, a) != billingTextOf(t, b) {
		t.Errorf("billing header not stable across turns for one connection:\n%s\n%s",
			billingTextOf(t, a), billingTextOf(t, b))
	}
	if a["metadata"].(map[string]any)["user_id"] != b["metadata"].(map[string]any)["user_id"] {
		t.Error("user_id not stable across turns for one connection")
	}
}

func TestApplyClaudeCloakingSignsFinalBody(t *testing.T) {
	// The cch placeholder must be replaced by a hash over the final body once
	// every other shaping pass has run.
	body := []byte(`{"model":"claude-opus-5-5","max_tokens":1024,"system":"be brief",` +
		`"messages":[{"role":"user","content":"hi"}]}`)
	cloaked := applyClaudeCloaking(body, "sk-ant-oat-token", "session-1", "conn-1")

	var req map[string]any
	if err := json.Unmarshal(cloaked, &req); err != nil {
		t.Fatalf("parse: %v", err)
	}
	signClaudeBilling(req)
	text := billingTextOf(t, req)
	if strings.Contains(text, "cch=00000;") {
		t.Errorf("placeholder not signed: %q", text)
	}
	cch := text[strings.Index(text, "cch=")+4:]
	cch = cch[:5]
	if len(cch) != 5 {
		t.Fatalf("cch = %q, want 5 hex chars", cch)
	}
	for _, c := range cch {
		if !strings.ContainsRune("0123456789abcdef", c) {
			t.Fatalf("cch %q is not lowercase hex", cch)
		}
	}
	signed, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	// The cch hashes the body with the placeholder still in it (the hash
	// cannot contain itself), so restoring the placeholder must reproduce it.
	var placeholderBody map[string]any
	if err := json.Unmarshal(signed, &placeholderBody); err != nil {
		t.Fatalf("parse: %v", err)
	}
	setClaudeBillingText(placeholderBody, strings.Replace(billingTextOf(t, placeholderBody), "cch="+cch+";", "cch=00000;", 1))
	raw, err := json.Marshal(placeholderBody)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if got := computeClaudeCCH(raw); got != cch {
		t.Errorf("cch = %q, want the hash of the placeholder body %q", cch, got)
	}
}
