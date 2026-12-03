package chat

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	internalproxy "9router/proxy/internal/proxy"
	"9router/proxy/internal/translator"
)

// Gemini API surface: GET /v1beta/models and
// POST /v1beta/models/{model}:generateContent|:streamGenerateContent.
//
// A Gemini SDK (the @google/genai client, the Python SDK, curl) speaks this
// protocol and nothing else. The gateway routed everything else but had no such
// route, so a Gemini client could not use it at all — the gap the audit called
// the most visible of the remaining ones.
//
// The shape of the handler is a translation sandwich: the Gemini body becomes a
// Chat body, the existing Chat pipeline answers it, and the answer becomes a
// GenerateContentResponse. Every part of the gateway a Chat request gets —
// model resolution, combos, key policy, fallback, usage accounting — therefore
// applies unchanged.

// GeminiPathAction extracts the model and the action from a v1beta path suffix.
// Accepted forms:
//
//	models/{model}:generateContent
//	models/{model}:streamGenerateContent
//	models/{provider}/{model}:generateContent
func GeminiPathAction(suffix string) (model string, stream bool, ok bool) {
	suffix = strings.TrimPrefix(suffix, "/")
	suffix = strings.TrimPrefix(suffix, "models/")
	if suffix == "" {
		return "", false, false
	}
	// The action is the last colon segment. A model id never contains one.
	idx := strings.LastIndexByte(suffix, ':')
	if idx <= 0 {
		return "", false, false
	}
	action := suffix[idx+1:]
	name := suffix[:idx]
	switch {
	case strings.HasPrefix(action, "streamGenerateContent"):
		return name, true, true
	case strings.HasPrefix(action, "generateContent"):
		return name, false, true
	default:
		return "", false, false
	}
}

// GeminiListResponse is what GET /v1beta/models answers: the Gemini SDK reads
// `models[].name` and `supportedGenerationMethods`.
type GeminiListResponse struct {
	Models []GeminiListModel `json:"models"`
}

// GeminiListModel is one entry of that list.
type GeminiListModel struct {
	Name                       string   `json:"name"`
	DisplayName                string   `json:"displayName,omitempty"`
	Description                string   `json:"description,omitempty"`
	Version                    string   `json:"version,omitempty"`
	InputTokenLimit            int      `json:"inputTokenLimit,omitempty"`
	OutputTokenLimit           int      `json:"outputTokenLimit,omitempty"`
	SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
}

// HandleGeminiListModels serves GET /v1beta/models.
//
// The SDK calls this before it will send a turn. Without it a Gemini client
// reports "no models available" and never tries one.
func (h *ChatHandler) HandleGeminiListModels(w http.ResponseWriter, r *http.Request) {
	result := h.buildModelsListResult(r.Context(), modelsListModeFromQuery(r))
	visible, err := h.filterModelsByAccess(requestKey(r), result.Models)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	out := GeminiListResponse{Models: make([]GeminiListModel, 0, len(visible))}
	for _, m := range visible {
		// The SDK addresses a model by the id it was given, so the published
		// name carries the provider prefix the gateway routes on.
		id := m.ID
		if id == "" {
			continue
		}
		out.Models = append(out.Models, GeminiListModel{
			Name:        "models/" + id,
			DisplayName: id,
			Description: "Routed by 9router",
			SupportedGenerationMethods: []string{
				"generateContent",
				"streamGenerateContent",
			},
		})
	}
	handlerutil.WriteJSON(w, http.StatusOK, out)
}

// geminiSSEKeepAliveFrame is the empty SSE frame the native Gemini lane sends
// while it waits: google.golang.org/genai's iterateResponseStream skips empty
// frames but aborts with "invalid stream chunk" on an SSE comment line
// (CLIProxyAPI 173baf1de prior art — not decolua parity). Every OpenAI/Claude
// lane keeps ": keep-alive\n\n".
var geminiSSEKeepAliveFrame = []byte("\n\n")

// geminiKeepAliveIntervalNs overrides the /v1beta keep-alive period; 0 keeps
// internalproxy.DefaultHeartbeatInterval. Test-only.
//
// The tick loop skips a tick whose stream was written within the interval, so a
// 15s period emits the first keep-alive on the *second* tick, ~30s in — which
// was exactly the deadline the keep-alive test waited out. Under -race on a
// loaded runner that write lands after the deadline and the test fails on
// timing rather than on behaviour. Letting the test drive the period to
// milliseconds keeps it off the wall clock without changing the shipped 15s
// heartbeat. Atomic because a stream from the previous test may still be
// reading it while the next test installs a value.
var geminiKeepAliveIntervalNs atomic.Int64

// geminiKeepAliveInterval is the period to hand the heartbeat writer.
func geminiKeepAliveInterval() time.Duration {
	return time.Duration(geminiKeepAliveIntervalNs.Load())
}

// HandleGeminiGenerateContent serves the two POST actions.
func (h *ChatHandler) HandleGeminiGenerateContent(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer func() { _ = r.Body.Close() }()

	suffix := strings.TrimPrefix(r.URL.Path, "/v1beta/models/")
	model, stream, ok := GeminiPathAction(suffix)
	if !ok {
		handlerutil.WriteJSON(w, http.StatusNotFound, map[string]any{
			"error": map[string]any{
				"code":    404,
				"message": "unknown model action: " + suffix,
				"status":  "NOT_FOUND",
			},
		})
		return
	}

	chatBody, err := translator.GeminiClientToChatRequest(body, model, stream)
	if err != nil {
		writeGeminiError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
		return
	}

	if stream {
		sw := newGeminiStreamWriter(r.Context(), w, model)
		defer sw.closeHeartbeat()
		inner := r.Clone(r.Context())
		inner.Body = io.NopCloser(bytes.NewReader(chatBody))
		inner.ContentLength = int64(len(chatBody))
		inner.URL.Path = "/v1/chat/completions"
		inner.Header.Set("Content-Type", "application/json")

		func() {
			defer func() {
				if rec := recover(); rec != nil {
					log.Error("gemini-v1beta", "chat pipeline panicked", "error", rec)
				}
			}()
			h.HandleChatCompletions(sw, inner)
		}()

		if sw.status == 0 {
			writeGeminiError(w, http.StatusBadGateway, "INTERNAL", "upstream produced no response")
			return
		}
		if sw.status != http.StatusOK {
			writeGeminiError(w, sw.status, geminiStatusName(sw.status), strings.TrimSpace(sw.errBuf.String()))
			return
		}
		sw.finish()
		return
	}

	// Non-streaming: capture full response and convert
	capture := &geminiCaptureWriter{header: http.Header{}}
	inner := r.Clone(r.Context())
	inner.Body = io.NopCloser(bytes.NewReader(chatBody))
	inner.ContentLength = int64(len(chatBody))
	inner.URL.Path = "/v1/chat/completions"
	inner.Header.Set("Content-Type", "application/json")

	func() {
		defer func() {
			if rec := recover(); rec != nil {
				log.Error("gemini-v1beta", "chat pipeline panicked", "error", rec)
			}
		}()
		h.HandleChatCompletions(capture, inner)
	}()

	if capture.status == 0 {
		writeGeminiError(w, http.StatusBadGateway, "INTERNAL", "upstream produced no response")
		return
	}
	if capture.status != http.StatusOK {
		writeGeminiError(w, capture.status, geminiStatusName(capture.status), capture.detail())
		return
	}

	converted, err := translator.ChatResponseToGemini(capture.buf.Bytes(), model)
	if err != nil {
		writeGeminiError(w, http.StatusBadGateway, "INTERNAL", err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(converted)
}

// geminiStreamWriter streams translated Gemini SSE frames directly to the client
// as chunks arrive from upstream, without buffering the entire body.
//
// After the 200 commits, every downstream write and flush goes through hb and
// never through w: the heartbeat ticker writes the same response from its own
// goroutine, and two writers on one http.ResponseWriter with no shared lock is
// a data race on the response's own state. hb is that lock.
type geminiStreamWriter struct {
	w      http.ResponseWriter
	model  string
	header http.Header

	status      int
	headersSent bool
	hb          *internalproxy.HeartbeatWriter
	ctx         context.Context
	lineBuf     bytes.Buffer
	errBuf      bytes.Buffer
}

func newGeminiStreamWriter(ctx context.Context, w http.ResponseWriter, model string) *geminiStreamWriter {
	return &geminiStreamWriter{
		w:      w,
		model:  model,
		header: make(http.Header),
		ctx:    ctx,
	}
}

func (s *geminiStreamWriter) Header() http.Header {
	return s.header
}

func (s *geminiStreamWriter) WriteHeader(status int) {
	if s.status == 0 {
		s.status = status
	}
	if status == http.StatusOK && !s.headersSent {
		s.w.Header().Set("Content-Type", "text/event-stream")
		s.w.Header().Set("Cache-Control", "no-cache")
		s.w.Header().Set("Connection", "keep-alive")
		// The heartbeat owns the downstream writer from here on, so the 200 is
		// committed through it — the same critical section every later frame
		// and the header flush take.
		s.hb = internalproxy.NewHeartbeatWriterWithFrame(s.ctx, s.w, geminiKeepAliveInterval(), geminiSSEKeepAliveFrame)
		s.hb.WriteHeader(http.StatusOK)
		s.headersSent = true
		// The heartbeat starts only once 200 is committed. A pre-header tick
		// would put bytes on the wire ahead of WriteHeader, and net/http would
		// answer 200 with an empty body while the caller still believed it could
		// send a JSON error — the shape the Gemini SDK cannot parse.
		//
		// shortcut: a 200 that commits and then fails mid-stream cannot become a
		// JSON error anyway, and the empty frame costs such a client nothing.
		// Upgrade only if a Gemini keep-alive ever has to carry a payload.
		s.hb.Flush()
	}
}

func (s *geminiStreamWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.WriteHeader(http.StatusOK)
	}
	if s.status != http.StatusOK {
		s.errBuf.Write(b)
		return len(b), nil
	}

	if !s.headersSent {
		s.WriteHeader(http.StatusOK)
	}

	s.lineBuf.Write(b)
	for {
		lineBytes, err := s.lineBuf.ReadBytes('\n')
		if err != nil {
			// Incomplete line: restore into lineBuf
			s.lineBuf.Write(lineBytes)
			break
		}
		s.processLine(lineBytes)
	}
	return len(b), nil
}

// closeHeartbeat stops the keep-alive ticker. Called on every exit from the
// streaming path, including the error returns that never committed headers.
func (s *geminiStreamWriter) closeHeartbeat() {
	if s.hb != nil {
		_ = s.hb.Close()
		s.hb = nil
	}
}

func (s *geminiStreamWriter) processLine(lineBytes []byte) {
	line := strings.TrimSpace(string(lineBytes))
	if !strings.HasPrefix(line, "data:") {
		return
	}
	payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
	// Drop the OpenAI sentinel: Gemini ends by closing.
	if payload == "" || payload == "[DONE]" {
		return
	}
	frame, ok := translator.ChatChunkToGemini([]byte(payload), s.model)
	if !ok {
		return
	}
	// One hb.Write for the whole frame: the heartbeat takes the same lock per
	// tick, so a keep-alive can never land between "data: ", the payload and the
	// blank line that terminates the SSE event. The lock is held for one write,
	// not three plus a flush, so a slow client cannot starve the ticker.
	out := make([]byte, 0, len(frame)+len("data: \n\n"))
	out = append(out, "data: "...)
	out = append(out, frame...)
	out = append(out, "\n\n"...)
	_, _ = s.hb.Write(out)
	s.hb.Flush()
}

func (s *geminiStreamWriter) finish() {
	if s.lineBuf.Len() > 0 {
		s.processLine(s.lineBuf.Bytes())
		s.lineBuf.Reset()
	}
}

// geminiCaptureWriter records what the Chat pipeline wrote so it can be
// translated. Headers are captured too: a missing response header is how the
// pipeline signals a failure it never wrote a body for.
type geminiCaptureWriter struct {
	header http.Header
	buf    bytes.Buffer
	status int
}

func (c *geminiCaptureWriter) Header() http.Header { return c.header }

func (c *geminiCaptureWriter) WriteHeader(status int) {
	if c.status == 0 {
		c.status = status
	}
}

func (c *geminiCaptureWriter) Write(p []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	return c.buf.Write(p)
}

// Flush satisfies http.Flusher so a streaming pipeline does not type-assert
// itself into a different path.
func (c *geminiCaptureWriter) Flush() {}

// detail returns the captured body as a string, trimmed to what an error
// message can usefully carry.
func (c *geminiCaptureWriter) detail() string {
	s := strings.TrimSpace(c.buf.String())
	if len(s) > 800 {
		s = s[:800]
	}
	return s
}

// writeGeminiError answers in the shape the Gemini SDK parses.
func writeGeminiError(w http.ResponseWriter, status int, code, message string) {
	handlerutil.WriteJSON(w, status, map[string]any{
		"error": map[string]any{
			"code":    status,
			"message": message,
			"status":  code,
		},
	})
}

// geminiStatusName maps an HTTP status onto Gemini's status vocabulary, which
// the SDK switches on.
func geminiStatusName(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "INVALID_ARGUMENT"
	case http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case http.StatusForbidden:
		return "PERMISSION_DENIED"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusTooManyRequests:
		return "RESOURCE_EXHAUSTED"
	case http.StatusServiceUnavailable:
		return "UNAVAILABLE"
	default:
		return "INTERNAL"
	}
}
