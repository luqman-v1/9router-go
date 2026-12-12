package acp

import (
	"testing"
)

// A dropped tool call must not be answered with success. The 32-slot queue is
// a deliberate bound; when it is full, the caller has to retry.
func TestMCPBridgeReportsBusyQueue(t *testing.T) {
	bridge := startBridge(t)
	for i := 0; i < cap(bridge.calls); i++ {
		bridge.calls <- MCPCall{ID: "seed", Name: "get_weather"}
	}
	if len(bridge.calls) != cap(bridge.calls) {
		t.Fatalf("queue length = %d, want %d", len(bridge.calls), cap(bridge.calls))
	}

	_, out := mcpPost(t, bridge.URL(), "", map[string]any{
		"jsonrpc": "2.0",
		"id":      7,
		"method":  "tools/call",
		"params":  map[string]any{"name": "get_weather", "arguments": map[string]any{}},
	})

	rpcErr, ok := out["error"].(map[string]any)
	if !ok {
		t.Fatalf("busy tools/call was answered without an error: %v", out)
	}
	if code, _ := rpcErr["code"].(float64); code != -32603 {
		t.Errorf("JSON-RPC error code = %v, want -32603", rpcErr["code"])
	}
	if _, hasResult := out["result"]; hasResult {
		t.Errorf("busy tools/call also carried a result: %v", out)
	}
	if len(bridge.calls) != cap(bridge.calls) {
		t.Errorf("busy tools/call enqueued another call: len=%d cap=%d", len(bridge.calls), cap(bridge.calls))
	}
}
