package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"9router/proxy/internal/acp"
	"9router/proxy/internal/acp/opencode"
	"9router/proxy/internal/proxy"
)

// ForwardOpenCodeACP serves OpenAI Chat Completions through the official
// OpenCode CLI over ACP. It is intentionally a separate provider from
// opencode, opencode-go and opencode-zen: no cross-provider aliasing, no
// shared HTTP transport.
func ForwardOpenCodeACP(w http.ResponseWriter, req *Request) error {
	ctx := req.Ctx
	if ctx == nil {
		ctx = context.Background()
	}

	var chat acp.ChatRequest
	if err := json.Unmarshal(req.Body, &chat); err != nil {
		return &proxy.UpstreamError{StatusCode: http.StatusBadRequest, Body: jsonError("opencode-acp: invalid request body: " + err.Error())}
	}
	model := chat.Model
	if model == "" {
		model = req.ModelName
	}
	prompt := acp.BuildPrompt(&chat, acp.DefaultPreamble)

	opts := opencode.TurnOptions{
		Home:      opencodeHome(req),
		WorkDir:   opencodeWorkDir(req),
		MCPTools:  acp.ToolsFromOpenAI(chat.Tools),
		MCPSeeded: seedToolResults(chat.Messages),
		ProxyURL:  req.ProxyURL,
		APIKey:    req.APIKey,
	}
	if v, ok := req.ConnData["opencodePath"].(string); ok && v != "" {
		opts.Binary = v
	}

	release, err := opencode.DefaultManager.Acquire(ctx, "opencode-acp")
	if err != nil {
		return &proxy.UpstreamError{StatusCode: http.StatusServiceUnavailable, Body: jsonError("opencode-acp: " + err.Error())}
	}
	defer release()

	responseID := fmt.Sprintf("chatcmpl-ocacp-%d", time.Now().UnixMilli())
	created := time.Now().Unix()
	var text string
	var thinking string
	var toolCalls []map[string]any
	onEvent := func(ev opencode.TurnEvent) {
		switch ev.Kind {
		case acp.UpdateText:
			text += ev.Text
		case acp.UpdateThinking:
			thinking += ev.Text
		case acp.UpdateToolCall:
			if ev.ToolCall != nil {
				toolCalls = append(toolCalls, map[string]any{
					"id":   ev.ToolCall.ID,
					"type": "function",
					"function": map[string]any{
						"name":      ev.ToolCall.Name,
						"arguments": string(ev.ToolCall.Input),
					},
				})
			}
		}
		if req.ResponseBuf != nil && ev.Text != "" {
			_, _ = req.ResponseBuf.Write([]byte(ev.Text))
		}
	}

	if req.IsStream {
		return runOpenCodeACPStream(ctx, w, req, opts, model, prompt, responseID, created)
	}

	// Non-streaming: accumulate the turn and return one chat.completion.
	if err := opencode.RunTurn(ctx, opts, model, prompt, onEvent); err != nil {
		return opencodeACPError(err)
	}
	message := map[string]any{"role": "assistant", "content": text}
	if thinking != "" {
		message["reasoning_content"] = thinking
	}
	finish := "stop"
	if len(toolCalls) > 0 {
		message["tool_calls"] = toolCalls
		finish = "tool_calls"
	}
	out := map[string]any{
		"id": responseID, "object": "chat.completion", "created": created, "model": model,
		"choices": []map[string]any{{"index": 0, "message": message, "finish_reason": finish}},
	}
	b, err := json.Marshal(out)
	if err != nil {
		return err
	}
	// Route the Chat Completions body through the shared write path so a
	// /v1/messages client gets a Claude Message (req.TranslateResp) instead
	// of a Chat body it cannot parse. onEvent already mirrored the answer
	// text into req.ResponseBuf, so pass a nil buffer here to avoid
	// double-counting.
	return jsonResponse(req.Ctx, w, bytes.NewReader(b), req.TranslateResp, nil)
}
