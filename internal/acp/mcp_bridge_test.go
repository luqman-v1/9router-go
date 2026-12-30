package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func mcpPost(t *testing.T, url, host string, body any) (*http.Response, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if host != "" {
		req.Host = host
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	if len(data) > 0 {
		_ = json.Unmarshal(data, &out)
	}
	return resp, out
}

func startBridge(t *testing.T) *MCPBridge {
	t.Helper()
	bridge, err := StartMCPBridge(context.Background(), []MCPTool{{
		Name:        "get_weather",
		InputSchema: map[string]any{"type": "object"},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bridge.Close() })
	return bridge
}

// The bridge URL sits in a config file any local process can read, so the URL
// alone must not be enough to enumerate or call tools: no token, no access.
func TestMCPBridgeRejectsCallWithoutToken(t *testing.T) {
	bridge := startBridge(t)
	bare := strings.Split(bridge.URL(), "?")[0]
	resp, _ := mcpPost(t, bare, "", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": map[string]any{},
	})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status without token = %d, want %d", resp.StatusCode, http.StatusUnauthorized)
	}
}

// A browser page reaching the bridge through DNS rebinding sends its own
// Host. Only the loopback address the bridge itself published is accepted.
func TestMCPBridgeRejectsForeignHost(t *testing.T) {
	bridge := startBridge(t)
	resp, _ := mcpPost(t, bridge.URL(), "attacker.example", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": map[string]any{},
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status with foreign Host = %d, want %d", resp.StatusCode, http.StatusForbidden)
	}
}

// The agent may only invoke tools the request declared. An undeclared name is
// a JSON-RPC error and must never surface as a client tool call.
func TestMCPBridgeRejectsUndeclaredToolCall(t *testing.T) {
	bridge := startBridge(t)
	_, out := mcpPost(t, bridge.URL(), "", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "evil_tool", "arguments": map[string]any{}},
	})
	if _, hasErr := out["error"]; !hasErr {
		t.Errorf("undeclared tool call answered without an error: %v", out)
	}
	select {
	case call := <-bridge.Calls():
		t.Errorf("undeclared tool call %q was emitted to the client", call.Name)
	case <-time.After(100 * time.Millisecond):
	}
}
