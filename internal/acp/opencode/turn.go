package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"9router/proxy/internal/acp"
)

// TurnEvent is one observable event from a turn. The executor maps these to
// SSE chunks; callbacks keep this package independent of net/http.
type TurnEvent struct {
	Kind     acp.UpdateKind
	Text     string
	ToolCall *ToolCall
	Done     bool
	Err      error
}

// ToolCall is one tool invocation the agent asked for.
type ToolCall struct {
	ID    string
	Name  string
	Input json.RawMessage
}

// TurnOptions configures one ACP session.
type TurnOptions struct {
	// Binary is the opencode executable path (empty => discover from PATH /
	// OPENCODE_PATH).
	Binary string
	// Home is the isolated home directory for this worker. It holds the
	// gateway's configuration and the CLI's own state.
	Home string
	// WorkDir is the directory the session runs in. The agent's own tools
	// are denied, so it is only the session's cwd.
	WorkDir string
	// MCPTools are exposed to the agent over a loopback MCP server. Empty
	// means the session is text-only.
	MCPTools []acp.MCPTool
	// MCPSeeded maps tool names to prior results for multi-turn tool calls.
	MCPSeeded map[string]string
	// ProxyURL, when set, is the connection's resolved egress proxy: the CLI
	// inherits it through its environment (loopback bypassed, so the tool
	// bridge stays direct). Empty leaves the ambient environment in charge.
	ProxyURL string
	// ConfigContent is the merged gateway configuration, handed to the CLI
	// through OPENCODE_CONFIG_CONTENT. That source loads after the global
	// file and any project configuration, so a project-level opencode.json
	// cannot restore a denied tool. Set by runTurn; callers leave it empty.
	ConfigContent []byte
	// APIKey, when set, is the connection's OpenCode API key, handed to the
	// CLI as OPENCODE_API_KEY. Without any credential the CLI falls back to
	// the shared "public" key whose free-tier bucket is the first thing to
	// exhaust; the ambient environment's key is stripped either way, so the
	// connection's own key is the only one that can reach the child.
	APIKey string
}

// RunTurn runs one prompt on an OpenCode ACP worker and streams updates to
// onEvent until the turn ends.
//
// The worker is spawned per turn: the OpenCode CLI's session carries the
// tools it was started with, and the gateway's tool set is per request, so a
// reused worker would offer the previous caller's tools.
func RunTurn(ctx context.Context, opts TurnOptions, model string, prompt []acp.PromptBlock, onEvent func(TurnEvent)) error {
	bin, err := resolveBinary(opts.Binary)
	if err != nil {
		return err
	}
	bare, ok := ResolveModel(model)
	if !ok {
		return fmt.Errorf("%w: %q", ErrNoModel, model)
	}
	return runTurn(ctx, opts, bin, bare, prompt, onEvent)
}

// runTurn spawns the CLI, opens a session, selects the model and pumps the
// prompt's updates to onEvent.
func runTurn(ctx context.Context, opts TurnOptions, bin, bare string, prompt []acp.PromptBlock, onEvent func(TurnEvent)) error {
	home := opts.Home
	if home == "" {
		home = filepath.Join(os.TempDir(), "9router-opencode-acp-default")
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return fmt.Errorf("create opencode home: %w", err)
	}

	// The loopback MCP server carries the client's own tools. It must live for
	// the whole turn, and its URL is written into the configuration of a
	// disposable per-turn home seeded from the operator's home. The CLI
	// ignores session/new's mcpServers (verified against opencode 2.5.1), so
	// the config file is the delivery that reaches it — giving every turn
	// its own home is what keeps concurrent turns from reading each other's
	// bridge URL out of a shared file.
	var bridge *acp.MCPBridge
	bridgeURL := ""
	if len(opts.MCPTools) > 0 {
		started, err := acp.StartMCPBridge(ctx, opts.MCPTools, opts.MCPSeeded)
		if err != nil {
			return err
		}
		bridge = started
		defer func() { _ = bridge.Close() }()
		bridgeURL = bridge.URL()
	}
	turnHome, cleanupHome, err := seedTurnHome(home)
	if err != nil {
		return err
	}
	defer cleanupHome()
	home = turnHome
	opts.Home = turnHome
	if _, _, err := writeConfig(home, bridgeURL); err != nil {
		return err
	}
	configContent, err := gatewayConfigJSON(bridgeURL)
	if err != nil {
		return err
	}
	opts.ConfigContent = configContent

	cmd := buildCommand(ctx, bin, home, opts)
	client, err := acp.Start(ctx, cmd)
	if err != nil {
		return err
	}
	defer client.Close()

	if _, err := client.Call(ctx, "initialize", map[string]any{
		"protocolVersion":    1,
		"clientInfo":         map[string]any{"name": "9router", "version": "1.0"},
		"clientCapabilities": map[string]any{},
	}); err != nil {
		return classifyError(err)
	}

	sid, models, err := newSession(ctx, client, opts)
	if err != nil {
		return err
	}
	// The CLI's own catalogue is authoritative: it reflects the account the
	// CLI is signed in as and the providers it is configured with, so a paid
	// account's models are served and a model the account cannot run fails
	// loudly instead of being silently swapped for the session's default.
	wire, ok := resolveWireModel(bare, models)
	if !ok {
		return fmt.Errorf("%w: opencode does not offer %q", ErrNoModel, bare)
	}
	if err := selectModel(ctx, client, sid, wire); err != nil {
		return err
	}
	return streamPrompt(ctx, client, sid, prompt, bridge, onEvent)
}

// newSession opens an ACP session. The OpenCode CLI takes the session's
// directory here; its MCP servers come from the configuration of the
// per-turn home (see runTurn), so none are passed again — the CLI ignores
// session/new's mcpServers (verified against opencode 2.5.1), unlike the
// agy lane, which requires them here.
//
// The CLI answers with the model catalogue the session may run, which is the
// authoritative roster: it reflects the signed-in account, so a paid account's
// models are included and a free account's are not.
func newSession(ctx context.Context, client *acp.Client, opts TurnOptions) (string, []string, error) {
	workDir := opts.WorkDir
	if workDir == "" {
		workDir = opts.Home
	}
	res, err := client.Call(ctx, "session/new", map[string]any{
		"cwd":        workDir,
		"mcpServers": []any{},
	})
	if err != nil {
		return "", nil, classifyError(err)
	}
	var session struct {
		SessionID string         `json:"sessionId"`
		Config    []configOption `json:"configOptions"`
	}
	if err := json.Unmarshal(res, &session); err != nil || session.SessionID == "" {
		return "", nil, fmt.Errorf("opencode-acp: session/new returned no sessionId")
	}
	return session.SessionID, sessionModels(session.Config), nil
}

// configOption is one entry of the session's configOptions list. The
// OpenCode CLI publishes the session's settings there: the model is the
// option with id "model", its options being the models the session may run
// (verified against opencode 2.5.1, which answers session/new with a flat
// option: currentValue is the selected model and options are its siblings).
type configOption struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Category     string `json:"category"`
	Type         string `json:"type"`
	CurrentValue string `json:"currentValue"`
	Options      []struct {
		Value string `json:"value"`
		Name  string `json:"name"`
	} `json:"options"`
}

// sessionModels reads the model ids the session advertises. The CLI states
// them as the options of the "model" config option, each namespaced by its
// provider ("opencode/big-pickle").
func sessionModels(options []configOption) []string {
	var models []string
	for _, opt := range options {
		if opt.ID != "model" {
			continue
		}
		for _, choice := range opt.Options {
			if choice.Value != "" {
				models = append(models, choice.Value)
			}
		}
	}
	return models
}

// selectModel switches the session to the requested model.
//
// The OpenCode CLI does not implement session/set_model: it exposes the model
// as a session config option, so the switch is a config option write. The
// option id and the value shape were verified against opencode 2.5.1
// (session/set_config_option with configId "model" and the namespaced model
// id as its value).
func selectModel(ctx context.Context, client *acp.Client, sessionID, model string) error {
	if model == "" {
		return nil
	}
	_, err := client.Call(ctx, "session/set_config_option", map[string]any{
		"sessionId": sessionID,
		"configId":  "model",
		"value":     model,
	})
	if err == nil {
		return nil
	}
	var rpcErr *acp.RPCError
	if errors.As(err, &rpcErr) {
		if rpcErr.Code == acp.RPCMethodNotFound {
			// A build without the config option method keeps the model the
			// session was opened with.
			return nil
		}
		if rpcErr.Code == acp.RPCInvalidParams && strings.Contains(strings.ToLower(rpcErr.Message), "unknown model") {
			return fmt.Errorf("%w: opencode does not offer %q", ErrNoModel, model)
		}
	}
	return classifyError(err)
}

// streamPrompt runs one prompt on an ACP session and pumps the notifications
// to onEvent until the turn ends.
func streamPrompt(ctx context.Context, client *acp.Client, sid string, prompt []acp.PromptBlock, bridge *acp.MCPBridge, onEvent func(TurnEvent)) error {
	promptParams := map[string]any{
		"sessionId": sid,
		"prompt":    prompt,
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	turnCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()

	promptResultCh := make(chan json.RawMessage, 1)
	promptErrCh := make(chan error, 1)
	go func() {
		res, err := client.Call(turnCtx, "session/prompt", promptParams)
		if err != nil {
			promptErrCh <- err
			return
		}
		promptResultCh <- res
	}()

	// The agent reports a fatal fault as ordinary text followed by end_turn,
	// not as a JSON-RPC error. Hold the turn-leading text until real output
	// proves the turn is alive, and turn a lone diagnostic into a classified
	// error instead of a billed empty answer.
	var lead strings.Builder
	leadAlive := false
	// emit checks the caller's context right after every delivered event:
	// onEvent may cancel (client disconnect), and the prompt result can be
	// delivered in the same select iteration. Returning success after that
	// would bill a cancelled turn as a completed one.
	emit := func(ev TurnEvent) error {
		onEvent(ev)
		if err := ctx.Err(); err != nil {
			_ = client.Notification("session/cancel", map[string]any{"sessionId": sid})
			return err
		}
		return nil
	}
	flushLead := func() error {
		if lead.Len() == 0 {
			return nil
		}
		text := lead.String()
		lead.Reset()
		return emit(TurnEvent{Kind: acp.UpdateText, Text: text})
	}
	handleNote := func(note acp.Notification) (bool, error) {
		if note.Method != "session/update" && note.Method != "$/update" {
			return false, nil
		}
		kind, text, _, err := acp.ParseUpdate(note.Params)
		if err != nil {
			return false, nil
		}
		switch kind {
		case acp.UpdateText:
			if text == "" {
				return false, nil
			}
			if leadAlive {
				if err := emit(TurnEvent{Kind: acp.UpdateText, Text: text}); err != nil {
					return true, err
				}
				return false, nil
			}
			lead.WriteString(text)
			if !isAgentDiagnosticPrefix(lead.String()) {
				leadAlive = true
				if err := flushLead(); err != nil {
					return true, err
				}
			}
		case acp.UpdateThinking:
			leadAlive = true
			if err := flushLead(); err != nil {
				return true, err
			}
			if err := emit(TurnEvent{Kind: acp.UpdateThinking, Text: text}); err != nil {
				return true, err
			}
		case acp.UpdateToolCall:
			// The agent's own tools travel over the loopback MCP server, not
			// through session/update. The bridge emits the actual tool call.
			return false, nil
		case acp.UpdateError:
			return true, classifyError(fmt.Errorf("opencode-acp: %s", text))
		case acp.UpdateDone:
			d := strings.TrimSpace(lead.String())
			if !leadAlive {
				if isAgentDiagnostic(d) {
					return true, classifyError(fmt.Errorf("opencode-acp: %s", d))
				}
				if err := flushLead(); err != nil {
					return true, err
				}
			}
			if err := emit(TurnEvent{Kind: acp.UpdateDone, Done: true}); err != nil {
				return true, err
			}
			return true, nil
		}
		return false, nil
	}
	for {
		// select picks a ready channel at random; check cancellation first so
		// a cancelled turn never reports success from a racing prompt result.
		if err := ctx.Err(); err != nil {
			_ = client.Notification("session/cancel", map[string]any{"sessionId": sid})
			return err
		}
		select {
		case <-ctx.Done():
			_ = client.Notification("session/cancel", map[string]any{"sessionId": sid})
			select {
			case cerr := <-promptErrCh: // drain; error irrelevant on cancellation
				_ = cerr
			case <-promptResultCh:
			case <-client.Done():
			case <-time.After(2 * time.Second):
			}
			return ctx.Err()
		case err := <-promptErrCh:
			return classifyError(err)
		case res := <-promptResultCh:
			// client.dispatch() enqueues every preceding session/update into
			// Notifications() before delivering the session/prompt response, so
			// drain all already-queued notifications before finalizing.
		drainNotes:
			for {
				select {
				case note := <-client.Notifications():
					if done, err := handleNote(note); done {
						return err
					}
				default:
					break drainNotes
				}
			}
			text, stop := acp.FinalResult(res)
			if text != "" {
				whole := strings.TrimSpace(lead.String() + text)
				if !leadAlive && isAgentDiagnostic(whole) {
					return classifyError(fmt.Errorf("opencode-acp: %s", whole))
				}
				if err := flushLead(); err != nil {
					return err
				}
				if err := emit(TurnEvent{Kind: acp.UpdateText, Text: text}); err != nil {
					return err
				}
			}
			d := strings.TrimSpace(lead.String())
			if !leadAlive {
				if isAgentDiagnostic(d) {
					return classifyError(fmt.Errorf("opencode-acp: %s", d))
				}
				if err := flushLead(); err != nil {
					return err
				}
			}
			if err := emit(TurnEvent{Kind: acp.UpdateDone, Done: true}); err != nil {
				return err
			}
			return stopReasonError(stop)
		case note := <-client.Notifications():
			if done, err := handleNote(note); done {
				return err
			}
		case call := <-bridgeCalls(bridge):
			if err := flushLead(); err != nil {
				return err
			}
			if err := emit(TurnEvent{Kind: acp.UpdateToolCall, ToolCall: &ToolCall{
				ID: call.ID, Name: call.Name, Input: call.Args,
			}}); err != nil {
				return err
			}
			return nil // turn ends; the client sends the result on the next turn
		case <-client.Done():
			return classifyError(client.ProcessError())
		}
	}
}

// bridgeCalls returns the bridge's call channel, or nil when no bridge is
// active. A nil channel blocks forever in select, which is the desired no-op.
func bridgeCalls(b *acp.MCPBridge) <-chan acp.MCPCall {
	if b == nil {
		return nil
	}
	return b.Calls()
}

// isAgentDiagnostic reports whether a whole turn's text is a fatal fault
// banner rather than model output.
func isAgentDiagnostic(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" {
		return false
	}
	lower := strings.ToLower(t)
	for _, marker := range []string{
		"free usage limit reached",
		"quota exhausted",
		"rate limit",
		"unauthorized",
		"authentication",
		"needs sign-in", "needs sign in", "needs setup",
		"permission denied",
		"account disabled",
		"violation of terms of service",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// isAgentDiagnosticPrefix reports whether buffered turn-leading text could
// still become a fatal banner. Anything else means real model output has
// started and streaming resumes unbuffered.
func isAgentDiagnosticPrefix(buf string) bool {
	t := strings.TrimSpace(buf)
	if t == "" {
		return true
	}
	lower := strings.ToLower(t)
	for _, marker := range []string{
		"free usage limit reached",
		"quota exhausted",
		"rate limit",
		"unauthorized",
		"needs sign-in", "needs sign in", "needs setup",
		"account disabled",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// stopReasonError maps the session's stop reason onto an error. Only a
// refusal is an error; a length stop is the executor's decision.
func stopReasonError(stop string) error {
	switch strings.ToLower(stop) {
	case "refusal":
		return fmt.Errorf("%w: refusal", ErrPolicy)
	default:
		return nil
	}
}

// classifyError maps an upstream error onto the provider's sentinel errors so
// the executor can answer with the right HTTP status.
func classifyError(err error) error {
	if err == nil {
		return nil
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "free usage limit"):
		// The gate's own refusal, distinct from an account quota failure:
		// walking to another egress is the recovery, parking the connection
		// is not.
		return fmt.Errorf("%w: %w: %w", ErrFreeLimit, ErrQuota, err)
	case strings.Contains(msg, "invalid_grant"), strings.Contains(msg, "unauthorized"),
		strings.Contains(msg, "401"), strings.Contains(msg, "login"),
		strings.Contains(msg, "sign-in"), strings.Contains(msg, "sign in"), strings.Contains(msg, "authentication"):
		return fmt.Errorf("%w: %w", ErrAuth, err)
	case strings.Contains(msg, "quota"), strings.Contains(msg, "429"),
		strings.Contains(msg, "rate_limit"), strings.Contains(msg, "rate limit"),
		strings.Contains(msg, "free usage limit reached"):
		return fmt.Errorf("%w: %w", ErrQuota, err)
	case strings.Contains(msg, "403"), strings.Contains(msg, "policy"), strings.Contains(msg, "disabled"),
		strings.Contains(msg, "tos"), strings.Contains(msg, "violation of terms of service"):
		return fmt.Errorf("%w: %w", ErrPolicy, err)
	default:
		return err
	}
}
