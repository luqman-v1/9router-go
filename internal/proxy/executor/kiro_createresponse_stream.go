package executor

import (
	"context"
	"io"

	json "encoding/json/v2"

	"9router/proxy/internal/proxy"
)

type kiroCRStream struct {
	w       *io.PipeWriter
	ctx     context.Context
	model   string
	id      string
	created int64

	emittedRole bool
	toolIdx     int
	curCallID   string
	openCalls   map[string]bool
	arguedCalls map[string]bool
	hasTools    bool
}

func (s *kiroCRStream) run(upstream io.Reader) error {
	s.openCalls = map[string]bool{}
	s.arguedCalls = map[string]bool{}
	defer func() {
		_, _ = s.w.Write([]byte("data: [DONE]\n\n"))
	}()

	err := proxy.ScanStreamEvents(upstream, func(ev proxy.SSEEvent) bool {
		if s.ctx.Err() != nil {
			return false
		}
		var event map[string]any
		if json.Unmarshal(ev.Data, &event) != nil {
			return true
		}
		if stop := s.process(event); !stop {
			return false
		}
		return true
	})
	if err != nil && s.ctx.Err() == nil {
		// Upstream stream failure surfaces in-band, never as a silent success.
		s.emitChunk(map[string]any{"error": map[string]any{
			"message": err.Error(), "type": "server_error", "code": 502,
		}}, nil, nil)
	}
	return err
}

// process returns false only on a terminal stream error.
func (s *kiroCRStream) process(event map[string]any) bool {
	typeName, _ := event["type"].(string)
	delta, _ := event["delta"].(string)

	switch typeName {
	case "response.output_text.delta":
		if delta != "" {
			s.emitText(delta)
		}
	case "response.reasoning_text.delta", "response.reasoning.delta":
		if delta != "" {
			if !s.emittedRole {
				s.emitChunk(map[string]any{"role": "assistant", "reasoning_content": delta}, nil, nil)
				s.emittedRole = true
			} else {
				s.emitChunk(map[string]any{"reasoning_content": delta}, nil, nil)
			}
		}
	case "response.refusal.delta":
		if delta != "" {
			s.emitText(delta)
		}
	case "response.refusal.done":
		if refusal, ok := event["refusal"].(string); ok && refusal != "" {
			s.emitChunk(map[string]any{"content": refusal}, nil, nil)
		}
	case "response.output_item.added":
		item, _ := event["item"].(map[string]any)
		if itemType, _ := item["type"].(string); itemType == "function_call" {
			s.startToolCall(item)
		}
	case "response.function_call_arguments.delta":
		if delta != "" {
			if s.curCallID != "" {
				s.arguedCalls[s.curCallID] = true
			}
			s.emitChunk(map[string]any{
				"tool_calls": []any{map[string]any{
					"index":    s.toolIdx,
					"function": map[string]any{"arguments": delta},
				}},
			}, nil, nil)
		}
	case "response.output_item.done":
		item, _ := event["item"].(map[string]any)
		if itemType, _ := item["type"].(string); itemType == "function_call" {
			callID := kiroCRCallID(item)
			if s.openCalls[callID] {
				delete(s.openCalls, callID)
				if !s.arguedCalls[callID] {
					delete(s.arguedCalls, callID)
					if args, ok := item["arguments"].(string); ok && args != "" {
						s.emitChunk(map[string]any{
							"tool_calls": []any{map[string]any{
								"index":    s.toolIdx,
								"function": map[string]any{"arguments": args},
							}},
						}, nil, nil)
					}
				}
			}
		}
	case "response.completed", "response.incomplete":
		s.emitCompletion(typeName, event)
	case "error", "response.failed":
		var detail any
		if typeName == "error" {
			detail = event["error"]
		} else {
			if resp, ok := event["response"].(map[string]any); ok {
				detail = resp["error"]
			}
		}
		if detail == nil {
			detail = map[string]any{}
		}
		s.emitChunk(map[string]any{"error": detail}, nil, nil)
		return false
	}
	return true
}

func (s *kiroCRStream) emitText(delta string) {
	if s.emittedRole {
		s.emitChunk(map[string]any{"content": delta}, nil, nil)
		return
	}
	s.emitChunk(map[string]any{"role": "assistant", "content": delta}, nil, nil)
	s.emittedRole = true
}

func kiroCRCallID(item map[string]any) string {
	if id, ok := item["call_id"].(string); ok && id != "" {
		return id
	}
	if id, ok := item["id"].(string); ok {
		return id
	}
	return ""
}

func (s *kiroCRStream) startToolCall(item map[string]any) {
	callID := kiroCRCallID(item)
	s.curCallID = callID
	s.openCalls[callID] = true
	s.hasTools = true
	s.toolIdx++
	name, _ := item["name"].(string)
	s.emitChunk(map[string]any{
		"tool_calls": []any{map[string]any{
			"index": s.toolIdx,
			"id":    callID,
			"type":  "function",
			"function": map[string]any{
				"name": name, "arguments": "",
			},
		}},
	}, nil, nil)
	s.emittedRole = true
}

func (s *kiroCRStream) emitCompletion(typeName string, event map[string]any) {
	resp, _ := event["response"].(map[string]any)
	incomplete := typeName == "response.incomplete"
	if status, ok := resp["status"].(string); ok && status == "incomplete" {
		incomplete = true
	}
	finish := "stop"
	if s.hasTools {
		finish = "tool_calls"
	}
	if incomplete {
		if details, ok := resp["incomplete_details"].(map[string]any); ok {
			reason, _ := details["reason"].(string)
			switch reason {
			case "max_output_tokens", "compaction_required_for_model_handoff":
				finish = "length"
			case "content_filter":
				finish = "content_filter"
			}
		}
	}
	var usage any
	if u, ok := resp["usage"].(map[string]any); ok {
		input := kiroCRTokenCount(u["input_tokens"])
		output := kiroCRTokenCount(u["output_tokens"])
		usage = map[string]any{
			"prompt_tokens": input, "completion_tokens": output, "total_tokens": input + output,
		}
	}
	s.emitChunk(map[string]any{}, &finish, usage)
}

func kiroCRTokenCount(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	default:
		return 0
	}
}

func (s *kiroCRStream) emitChunk(delta map[string]any, finish *string, usage any) {
	chunk := map[string]any{
		"id":      s.id,
		"object":  "chat.completion.chunk",
		"created": s.created,
		"model":   s.model,
		"choices": []any{map[string]any{
			"index": 0, "delta": delta, "finish_reason": finish,
		}},
	}
	if usage != nil {
		chunk["usage"] = usage
	}
	b, err := json.Marshal(chunk)
	if err != nil {
		return
	}
	_, _ = s.w.Write(append(append([]byte("data: "), b...), []byte("\n\n")...))
}
