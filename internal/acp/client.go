// Package acp implements the Agent Client Protocol (ACP) transport shared by
// the CLI-backed providers (agy-acp, opencode-acp).
//
// ACP is newline-delimited JSON-RPC 2.0 over a child process's stdin/stdout.
// This package owns the protocol mechanics — the JSON-RPC client, the
// session/update parsing and the loopback MCP server that carries a client's
// own tools to the agent — so each provider package only carries what is
// genuinely specific to its CLI.
//
// Nothing here knows about a provider. Provider-specific wire rules stay in
// their own package (AGENTS.md §3.C).
package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"sync/atomic"
)

// RPCMessage is the envelope exchanged with an ACP subprocess.
type RPCMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCError is a JSON-RPC error object.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	return fmt.Sprintf("acp error %d: %s", e.Code, e.Message)
}

// JSON-RPC error codes ACP agents use for protocol-level refusals.
const (
	RPCMethodNotFound = -32601
	RPCInvalidParams  = -32602
)

// Notification is an unsolicited method+params from the agent.
type Notification struct {
	Method string
	Params json.RawMessage
}

// rpcRequest is a pending response correlation entry.
type rpcRequest struct {
	resp chan RPCMessage
}

// Client owns one ACP subprocess and multiplexes JSON-RPC requests and
// notifications. It is safe for one concurrent prompt at a time (ACP's own
// constraint); multiple Clients are spawned for concurrency.
type Client struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	stderr io.ReadCloser

	writeMu sync.Mutex
	mu      sync.Mutex
	pending map[string]*rpcRequest
	nextID  atomic.Int64

	notifyCh chan Notification
	done     chan struct{}
	waitDone chan struct{} // closed after cmd.Wait returns
	errMu    sync.Mutex
	exitErr  error
	// stderrTail holds a bounded tail for diagnostics. Guarded by errMu.
	stderrTail []byte
}

// NewPipeClient wraps an already-connected transport. It is used by callers
// that own the pipes themselves (tests, and transports that read the agent's
// output elsewhere).
func NewPipeClient(stdin io.WriteCloser, stdout io.ReadCloser, stderr io.ReadCloser) *Client {
	c := &Client{
		stdin:    stdin,
		stdout:   stdout,
		stderr:   stderr,
		pending:  make(map[string]*rpcRequest),
		notifyCh: make(chan Notification, 256),
		done:     make(chan struct{}),
		waitDone: make(chan struct{}),
	}
	close(c.waitDone)
	return c
}

// Dispatch feeds one raw JSON-RPC line into the client. A caller that reads
// the agent's output itself (rather than through Start) uses this to hand the
// frames to the client.
func (c *Client) Dispatch(line []byte) {
	c.dispatch(line)
}

// ReadLoop reads the agent's output until it ends. A caller that owns the
// stdout pipe (rather than using Start) starts it itself.
func (c *Client) ReadLoop() {
	c.readLoop()
}

// Start spawns the given command and begins reading its stdout. The caller
// must Close the client when done.
func Start(ctx context.Context, cmd *exec.Cmd) (*Client, error) {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("acp stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("acp stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("acp stderr pipe: %w", err)
	}
	configureProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, fmt.Errorf("acp start: %w", err)
	}
	c := &Client{
		cmd:      cmd,
		stdin:    stdin,
		stdout:   stdout,
		stderr:   stderr,
		pending:  make(map[string]*rpcRequest),
		notifyCh: make(chan Notification, 256),
		done:     make(chan struct{}),
		waitDone: make(chan struct{}),
	}
	go c.readLoop()
	go c.waitLoop()
	go func() {
		// Drain stderr so the child never blocks on a full pipe. Only a
		// bounded tail is kept, for error reporting; no token is logged.
		buf := make([]byte, 32*1024)
		for {
			n, err := stderr.Read(buf)
			if n > 0 {
				c.appendStderr(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	// Watch for cancellation only when the context can fire: the agy warm
	// pool spawns workers on context.Background(), whose Done() is nil and
	// would block this goroutine forever. c.done also wakes the watcher so a
	// client closed before cancellation does not linger.
	if done := ctx.Done(); done != nil {
		go func() {
			select {
			case <-done:
				c.Close()
			case <-c.done:
			}
		}()
	}
	return c, nil
}

func (c *Client) appendStderr(p []byte) {
	c.errMu.Lock()
	defer c.errMu.Unlock()
	if len(c.stderrTail) < 8*1024 {
		c.stderrTail = append(c.stderrTail, p...)
		if len(c.stderrTail) > 8*1024 {
			c.stderrTail = c.stderrTail[:8*1024]
		}
	}
}

func (c *Client) waitLoop() {
	err := c.cmd.Wait()
	c.errMu.Lock()
	c.exitErr = err
	c.errMu.Unlock()
	close(c.waitDone)
	c.closeDone()
}

func (c *Client) closeDone() {
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-c.done:
	default:
		close(c.done)
	}
}

func (c *Client) readLoop() {
	defer c.closeDone()
	// ACP responses carry model rosters and tool schemas; use a generous but
	// bounded line length rather than bufio.Scanner's 64 KiB default.
	r := bufio.NewReaderSize(c.stdout, 64*1024)
	buf := make([]byte, 0, 64*1024)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			buf = append(buf, line...)
			if len(buf) > maxLineBytes {
				buf = buf[len(buf)-maxLineBytes:]
			}
			if bytes.IndexByte(buf, '\n') >= 0 {
				c.dispatch(bytes.TrimSpace(buf))
				buf = buf[:0]
			}
		}
		if err != nil {
			if err != io.EOF {
				c.errMu.Lock()
				c.exitErr = err
				c.errMu.Unlock()
			}
			return
		}
	}
}

const maxLineBytes = 16 << 20

func (c *Client) dispatch(line []byte) {
	var msg RPCMessage
	if err := json.Unmarshal(line, &msg); err != nil {
		return // banner / non-JSON output — ignore
	}
	if msg.Method != "" && len(msg.ID) == 0 {
		select {
		case c.notifyCh <- Notification{Method: msg.Method, Params: msg.Params}:
		default: // bounded queue: drop rather than block the agent
		}
		return
	}
	if len(msg.ID) == 0 {
		return
	}
	key := string(msg.ID)
	c.mu.Lock()
	req := c.pending[key]
	delete(c.pending, key)
	c.mu.Unlock()
	if req != nil {
		select {
		case req.resp <- msg:
		default:
		}
	}
}

// Call sends a JSON-RPC request and waits for the correlated response. It
// fails promptly when the subprocess exits.
func (c *Client) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.nextID.Add(1)
	idBytes, _ := json.Marshal(id)
	reqPayload, err := json.Marshal(struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
		Params  any             `json:"params"`
	}{"2.0", idBytes, method, params})
	if err != nil {
		return nil, fmt.Errorf("acp marshal %s: %w", method, err)
	}
	ch := make(chan RPCMessage, 1)
	c.mu.Lock()
	c.pending[string(idBytes)] = &rpcRequest{resp: ch}
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, string(idBytes))
		c.mu.Unlock()
	}()

	c.writeMu.Lock()
	_, err = fmt.Fprintf(c.stdin, "%s\n", reqPayload)
	c.writeMu.Unlock()
	if err != nil {
		return nil, fmt.Errorf("acp write %s: %w", method, err)
	}

	select {
	case resp := <-ch:
		if resp.Error != nil {
			return nil, resp.Error
		}
		return resp.Result, nil
	case <-c.done:
		return nil, c.ProcessError()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Notify sends a JSON-RPC response to a server-initiated request (e.g. a
// permission prompt), without expecting a reply.
func (c *Client) Notify(id json.RawMessage, result any) error {
	payload, err := json.Marshal(struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  any             `json:"result"`
	}{"2.0", id, result})
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = fmt.Fprintf(c.stdin, "%s\n", payload)
	return err
}

// Notification sends a JSON-RPC notification (no id, no reply expected),
// e.g. session/cancel to abort an in-flight prompt on a pooled worker.
func (c *Client) Notification(method string, params any) error {
	payload, err := json.Marshal(struct {
		JSONRPC string `json:"jsonrpc"`
		Method  string `json:"method"`
		Params  any    `json:"params"`
	}{"2.0", method, params})
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = fmt.Fprintf(c.stdin, "%s\n", payload)
	return err
}

// Notifications exposes the bounded notification queue.
func (c *Client) Notifications() <-chan Notification { return c.notifyCh }

// Done is closed when the subprocess has exited.
func (c *Client) Done() <-chan struct{} { return c.done }

// ProcessError describes why the subprocess is gone. It is exported because a
// caller that owns the client (not this package) reports it.
func (c *Client) ProcessError() error {
	c.errMu.Lock()
	defer c.errMu.Unlock()
	if c.exitErr != nil && len(c.stderrTail) > 0 {
		return fmt.Errorf("acp subprocess exited: %w (stderr: %s)", c.exitErr, string(c.stderrTail))
	}
	if c.exitErr != nil {
		return fmt.Errorf("acp subprocess exited: %w", c.exitErr)
	}
	return fmt.Errorf("acp subprocess exited")
}

// Close terminates the subprocess and releases its pipes. Idempotent. It
// waits for the process to fully exit so callers may delete its executable
// (Windows holds the image file until exit).
func (c *Client) Close() {
	c.closeDone()
	_ = c.stdin.Close()
	_ = c.stdout.Close()
	_ = c.stderr.Close()
	// A pipe client has no process of its own: its owner closes the pipes.
	if c.cmd == nil || c.cmd.Process == nil {
		return
	}
	killProcessTree(c.cmd)
	<-c.waitDone
}
