package agy

import (
	"context"
	"encoding/json"
	"os/exec"

	"9router/proxy/internal/acp"
)

// The ACP transport is shared with the other CLI-backed ACP provider
// (internal/acp/opencode). This file is the agy-side view of it: the names
// the agy package and its executor use, so the provider-specific code keeps
// reading the way it did.

type (
	// Client is the ACP JSON-RPC client.
	Client = acp.Client
	// Notification is an unsolicited method+params from the agent.
	Notification = acp.Notification
	// RPCError is a JSON-RPC error object.
	RPCError = acp.RPCError
	// SessionUpdate is the notification payload relevant to streaming.
	SessionUpdate = acp.SessionUpdate
	// UpdateKind classifies an ACP update for the executor.
	UpdateKind = acp.UpdateKind
	// MCPTool is one tool exposed to the agent over the loopback MCP server.
	MCPTool = acp.MCPTool
	// MCPCall is a tool invocation captured from the agent.
	MCPCall = acp.MCPCall
	// MCPBridge serves the loopback MCP server.
	MCPBridge = acp.MCPBridge
	// PromptBlock is one ACP content block.
	PromptBlock = acp.PromptBlock
	// ChatRequest is the subset of an OpenAI Chat Completions body the ACP
	// adapter needs.
	ChatRequest = acp.ChatRequest
	// ChatMessage is one message of the OpenAI history.
	ChatMessage = acp.ChatMessage
)

// The update kinds the executor switches on.
const (
	UpdateIgnore          = acp.UpdateIgnore
	UpdateText            = acp.UpdateText
	UpdateThinking        = acp.UpdateThinking
	UpdateToolCall        = acp.UpdateToolCall
	UpdateDone            = acp.UpdateDone
	UpdateError           = acp.UpdateError
	jsonRPCMethodNotFound = acp.RPCMethodNotFound
	jsonRPCInvalidParams  = acp.RPCInvalidParams
)

// Start spawns the given command and begins reading its stdout.
func Start(ctx context.Context, cmd *exec.Cmd) (*Client, error) { return acp.Start(ctx, cmd) }

// StartMCPBridge binds an ephemeral loopback port and serves tools.
func StartMCPBridge(ctx context.Context, tools []MCPTool, seeded map[string]string) (*MCPBridge, error) {
	return acp.StartMCPBridge(ctx, tools, seeded)
}

// ToolsFromOpenAI converts OpenAI tool definitions into MCP tools.
func ToolsFromOpenAI(raw json.RawMessage) []MCPTool { return acp.ToolsFromOpenAI(raw) }

// ParseUpdate interprets a session/update notification.
func ParseUpdate(raw json.RawMessage) (UpdateKind, string, SessionUpdate, error) {
	return acp.ParseUpdate(raw)
}

// FinalResult extracts text and stopReason from a session/prompt response.
func FinalResult(raw json.RawMessage) (string, string) { return acp.FinalResult(raw) }
