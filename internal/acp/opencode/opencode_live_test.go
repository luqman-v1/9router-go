package opencode

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/acp"
)

// TestOpenCodeACPToolCallLive drives the real OpenCode CLI through a tool
// call: the request declares one tool, the gateway publishes it over the
// loopback MCP server, and the agent calls it.
//
// The upstream is a mock that asks for the tool, so the test does not spend
// the free tier's quota and the tool call itself is deterministic.
func TestOpenCodeACPToolCallLive(t *testing.T) {
	bin, err := exec.LookPath("opencode")
	if err != nil {
		t.Skip("opencode CLI not installed")
	}
	upstream := newToolMock(t)

	home := t.TempDir()
	cfg := map[string]any{
		"$schema": "https://opencode.ai/config.json",
		"provider": map[string]any{
			"mock": map[string]any{
				"npm":     "@ai-sdk/openai-compatible",
				"name":    "Mock",
				"options": map[string]any{"baseURL": upstream + "/v1", "apiKey": "sk-test"},
				"models":  map[string]any{"mock-model": map[string]any{"name": "Mock Model"}},
			},
		},
	}
	raw, _ := json.Marshal(cfg)
	dir := filepath.Join(home, ".config", "opencode")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "opencode.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	opts := TurnOptions{
		Binary:  bin,
		Home:    home,
		WorkDir: home,
		MCPTools: []acp.MCPTool{{
			Name:        "lookup_weather",
			Description: "Look up the weather",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"city": map[string]any{"type": "string"}},
			},
		}},
	}
	var calls []string
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	err = RunTurn(ctx, opts, "mock-model",
		[]acp.PromptBlock{{Type: "text", Text: "Call the lookup_weather tool for Paris."}},
		func(ev TurnEvent) {
			if ev.Kind == acp.UpdateToolCall && ev.ToolCall != nil {
				calls = append(calls, ev.ToolCall.Name)
			}
		})
	if err != nil {
		t.Fatalf("turn failed: %v", err)
	}
	if len(calls) == 0 {
		t.Fatalf("the agent did not call the client's tool; calls=%v", calls)
	}
	if !strings.Contains(calls[0], "lookup_weather") {
		t.Errorf("tool call = %q, want the declared tool", calls[0])
	}
	t.Logf("tool calls: %v", calls)
}
