package chat

import (
	"9router/proxy/internal/log"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/proxy/executor"
	"9router/proxy/internal/translator"
)

// handleGeminiStream processes Gemini stream SSE chunks and translates to OpenAI format.
// The stream drops the first SSE line (model metadata), then translates each content block SSE.
//
// start is when the request reached the handler, not when this function runs:
// it is called after the upstream answered with headers, which on this lane can
// be 30s later. Measuring TTFT from here reported single-digit milliseconds for
// a request whose first byte took half a minute, and the client's tokens/s —
// completion over (total - ttft) — came out an order of magnitude too low.
func (h *ChatHandler) handleGeminiStream(ctx context.Context, w http.ResponseWriter, upstream io.Reader, wireModel string, translateResponse bool, metrics *streamMetrics, start time.Time) error {
	hw := proxy.NewHeartbeatWriter(ctx, w, 0)
	defer func() { _ = hw.Close() }()
	flusher := proxy.WriteSSEHeaders(hw)
	geminiState := &translator.GeminiStreamState{SessionID: handlerutil.GetSessionID(ctx), SignatureModel: wireModel, APIKeyId: func() string {
		if k := requestKeyFromContext(ctx); k != nil {
			return k.ID
		}
		return ""
	}()}
	// A /v1/responses client is one hop further out: Gemini events become
	// OpenAI chunks here and those chunks become Responses events, so the
	// bridge consumes this branch's output instead of the raw writer.
	var bridge *executor.ResponsesBridge
	if translator.NeedsResponsesBridge(ctx) {
		bridge = newResponsesBridge(ctx, hw, flusher, metrics, start)
	}
	// One session per stream so the OpenAI→Claude translation state cannot
	// collide across concurrent requests; always cleared on exit.
	sessionKey := translator.NewSessionKey("gemini-stream")
	defer func() {
		if translateResponse {
			if endChunk := translator.EnsureStreamClosed(sessionKey); len(endChunk) > 0 {
				_, _ = hw.Write(endChunk)
				if flusher != nil {
					flusher.Flush()
				}
			}
		}
		translator.ClearStreamState(sessionKey)
	}()

	var totalChunks int
	var totalBytesWritten int
	err := proxy.ScanStream(upstream, func(chunk []byte) {
		chunkStr := strings.TrimSpace(string(chunk))
		if chunkStr == "" || chunkStr == "[DONE]" {
			return
		}

		// Unwrap antigravity envelope if present (SSE chunks may be wrapped as {"response": {...}})
		unwrapped := translator.UnwrapAntigravityResponse(chunk)

		// Translate each Gemini SSE chunk to OpenAI SSE chunk
		openaiChunk, err := translator.TranslateGeminiChunkToOpenAI(unwrapped, geminiState)
		if err != nil {
			log.Error("gemini", "chunk translate error", "error", err)
			return
		}
		if openaiChunk == nil {
			return
		}

		totalChunks++
		if metrics.TTFT == 0 {
			metrics.TTFT = time.Since(start).Milliseconds()
		}
		_, _ = metrics.ResponseBuf.Write(openaiChunk)

		if bridge != nil {
			bridge.FeedFrames(openaiChunk)
			totalBytesWritten += len(openaiChunk)
			return
		}

		if translateResponse {
			// openaiChunk may have multiple SSE lines -- split and translate each
			for _, sse := range strings.Split(string(openaiChunk), "\n") {
				sse = strings.TrimSpace(sse)
				if !strings.HasPrefix(sse, "data: ") {
					continue
				}
				claudeChunk, tErr := translator.TranslateOpenAIToClaudeStreamSession(sessionKey, []byte(strings.TrimPrefix(sse, "data: ")))
				if tErr != nil {
					log.Error("gemini", "claude translate error", "error", tErr)
					continue
				}
				if claudeChunk == nil {
					continue
				}
				n, _ := hw.Write(claudeChunk)
				totalBytesWritten += n
			}
		} else {
			n, _ := hw.Write(openaiChunk)
			totalBytesWritten += n
		}
		if flusher != nil {
			flusher.Flush()
		}
	})
	if bridge != nil {
		// The upstream is fully drained, so the completion watchdog has nothing
		// left to give up on and must not fire into hw after this returns.
		bridge.StopCompletionWatchdog()
		bridge.Close()
	}
	if !translateResponse && bridge == nil {
		n, _ := hw.Write([]byte("data: [DONE]\n\n"))
		totalBytesWritten += n
		if flusher != nil {
			flusher.Flush()
		}
	}
	log.Info("gemini", "stream ended", "chunks", totalChunks, "bytesWritten", totalBytesWritten, "duration_ms", time.Since(start).Milliseconds(), "err", err)
	// Pull actual accumulated usage (incl. cached tokens) out of the session so
	// the log sees real numbers instead of the fallback estimate.
	if translateResponse {
		if usage := translator.GetStreamUsage(sessionKey); usage != nil {
			translator.SetUsage(ctx, usage)
		}
	} else if geminiState.Usage != nil {
		translator.SetUsage(ctx, geminiState.Usage)
	}
	return err
}

func (h *ChatHandler) handleGeminiNonStream(ctx context.Context, w http.ResponseWriter, upstream io.Reader, wireModel string, translateResp bool, metrics *streamMetrics) error {
	body, err := io.ReadAll(io.LimitReader(upstream, constants.MaxUpstreamBodyBytes))
	if err != nil {
		return fmt.Errorf("read gemini response body: %w", err)
	}

	if metrics != nil {
		_, _ = metrics.ResponseBuf.Write(body)
	}

	var apiKeyID string
	if k := requestKeyFromContext(ctx); k != nil {
		apiKeyID = k.ID
	}
	if wireModel == "" {
		wireModel = translator.RequestedModelFromContext(ctx)
	}
	openaiResp, usage, err := translator.TranslateGeminiResponseToOpenAIWithSession(body, handlerutil.GetSessionID(ctx), wireModel, apiKeyID)
	if err == nil && usage != nil {
		translator.SetUsage(ctx, usage)
	}
	if err != nil {
		// Fallback: write raw body
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
		return nil
	}

	if translator.NeedsResponsesBridge(ctx) {
		// The body is already Chat Completions at this point, so it goes
		// through the same converter the other non-streaming paths use.
		return h.respondAsResponses(ctx, w, openaiResp)
	}

	if translateResp {
		// OpenAI → Claude (Anthropic) format
		claudeResp, claudeUsage, tErr := translator.TranslateOpenAIToClaude(openaiResp, translator.PricingSeedFromContext(ctx))
		if tErr == nil && claudeUsage != nil {
			translator.SetUsage(ctx, claudeUsage)
		}
		if tErr != nil || claudeResp == nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(openaiResp)
			return nil
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(claudeResp)
		return nil
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(openaiResp)
	return nil
}
