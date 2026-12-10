package executor

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"

	"9router/proxy/internal/proxy"
	"9router/proxy/internal/translator"
)

func appendClaudeWebResults(body []byte, calls []hostedWebCall, results []string) ([]byte, error) {
	var request map[string]any
	if err := json.Unmarshal(body, &request); err != nil {
		return nil, err
	}
	messages, _ := request["messages"].([]any)

	var out strings.Builder
	out.WriteString("Web results gathered for the user's request:")
	for i, call := range calls {
		label := "Search"
		if hostedWebKind(call.Name) == "fetch" {
			label = "Page"
		}
		fmt.Fprintf(&out, "\n\n%s %q:\n%s", label, call.Arg, results[i])
	}
	out.WriteString("\n\n")
	out.WriteString(hostedWebResultsInstruction)
	messages = append(messages, map[string]any{
		"role":    "user",
		"content": []any{map[string]any{"type": "text", "text": out.String()}},
	})
	request["messages"] = messages
	return json.Marshal(request, json.Deterministic(true))
}

// openAICompletionToClaudeSSE renders one aggregated OpenAI completion as the
// Claude Messages SSE events a /v1/messages client expects, used only when
// the buffered loop had to replace the final answer. Tool calls that survive
// stripping stay visible as tool_use blocks; a stripped web call leaves text.
func openAICompletionToClaudeSSE(body []byte) []byte {
	var envelope map[string]any
	if json.Unmarshal(body, &envelope) != nil {
		return body
	}
	message := firstChatMessage(body)
	content, _ := message["content"].(string)
	model, _ := envelope["model"].(string)
	id, _ := envelope["id"].(string)
	if !strings.HasPrefix(id, "chatcmpl-") {
		id = "msg_" + id
	}

	var out bytes.Buffer
	emit := func(event string, payload map[string]any) {
		line, err := json.Marshal(payload, json.Deterministic(true))
		if err != nil {
			return
		}
		fmt.Fprintf(&out, "event: %s\ndata: %s\n\n", event, line)
	}
	emit("message_start", map[string]any{
		"type":    "message_start",
		"message": map[string]any{"id": id, "type": "message", "role": "assistant", "model": model, "content": []any{}, "stop_reason": nil, "usage": map[string]any{"input_tokens": 0, "output_tokens": 0}},
	})
	if content != "" {
		emit("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		emit("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": content}})
		emit("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	}
	idx := 0
	if content != "" {
		idx = 1
	}
	calls, _ := message["tool_calls"].([]any)
	for _, rawCall := range calls {
		call, _ := rawCall.(map[string]any)
		fn, _ := call["function"].(map[string]any)
		name, _ := fn["name"].(string)
		args, _ := fn["arguments"].(string)
		callID, _ := call["id"].(string)
		var input map[string]any
		if json.Unmarshal([]byte(args), &input) != nil || input == nil {
			input = map[string]any{}
		}
		emit("content_block_start", map[string]any{
			"type":          "content_block_start",
			"index":         idx,
			"content_block": map[string]any{"type": "tool_use", "id": callID, "name": name, "input": input},
		})
		emit("content_block_stop", map[string]any{"type": "content_block_stop", "index": idx})
		idx++
	}
	stopReason := "end_turn"
	if len(calls) > 0 {
		stopReason = "tool_use"
	}
	emit("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stopReason, "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 0}})
	emit("message_stop", map[string]any{"type": "message_stop"})
	return out.Bytes()
}

// forwardClaudeWebTurn runs the buffered Messages turn and, when the model
// asked for gateway-owned web data, executed rounds before the final answer
// is served in the client's own format. The send function is the lane's own
// transport, and serve renders one buffered round through the lane's ordinary
// Messages tail (streaming translation or non-streaming passthrough).
func forwardClaudeWebTurn(
	w http.ResponseWriter,
	req *Request,
	ctx context.Context,
	send func([]byte) (*http.Response, error),
	body []byte,
	plan *hostedWebPlan,
) error {
	serve := func(raw []byte) error {
		if req.IsStream {
			return handleClaudeMessagesStream(w, req, bytes.NewReader(raw))
		}
		return handleClaudeMessagesNonStream(w, req, bytes.NewReader(raw))
	}
	aggregated, raw, err := bufferedClaudeRound(req, body, send)
	if err != nil {
		// The exchange cannot be continued; the model's own round is still
		// the best available response when it was read.
		if len(raw) > 0 {
			return serve(raw)
		}
		return err
	}
	calls := hostedWebCallsFromMessage(firstChatMessage(aggregated), plan)
	if len(calls) == 0 {
		return serve(raw)
	}
	all, _ := firstChatMessage(aggregated)["tool_calls"].([]any)
	if len(all) != len(calls) {
		// A mixed answer (web call plus a call the client owns) is passed
		// through whole: executing only the web half would leave the
		// assistant turn with a tool call no result answers.
		return serve(raw)
	}
	current := body
	for round := 0; ; round++ {
		results := executeHostedWebCalls(ctx, req, calls)
		next, appendErr := appendClaudeWebResults(current, calls, results)
		if appendErr != nil {
			return serve(raw)
		}
		current = next
		aggregated, raw, err = bufferedClaudeRound(req, current, send)
		if err != nil {
			if len(raw) > 0 {
				return serve(raw)
			}
			return err
		}
		calls = hostedWebCallsFromMessage(firstChatMessage(aggregated), plan)
		if len(calls) == 0 {
			return serve(raw)
		}
		all, _ := firstChatMessage(aggregated)["tool_calls"].([]any)
		if len(all) != len(calls) {
			return serve(raw)
		}
		if round >= hostedWebMaxRounds-1 {
			// The closing round still asks for a tool it cannot show. Keep
			// the model's own text and drop the gateway-owned call.
			stripped := stripHostedWebCalls(aggregated, plan)
			if req.ClaudeClient {
				rendered := openAICompletionToClaudeSSE(stripped)
				if req.IsStream {
					return serveClaudeRaw(w, req, rendered)
				}
				return serveClaudeRaw(w, req, claudeJSONFromOpenAISSE(rendered))
			}
			if req.IsStream {
				return execSSEStream(w, bytes.NewReader(openAIJSONToSSE(stripped, req)), req)
			}
			return jsonResponse(req.Ctx, w, bytes.NewReader(stripped), req.TranslateResp, req.ResponseBuf)
		}
	}
}

// bufferedClaudeRound sends one buffered Messages round and returns both the
// aggregated OpenAI completion the loop inspects and the raw upstream bytes
// it came from, so the final round serves without a second send. A streaming
// upstream is folded through the translator's stream state; a single JSON
// document goes through the non-streaming translation.
func bufferedClaudeRound(req *Request, body []byte, send func([]byte) (*http.Response, error)) (aggregated, raw []byte, err error) {
	resp, serr := send(body)
	if serr != nil {
		return nil, nil, serr
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1*1024*1024))
		return nil, nil, &proxy.UpstreamError{StatusCode: resp.StatusCode, Body: errBody, Header: resp.Header}
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 10*1024*1024))
	if readErr != nil {
		return nil, raw, readErr
	}
	trimmed := bytes.TrimSpace(raw)
	isEventStream := bytes.HasPrefix(trimmed, []byte("data:")) || bytes.HasPrefix(trimmed, []byte("event:"))
	if !isEventStream {
		converted, terr := translator.TranslateClaudeResponseToOpenAI(raw)
		return converted, raw, terr
	}
	// Claude event streams start with `event:` frames; an OpenAI chat stream
	// starts with `data:`. Aggregating the Claude bytes as OpenAI chunks
	// yields an empty completion (usage seen, no choices), so the Claude
	// translation must run first.
	if bytes.HasPrefix(trimmed, []byte("event:")) {
		var buf bytes.Buffer
		state := &translator.ClaudeToOpenAIStreamState{Model: translator.RequestedModelFromContext(req.Ctx)}
		scanErr := proxy.ScanStreamEvents(bytes.NewReader(raw), func(ev proxy.SSEEvent) bool {
			payload := bytes.TrimSpace(ev.Data)
			if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) {
				return true
			}
			out, terr := translator.TranslateClaudeChunkToOpenAI(payload, state)
			if terr == nil && out != nil {
				buf.Write(out)
			}
			return true
		})
		if scanErr != nil {
			return nil, raw, scanErr
		}
		if aggregated, ok := sseToOpenAIJSON(buf.Bytes()); ok {
			return aggregated, raw, nil
		}
		return nil, raw, fmt.Errorf("claude stream did not aggregate")
	}
	if aggregated, ok := sseToOpenAIJSON(raw); ok {
		return aggregated, raw, nil
	}
	return nil, raw, fmt.Errorf("claude stream did not aggregate")
}

// serveClaudeRaw writes buffered Claude Messages bytes in the client's own
// format: streaming raw frames, or one JSON document for a sync caller.
func serveClaudeRaw(w http.ResponseWriter, req *Request, raw []byte) error {
	if req.IsStream {
		return execSSEStream(w, bytes.NewReader(raw), req)
	}
	return jsonResponse(req.Ctx, w, bytes.NewReader(raw), false, req.ResponseBuf)
}

// claudeJSONFromOpenAISSE folds Claude Messages SSE frames into one Messages
// JSON document for a non-streaming /v1/messages caller.
func claudeJSONFromOpenAISSE(raw []byte) []byte {
	var message map[string]any
	var content []any
	var stopReason any
	var usage map[string]any
	_ = proxy.ScanStreamEvents(bytes.NewReader(raw), func(ev proxy.SSEEvent) bool {
		var payload map[string]any
		if json.Unmarshal(ev.Data, &payload) != nil {
			return true
		}
		switch payload["type"] {
		case "message_start":
			if msg, ok := payload["message"].(map[string]any); ok {
				message = msg
			}
		case "content_block_start":
			if block, ok := payload["content_block"].(map[string]any); ok {
				content = append(content, block)
			}
		case "content_block_delta":
			delta, _ := payload["delta"].(map[string]any)
			idx, _ := jsonNumber(payload["index"])
			if text, _ := delta["text"].(string); text != "" && int(idx) < len(content) {
				if block, ok := content[int(idx)].(map[string]any); ok {
					if cur, _ := block["text"].(string); true {
						block["text"] = cur + text
					}
				}
			}
			if partial, _ := delta["partial_json"].(string); partial != "" && int(idx) < len(content) {
				if block, ok := content[int(idx)].(map[string]any); ok {
					if cur, _ := block["partial_json"].(string); true {
						_ = cur
					}
					if input, _ := block["input"].(map[string]any); input != nil {
						_ = json.Unmarshal([]byte(partial), &input)
					}
				}
			}
		case "message_delta":
			if d, ok := payload["delta"].(map[string]any); ok {
				stopReason = d["stop_reason"]
			}
			if u, ok := payload["usage"].(map[string]any); ok {
				usage = u
			}
		}
		return true
	})
	if message == nil {
		return raw
	}
	if content == nil {
		content = []any{}
	}
	message["content"] = content
	if stopReason != nil {
		message["stop_reason"] = stopReason
	}
	if usage != nil {
		message["usage"] = usage
	}
	out, err := json.Marshal(message, json.Deterministic(true))
	if err != nil {
		return raw
	}
	return out
}
