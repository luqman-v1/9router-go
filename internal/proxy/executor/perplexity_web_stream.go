package executor

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	json "encoding/json/v2"

	"9router/proxy/internal/proxy"
)

// pplxEvent is one decoded event of Perplexity's stream.
type pplxEvent struct {
	backendUUID string
	delta       string
	thinking    string
	done        bool
	err         string
	answer      string
}

// readPplxEvents walks the JSON event stream and yields content as it arrives.
// The stream is `data: {json}` frames separated by blank lines, terminated by
// `event: end_of_stream` or a `[DONE]` payload.
func readPplxEvents(r io.Reader, emit func(pplxEvent) bool) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	var dataLines []string
	fullAnswer := ""
	seenLen := 0
	backendUUID := ""
	seenThinking := map[string]bool{}

	flush := func() bool {
		if len(dataLines) == 0 {
			return true
		}
		payload := strings.TrimSpace(strings.Join(dataLines, "\n"))
		dataLines = nil
		if payload == "" || payload == "[DONE]" {
			return false
		}
		var ev map[string]any
		if json.Unmarshal([]byte(payload), &ev) != nil {
			return true
		}
		if code, ok := ev["error_code"]; ok && code != nil {
			msg, _ := ev["error_message"].(string)
			if msg == "" {
				msg = fmt.Sprintf("Perplexity error: %v", code)
			}
			emit(pplxEvent{err: msg, done: true})
			return false
		}
		if v, ok := ev["backend_uuid"].(string); ok && v != "" {
			backendUUID = v
		}
		blocks, _ := ev["blocks"].([]any)
		for _, blk := range blocks {
			block, ok := blk.(map[string]any)
			if !ok {
				continue
			}
			usage, _ := block["intended_usage"].(string)

			if usage == "pro_search_steps" {
				if plan, ok := block["plan_block"].(map[string]any); ok {
					if steps, ok := plan["steps"].([]any); ok {
						for _, st := range steps {
							step, ok := st.(map[string]any)
							if !ok {
								continue
							}
							switch step["step_type"] {
							case "SEARCH_WEB":
								if web, ok := step["search_web_content"].(map[string]any); ok {
									if queries, ok := web["queries"].([]any); ok {
										for _, q := range queries {
											qm, ok := q.(map[string]any)
											if !ok {
												continue
											}
											if s, _ := qm["query"].(string); s != "" && !seenThinking[s] {
												seenThinking[s] = true
												if !emit(pplxEvent{thinking: "Searching: " + s, backendUUID: backendUUID}) {
													return false
												}
											}
										}
									}
								}
							case "READ_RESULTS":
								if rr, ok := step["read_results_content"].(map[string]any); ok {
									if urls, ok := rr["urls"].([]any); ok {
										for i, u := range urls {
											if i >= 3 {
												break
											}
											if s, _ := u.(string); s != "" && !seenThinking[s] {
												seenThinking[s] = true
												if !emit(pplxEvent{thinking: "Reading: " + s, backendUUID: backendUUID}) {
													return false
												}
											}
										}
									}
								}
							}
						}
					}
				}
			}

			if usage == "plan" {
				if plan, ok := block["plan_block"].(map[string]any); ok {
					if goals, ok := plan["goals"].([]any); ok {
						for _, g := range goals {
							gm, ok := g.(map[string]any)
							if !ok {
								continue
							}
							if s, _ := gm["description"].(string); s != "" && !seenThinking[s] {
								seenThinking[s] = true
								if !emit(pplxEvent{thinking: s, backendUUID: backendUUID}) {
									return false
								}
							}
						}
					}
				}
			}

			if !strings.Contains(usage, "markdown") {
				continue
			}
			mb, ok := block["markdown_block"].(map[string]any)
			if !ok {
				continue
			}
			chunks, _ := mb["chunks"].([]any)
			if len(chunks) == 0 {
				continue
			}
			var joined strings.Builder
			for _, c := range chunks {
				if s, ok := c.(string); ok {
					joined.WriteString(s)
				}
			}
			chunkText := joined.String()
			if progress, _ := mb["progress"].(string); progress == "DONE" {
				fullAnswer = chunkText
				continue
			}
			cumulative := fullAnswer + chunkText
			if len(cumulative) > seenLen {
				delta := cumulative[seenLen:]
				fullAnswer = cumulative
				seenLen = len(cumulative)
				if !emit(pplxEvent{delta: delta, answer: fullAnswer, backendUUID: backendUUID}) {
					return false
				}
			}
		}

		if len(blocks) == 0 {
			if t, ok := ev["text"].(string); ok {
				t = strings.TrimSpace(t)
				if len(t) > seenLen {
					delta := t[seenLen:]
					fullAnswer = t
					seenLen = len(t)
					if !emit(pplxEvent{delta: delta, answer: fullAnswer, backendUUID: backendUUID}) {
						return false
					}
				}
			}
		}

		if final, _ := ev["final"].(bool); final {
			return false
		}
		if status, _ := ev["status"].(string); status == "COMPLETED" {
			return false
		}
		return true
	}

	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			if !flush() {
				emit(pplxEvent{delta: "", answer: fullAnswer, backendUUID: backendUUID, done: true})
				return
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimLeft(strings.TrimPrefix(line, "data:"), " "))
			continue
		}
		if line == "event: end_of_stream" {
			emit(pplxEvent{delta: "", answer: fullAnswer, backendUUID: backendUUID, done: true})
			return
		}
	}
	if len(dataLines) > 0 {
		flush()
	}
	emit(pplxEvent{delta: "", answer: fullAnswer, backendUUID: backendUUID, done: true})
}

// streamPplxAsOpenAI re-emits Perplexity's events as OpenAI chat chunks.
func streamPplxAsOpenAI(ctx context.Context, w http.ResponseWriter, body io.Reader, model string, parsed pplxParsed, req *Request) error {
	flusher := proxy.WriteSSEHeaders(w)
	id := "chatcmpl-pplx-" + randomUUID()[:12]
	created := time.Now().Unix()

	writeChunk := func(delta map[string]any, finish any) {
		chunk := map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created,
			"model": model, "system_fingerprint": nil,
			"choices": []any{map[string]any{
				"index": 0, "delta": delta, "finish_reason": finish, "logprobs": nil,
			}},
		}
		raw, err := json.Marshal(chunk)
		if err != nil {
			return
		}
		// TTFT is the first semantic token: skip the role-only delta above
		// and stamp this chunk when a thinking or content delta is emitted.
		if _, hasContent := delta["content"]; hasContent {
			markTTFT(req.TTFT, req.StartTime)
		} else if _, hasReasoning := delta["reasoning_content"]; hasReasoning {
			markTTFT(req.TTFT, req.StartTime)
		}
		frame := append(append([]byte("data: "), raw...), []byte("\n\n")...)
		if req != nil && req.ResponseBuf != nil {
			_, _ = req.ResponseBuf.Write(frame)
		}
		_, _ = w.Write(frame)
		if flusher != nil {
			flusher.Flush()
		}
	}

	writeChunk(map[string]any{"role": "assistant"}, nil)

	var answer, backendUUID string
	readPplxEvents(body, func(ev pplxEvent) bool {
		if ctx.Err() != nil {
			return false
		}
		if ev.backendUUID != "" {
			backendUUID = ev.backendUUID
		}
		if ev.err != "" {
			writeChunk(map[string]any{"content": "[Error: " + ev.err + "]"}, nil)
			return false
		}
		if ev.thinking != "" {
			writeChunk(map[string]any{"reasoning_content": ev.thinking + "\n"}, nil)
			return true
		}
		if ev.done {
			answer = ev.answer
			return false
		}
		if ev.answer != "" {
			answer = ev.answer
		}
		if ev.delta != "" {
			if cleaned := cleanPplxResponse(ev.delta, false); cleaned != "" {
				writeChunk(map[string]any{"content": cleaned}, nil)
			}
		}
		return true
	})

	writeChunk(map[string]any{}, "stop")
	_, _ = w.Write([]byte("data: [DONE]\n\n"))
	if flusher != nil {
		flusher.Flush()
	}
	pplxSessionStore(parsed.history, parsed.current, cleanPplxResponse(answer, true), backendUUID)
	return nil
}

// replayPplxAsOpenAI aggregates the stream into one chat.completion.
func replayPplxAsOpenAI(ctx context.Context, w http.ResponseWriter, body io.Reader, model string, parsed pplxParsed) error {
	var answer, backendUUID string
	var thinking []string
	readPplxEvents(body, func(ev pplxEvent) bool {
		if ctx.Err() != nil {
			return false
		}
		if ev.backendUUID != "" {
			backendUUID = ev.backendUUID
		}
		if ev.err != "" {
			writeOpenAIError(w, http.StatusBadGateway, ev.err)
			return false
		}
		if ev.thinking != "" {
			thinking = append(thinking, ev.thinking)
			return true
		}
		if ev.done {
			answer = ev.answer
			return false
		}
		if ev.answer != "" {
			answer = ev.answer
		}
		return true
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}

	answer = cleanPplxResponse(answer, true)
	pplxSessionStore(parsed.history, parsed.current, answer, backendUUID)

	msg := map[string]any{"role": "assistant", "content": answer}
	if len(thinking) > 0 {
		msg["reasoning_content"] = strings.Join(thinking, "\n")
	}
	promptTokens := (len(parsed.current) + 3) / 4
	completionTokens := (len(answer) + 3) / 4
	payload := map[string]any{
		"id": "chatcmpl-pplx-" + randomUUID()[:12], "object": "chat.completion",
		"created": time.Now().Unix(), "model": model, "system_fingerprint": nil,
		"choices": []any{map[string]any{
			"index": 0, "message": msg, "finish_reason": "stop", "logprobs": nil,
		}},
		"usage": map[string]any{
			"prompt_tokens": promptTokens, "completion_tokens": completionTokens,
			"total_tokens": promptTokens + completionTokens,
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	_, err = w.Write(raw)
	return err
}

// writeOpenAIError answers in the shape every OpenAI client understands.
func writeOpenAIError(w http.ResponseWriter, status int, message string) {
	raw, _ := json.Marshal(map[string]any{
		"error": map[string]any{"message": message, "type": "upstream_error"},
	})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}
