package executor

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
)

// ForwardWindsurf routes completions through Codeium's gRPC-web chat endpoint
// (port of open-sse/executors/windsurf.js).
//
// Wire protocol: gRPC-web over HTTPS (Content-Type: application/grpc-web+proto),
// service exa.language_server_pb.LanguageServerService / GetChatMessage. The
// request body is a hand-rolled protobuf GetChatMessageRequest wrapped in a
// gRPC-web frame (0x00 flag + big-endian length + payload); the response is a
// stream of gRPC-web frames carrying CompletionChunk messages (field 1 = text
// content, field 3 = done+usage, field 4 = error). Auth is the Codeium apiKey,
// placed both in the Bearer header and in Metadata.api_key.

const (
	wsChatURL  = "https://server.codeium.com/exa.language_server_pb.LanguageServerService/GetChatMessage"
	wsIDEName  = "windsurf"
	wsIDEVers  = "3.14.0"
	wsExtVers  = "3.14.0"
	wsLocale   = "en-US"
	wsReadSize = 32 << 10
)

// wsModelAliases maps dashboard catalog model names to Windsurf wire names.
func wsModelAliases() map[string]string {
	return map[string]string{
		"swe-1.6-fast": "swe-1-6-fast", "swe-1.6": "swe-1-6",
		"swe-1.5-fast": "swe-1-5-fast", "swe-1.5": "swe-1-5",
		"claude-opus-4.7-max": "claude-opus-4-7-max", "claude-opus-4.7-xhigh": "claude-opus-4-7-xhigh",
		"claude-opus-4.7-high": "claude-opus-4-7-high", "claude-opus-4.7-medium": "claude-opus-4-7-medium",
		"claude-opus-4.7-low": "claude-opus-4-7-low", "claude-opus-4.7-review": "opus-4-7-review",
		"claude-sonnet-4.6-thinking-1m": "claude-sonnet-4-6-thinking-1m", "claude-sonnet-4.6-1m": "claude-sonnet-4-6-1m",
		"claude-sonnet-4.6-thinking": "claude-sonnet-4-6-thinking", "claude-sonnet-4.6": "claude-sonnet-4-6",
		"claude-opus-4.6-thinking": "claude-opus-4-6-thinking", "claude-opus-4.6": "claude-opus-4-6",
		"claude-opus-4.5-thinking": "MODEL_CLAUDE_4_5_OPUS_THINKING", "claude-opus-4.5": "MODEL_CLAUDE_4_5_OPUS",
		"claude-sonnet-4.5-thinking": "MODEL_PRIVATE_3", "claude-sonnet-4.5": "MODEL_PRIVATE_2",
		"claude-haiku-4.5":   "MODEL_PRIVATE_11",
		"gpt-5.5-xhigh-fast": "gpt-5-5-xhigh-priority", "gpt-5.5-high-fast": "gpt-5-5-high-priority",
		"gpt-5.5-medium-fast": "gpt-5-5-medium-priority", "gpt-5.5-low-fast": "gpt-5-5-low-priority",
		"gpt-5.5-none-fast": "gpt-5-5-none-priority", "gpt-5.5-xhigh": "gpt-5-5-xhigh",
		"gpt-5.5-high": "gpt-5-5-high", "gpt-5.5-medium": "gpt-5-5-medium",
		"gpt-5.5-low": "gpt-5-5-low", "gpt-5.5-none": "gpt-5-5-none",
		"gpt-5.5-review": "gpt-5-5-review", "gpt-5.5": "gpt-5-5-medium",
		"gpt-5.4-xhigh-fast": "gpt-5-4-xhigh-priority", "gpt-5.4-high-fast": "gpt-5-4-high-priority",
		"gpt-5.4-medium-fast": "gpt-5-4-medium-priority", "gpt-5.4-low-fast": "gpt-5-4-low-priority",
		"gpt-5.4-none-fast": "gpt-5-4-none-priority", "gpt-5.4-xhigh": "gpt-5-4-xhigh",
		"gpt-5.4-high": "gpt-5-4-high", "gpt-5.4-medium": "gpt-5-4-medium",
		"gpt-5.4-low": "gpt-5-4-low", "gpt-5.4-none": "gpt-5-4-none",
		"gpt-5.4-mini-xhigh": "gpt-5-4-mini-xhigh", "gpt-5.4-mini-high": "gpt-5-4-mini-high",
		"gpt-5.4-mini-medium": "gpt-5-4-mini-medium", "gpt-5.4-mini-low": "gpt-5-4-mini-low",
		"gpt-5.4":                  "gpt-5-4-medium",
		"gpt-5.3-codex-xhigh-fast": "gpt-5-3-codex-xhigh-priority", "gpt-5.3-codex-high-fast": "gpt-5-3-codex-high-priority",
		"gpt-5.3-codex-medium-fast": "gpt-5-3-codex-medium-priority", "gpt-5.3-codex-low-fast": "gpt-5-3-codex-low-priority",
		"gpt-5.3-codex-xhigh": "gpt-5-3-codex-xhigh", "gpt-5.3-codex-high": "gpt-5-3-codex-high",
		"gpt-5.3-codex-medium": "gpt-5-3-codex-medium", "gpt-5.3-codex-low": "gpt-5-3-codex-low",
		"gpt-5.3-codex": "gpt-5-3-codex-medium",
		"gpt-5.2-xhigh": "MODEL_GPT_5_2_XHIGH", "gpt-5.2-high": "MODEL_GPT_5_2_HIGH",
		"gpt-5.2-medium": "MODEL_GPT_5_2_MEDIUM", "gpt-5.2-low": "MODEL_GPT_5_2_LOW",
		"gpt-5.2-none": "MODEL_GPT_5_2_NONE", "gpt-5.2": "MODEL_GPT_5_2_MEDIUM",
		"gpt-5":   "gpt-5",
		"gpt-4.1": "MODEL_CHAT_GPT_4_1_2025_04_14", "gpt-4.1-mini": "gpt-4.1-mini",
		"gpt-4o":              "MODEL_CHAT_GPT_4O_2024_08_06",
		"gemini-3.1-pro-high": "gemini-3-1-pro-high", "gemini-3.1-pro-low": "gemini-3-1-pro-low",
		"gemini-3.1-pro":        "gemini-3-1-pro-high",
		"gemini-3.0-flash-high": "MODEL_GOOGLE_GEMINI_3_0_FLASH_HIGH", "gemini-3.0-flash-medium": "MODEL_GOOGLE_GEMINI_3_0_FLASH_MEDIUM",
		"gemini-3.0-flash-low": "MODEL_GOOGLE_GEMINI_3_0_FLASH_LOW", "gemini-3.0-flash-minimal": "MODEL_GOOGLE_GEMINI_3_0_FLASH_MINIMAL",
		"gemini-3.0-flash": "MODEL_GOOGLE_GEMINI_3_0_FLASH_HIGH", "gemini-2.5-pro": "MODEL_GOOGLE_GEMINI_2_5_PRO",
		"deepseek-v4": "deepseek-v4", "kimi-k2.6": "kimi-k2-6", "kimi-k2.5": "kimi-k2-5",
		"glm-5.1": "glm-5-1",
	}
}

func resolveWsModelID(model string) string {
	if v, ok := wsModelAliases()[model]; ok {
		return v
	}
	return model
}

// ─── Minimal protobuf encoder (wire types 0=varint, 2=length-delimited) ─────

func ForwardWindsurf(w http.ResponseWriter, req *Request) error {
	var oreq struct {
		Model    string           `json:"model"`
		Messages []jsontext.Value `json:"messages"`
	}
	if err := json.Unmarshal(req.Body, &oreq); err != nil {
		return fmt.Errorf("parse body: %w", err)
	}

	ctx := req.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	url := strings.TrimRight(req.Config.BaseURL, "/")
	if url == "" {
		url = wsChatURL
	}

	wsMessages := wsOpenAIMessagesToWs(oreq.Messages)
	if len(wsMessages) == 0 {
		wsMessages = [][]byte{wsChatMessage("user", "", "")}
	}
	proto := wsGetChatMessageRequest(req.APIKey, resolveWsModelID(oreq.Model), wsMessages)
	framed := wsGRPCWebFrame(proto)

	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(framed))
	if err != nil {
		return err
	}
	hreq.Header.Set("Content-Type", "application/grpc-web+proto")
	hreq.Header.Set("Accept", "application/grpc-web+proto")
	if req.APIKey != "" {
		hreq.Header.Set("Authorization", "Bearer "+req.APIKey)
	}
	hreq.Header.Set("User-Agent", "windsurf/"+wsIDEVers)
	hreq.Header.Set("X-Grpc-Web", "1")
	// The operator's Custom Headers are applied last so they win over every
	// default above, matching ForwardOpenAI's order.
	for k, v := range providers.ApplyHeaderOverrides(nil, req.Config.HeaderOverrides) {
		hreq.Header.Set(k, v)
	}

	resp, err := req.Client.Do(hreq)
	if err != nil {
		return &proxy.UpstreamError{StatusCode: http.StatusBadGateway, Body: []byte(`{"error":{"message":"windsurf: ` + err.Error() + `","type":"api_error"}}`)}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return &proxy.UpstreamError{StatusCode: resp.StatusCode, Body: body}
	}

	responseID := fmt.Sprintf("chatcmpl-ws-%d", time.Now().UnixMilli())
	created := time.Now().Unix()
	roleEmitted := false
	var totalText strings.Builder
	var hadError string
	var promptTokens, completionTokens int

	if req.IsStream {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		flusher, _ := w.(http.Flusher)
		emit := func(chunk map[string]any) error {
			markTTFT(req.TTFT, req.StartTime)
			b, jerr := json.Marshal(chunk)
			if jerr != nil {
				return jerr
			}
			frame := []byte("data: " + string(b) + "\n\n")
			if req.ResponseBuf != nil {
				_, _ = req.ResponseBuf.Write(frame)
			}
			if _, werr := w.Write(frame); werr != nil {
				return werr
			}
			if flusher != nil {
				flusher.Flush()
			}
			return nil
		}
		onFrame := func(flag byte, payload []byte) bool {
			if flag == 0x80 {
				if m := wsGRPCStatus(payload); m != "" {
					hadError = m
				}
				return true
			}
			if flag != 0x00 {
				return true
			}
			c := wsDecodeCompletionChunk(payload)
			switch c.kind {
			case "content":
				if c.text == "" {
					return true
				}
				if !roleEmitted {
					if err := emit(map[string]any{"id": responseID, "object": "chat.completion.chunk", "created": created, "model": oreq.Model, "choices": []map[string]any{{"index": 0, "delta": map[string]any{"role": "assistant", "content": ""}, "finish_reason": nil}}}); err != nil {
						hadError = "windsurf stream: " + err.Error()
						return false
					}
					roleEmitted = true
				}
				if err := emit(map[string]any{"id": responseID, "object": "chat.completion.chunk", "created": created, "model": oreq.Model, "choices": []map[string]any{{"index": 0, "delta": map[string]any{"content": c.text}, "finish_reason": nil}}}); err != nil {
					hadError = "windsurf stream: " + err.Error()
					return false
				}
			case "done":
				promptTokens = c.promptTokens
				completionTokens = c.completionTokens
			case "error":
				hadError = c.message
			}
			return true
		}
		if err := wsReadFrames(ctx, resp.Body, onFrame); err != nil {
			_ = emit(map[string]any{"id": responseID, "object": "chat.completion.chunk", "created": created, "model": oreq.Model, "error": map[string]any{"message": "windsurf: " + err.Error(), "type": "windsurf_error"}})
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return nil
		}

		if hadError != "" {
			_ = emit(map[string]any{"error": map[string]any{"message": hadError, "type": "windsurf_error", "code": "upstream_error"}})
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return nil
		}
		finish := map[string]any{"id": responseID, "object": "chat.completion.chunk", "created": created, "model": oreq.Model, "choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}}}
		if promptTokens > 0 || completionTokens > 0 {
			finish["usage"] = map[string]any{"prompt_tokens": promptTokens, "completion_tokens": completionTokens, "total_tokens": promptTokens + completionTokens}
		}
		if err := emit(finish); err != nil {
			return err
		}
		_, err = w.Write([]byte("data: [DONE]\n\n"))
		return err
	}

	// Non-streaming: aggregate text across frames into a single chat.completion.
	if err := wsReadFrames(ctx, resp.Body, func(flag byte, payload []byte) bool {
		if flag == 0x80 {
			if m := wsGRPCStatus(payload); m != "" {
				hadError = m
			}
			return true
		}
		if flag != 0x00 {
			return true
		}
		c := wsDecodeCompletionChunk(payload)
		switch c.kind {
		case "content":
			totalText.WriteString(c.text)
		case "done":
			promptTokens = c.promptTokens
			completionTokens = c.completionTokens
		case "error":
			hadError = c.message
		}
		return true
	}); err != nil {
		return &proxy.UpstreamError{StatusCode: http.StatusBadGateway, Body: wsJSONError("windsurf: " + err.Error())}
	}
	if hadError != "" {
		return &proxy.UpstreamError{StatusCode: http.StatusBadGateway, Body: wsJSONError(hadError)}
	}
	out := map[string]any{
		"id":      responseID,
		"object":  "chat.completion",
		"created": created,
		"model":   oreq.Model,
		"choices": []map[string]any{{"index": 0, "message": map[string]any{"role": "assistant", "content": totalText.String()}, "finish_reason": "stop"}},
	}
	if promptTokens > 0 || completionTokens > 0 {
		out["usage"] = map[string]any{"prompt_tokens": promptTokens, "completion_tokens": completionTokens, "total_tokens": promptTokens + completionTokens}
	}
	b, jerr := json.Marshal(out)
	if jerr != nil {
		return jerr
	}
	w.Header().Set("Content-Type", "application/json")
	_, err = w.Write(b)
	return err
}

// wsGRPCStatus parses a gRPC-web trailer frame payload; returns "" when OK.
