package acp

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"
)

// MCPTool is one tool exposed to an agent through the loopback MCP server.
type MCPTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema"`
}

// MCPCall is a tool invocation captured from the agent. The executor turns this
// into an OpenAI tool_calls delta; the client executes it and returns the
// result on the next turn.
type MCPCall struct {
	ID   string
	Name string
	Args json.RawMessage
}

// MCPBridge serves a minimal Streamable-HTTP MCP endpoint on loopback so an
// agent can discover client tools without an external `nc` shim.
type MCPBridge struct {
	server   *http.Server
	listener net.Listener
	mu       sync.Mutex
	tools    []MCPTool
	declared map[string]bool // tool names the request declared
	token    string          // per-bridge secret carried in URL()
	calls    chan MCPCall
	seeded   map[string]string // tool name -> prior result text
}

// StartMCPBridge binds an ephemeral loopback port and serves tools. The bridge
// must be Close'd when the turn ends.
func StartMCPBridge(ctx context.Context, tools []MCPTool, seeded map[string]string) (*MCPBridge, error) {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("mcp loopback listen: %w", err)
	}
	// The bridge URL travels through places other local processes can read
	// (the CLI's session state, earlier the shared config file), so the URL
	// alone must not be enough to enumerate or call tools: each bridge
	// carries its own token, verified on every request.
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("mcp bridge token: %w", err)
	}
	declared := make(map[string]bool, len(tools))
	for _, tool := range tools {
		declared[tool.Name] = true
	}
	b := &MCPBridge{
		listener: ln,
		tools:    tools,
		declared: declared,
		token:    hex.EncodeToString(tokenBytes),
		calls:    make(chan MCPCall, 32),
		seeded:   seeded,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", b.handleMCP)
	b.server = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = b.server.Serve(ln) }()
	return b, nil
}

// URL returns the MCP endpoint URL to pass in session/new's mcpServers
// array. It carries the bridge's token; handleMCP refuses callers without it.
func (b *MCPBridge) URL() string {
	return fmt.Sprintf("http://%s/mcp?token=%s", b.listener.Addr().String(), b.token)
}

// checkAccess reports whether a request may use the bridge, returning the
// HTTP status to refuse with: Forbidden when the request did not arrive for
// this bridge's own loopback address (a browser page reaching the bridge
// through DNS rebinding sends its own Host), Unauthorized when the bridge
// token is missing or wrong.
func (b *MCPBridge) checkAccess(r *http.Request) int {
	host, port, splitErr := net.SplitHostPort(r.Host)
	if splitErr != nil {
		host, port = r.Host, ""
	}
	_, bridgePort, _ := net.SplitHostPort(b.listener.Addr().String())
	loopback := host == "127.0.0.1" || host == "::1" || host == "localhost"
	if !loopback || port != bridgePort {
		return http.StatusForbidden
	}
	if subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("token")), []byte(b.token)) != 1 {
		return http.StatusUnauthorized
	}
	return http.StatusOK
}

// Calls exposes captured tool invocations.
func (b *MCPBridge) Calls() <-chan MCPCall { return b.calls }

// Close shuts down the loopback server.
func (b *MCPBridge) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return b.server.Shutdown(ctx)
}

// mcpRequest is the subset of the MCP JSON-RPC protocol the bridge handles.
type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

// mcpProtocolVersions are the revisions the bridge answers an initialize with.
// The client's requested revision is echoed back when it is one of these, so
// a client that speaks a newer revision than the bridge does not treat the
// connection as unusable (opencode 2.5.1 opens with 2025-11-25 and logs a
// warning for anything older).
var mcpProtocolVersions = map[string]bool{
	"2025-11-25": true,
	"2025-06-18": true,
	"2025-03-26": true,
	"2024-11-05": true,
}

// defaultMCPProtocolVersion is the revision the bridge falls back to.
const defaultMCPProtocolVersion = "2025-06-18"

func (b *MCPBridge) handleMCP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if status := b.checkAccess(r); status != http.StatusOK {
		http.Error(w, http.StatusText(status), status)
		return
	}
	var req mcpRequest
	if json.NewDecoder(r.Body).Decode(&req) != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var result any
	switch req.Method {
	case "initialize":
		result = map[string]any{
			"protocolVersion": b.protocolVersion(req.Params),
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "9router-client-tools", "version": "1.0"},
		}
	case "tools/list":
		b.mu.Lock()
		tools := append([]MCPTool(nil), b.tools...)
		b.mu.Unlock()
		result = map[string]any{"tools": tools}
	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		_ = json.Unmarshal(req.Params, &params)
		// The agent may only invoke tools the request declared. Anything
		// else is a protocol error, never a client tool call.
		if !b.declared[params.Name] {
			writeMCPError(w, req.ID, -32602, "unknown tool "+params.Name)
			return
		}
		args, _ := json.Marshal(params.Arguments)
		callID := fmt.Sprintf("call_%d", time.Now().UnixNano())
		// Return a seeded result if one is available. In that case the client
		// already executed this tool on a previous turn, so do NOT emit a new
		// tool_call — that would restart the round-trip forever on a fresh
		// session. Let the agent consume the result and finish the turn.
		text := "tool call accepted; result delivered on the next turn"
		b.mu.Lock()
		seeded, hasSeed := b.seeded[params.Name]
		if hasSeed {
			text = seeded
		}
		b.mu.Unlock()
		if !hasSeed {
			select {
			case b.calls <- MCPCall{ID: callID, Name: params.Name, Args: args}:
			default:
				// The bound is deliberate; dropping the call silently is
				// not. Report bridge-busy so the agent retries instead of
				// waiting for a result this bridge will never deliver.
				writeMCPError(w, req.ID, -32603, "tool bridge busy; retry the call")
				return
			}
		}
		result = map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}
	case "server/discover":
		// A 2026-07-28 discovery probe. Answering with an error makes the
		// client fall back to the legacy initialize handshake instead of
		// treating the bridge as a server that cannot be used.
		writeMCPError(w, req.ID, -32601, "server/discover is not supported")
		return
	default:
		result = map[string]any{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0",
		"id":      req.ID,
		"result":  result,
	})
}

// protocolVersion echoes the revision the client asked for when the bridge
// speaks it, and otherwise answers the newest one it does.
func (b *MCPBridge) protocolVersion(params json.RawMessage) string {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if json.Unmarshal(params, &p) == nil && mcpProtocolVersions[p.ProtocolVersion] {
		return p.ProtocolVersion
	}
	return defaultMCPProtocolVersion
}

func writeMCPError(w http.ResponseWriter, id json.RawMessage, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error":   map[string]any{"code": code, "message": message},
	})
}

// ToolsFromOpenAI converts OpenAI tool definitions into MCP tools.
func ToolsFromOpenAI(raw json.RawMessage) []MCPTool {
	if len(raw) == 0 {
		return nil
	}
	var defs []struct {
		Type     string `json:"type"`
		Function struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			Parameters  map[string]any `json:"parameters"`
		} `json:"function"`
	}
	if json.Unmarshal(raw, &defs) != nil {
		return nil
	}
	out := make([]MCPTool, 0, len(defs))
	for _, d := range defs {
		schema := d.Function.Parameters
		if schema == nil {
			schema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		out = append(out, MCPTool{Name: d.Function.Name, Description: d.Function.Description, InputSchema: schema})
	}
	return out
}
