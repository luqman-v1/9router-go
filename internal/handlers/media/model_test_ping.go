package media

import (
	"bytes"
	"context"
	"encoding/binary"
	json "encoding/json/v2"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/providers"
)

// The dashboard's per-model Test button pings a model through the same endpoint
// its kind serves, because a kind's contract IS that endpoint: a System One
// model answers structured questions on /v1/systemone and rejects a Chat
// Completions probe with its own 500, while the Run button beside it posts to
// that endpoint and succeeds. Upstream src/app/api/models/test/ping.js
// dispatches on `kind` (commit 20014b31, "probe System One models through
// /v1/systemone"); this file is that dispatch.
//
// Every probe runs back through the handler that owns the kind, so the verdict
// is read from the response a real client of that endpoint would see rather
// than from a private copy of the forwarding logic.

// testModelTimeout bounds one probe. A provider that never answers (no chat
// lane, a STT model handed an upload it cannot read) must not hold the button.
const testModelTimeout = 45 * time.Second

const (
	// probeMaxTokens is generous on purpose: a reasoning model spends a small
	// budget on chain-of-thought and a starved probe reports "no choices" for a
	// model that is working (upstream issue #3010).
	probeMaxTokens   = 1024
	probeTextLimit   = 240
	probeBodyReadCap = 8 << 20
)

type testModelRequest struct {
	Model string `json:"model"`
	Kind  string `json:"kind"`
}

// HandleTestModel handles POST /api/models/test — the dashboard's per-model
// Test button. Body: {"model":"<provider>/<model>","kind":"<service kind>"},
// where an absent kind or the explicit "llm" kind means a plain LLM chat probe:
// upstream's Add Custom Model dialog sends "llm" for its default Chat / LLM
// type (decolua/9router 850eb573), and the upstream route defaults an omitted
// kind to "llm" (e414975d). Both spellings must reach the same chat lane.
func (h *MediaHandler) HandleTestModel(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSON(w, http.StatusBadRequest, testModelResult{Error: "failed to read body"})
		return
	}
	defer func() { _ = r.Body.Close() }()

	var req testModelRequest
	if err := json.Unmarshal(body, &req); err != nil || req.Model == "" {
		handlerutil.WriteJSON(w, http.StatusBadRequest, testModelResult{Error: "Model required"})
		return
	}
	if !isProbeKind(req.Kind) {
		handlerutil.WriteJSON(w, http.StatusBadRequest, testModelResult{Error: "unsupported model kind: " + req.Kind})
		return
	}

	handlerutil.WriteJSON(w, http.StatusOK, h.probeModel(r, req.Model, req.Kind))
}

// ProbeModelForHealth runs one probe for the model-health scheduler.
//
// It is the same probe the dashboard's Test button runs, reached through a
// method rather than the HTTP handler so the scheduler does not have to build
// a request and parse a response to ask one question. The verdict is
// identical, which is the point: a model the scheduler judges dead is a model
// the operator would also see fail.
//
// The kind is always the LLM default. The scheduler watches chat models —
// image, audio and video rows are filtered out before they become candidates
// — so there is no kind to dispatch on here.
func (h *MediaHandler) ProbeModelForHealth(ctx context.Context, model string) testModelResult {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "/api/models/test", nil)
	if err != nil {
		return testModelResult{Error: err.Error()}
	}
	return h.probeModel(req, model, "")
}

// probeModel runs one probe and turns whatever the kind's handler answered into
// a verdict. A 200 is not a pass: a passthrough endpoint copies the upstream
// status through, so a provider that answers 200 with an empty or error-shaped
// body has to be read out of the payload, not the status line.
func (h *MediaHandler) probeModel(r *http.Request, model, kind string) testModelResult {
	start := time.Now()
	payload := probeFor(kind, model)
	ctx, cancel := context.WithTimeout(r.Context(), testModelTimeout)
	defer cancel()
	ctx = handlerutil.WithProbeContext(ctx)

	probe, err := http.NewRequestWithContext(ctx, http.MethodPost, probePath(kind), payload.body)
	if err != nil {
		return testModelResult{Error: err.Error()}
	}
	if payload.contentType != "" {
		probe.Header.Set("Content-Type", payload.contentType)
	}

	rec := httptest.NewRecorder()
	h.dispatchProbe(rec, probe, kind)

	result := readProbeResult(rec, kind)
	result.LatencyMs = time.Since(start).Milliseconds()
	return result
}

// dispatchProbe hands the probe to the handler that owns the kind.
func (h *MediaHandler) dispatchProbe(rec *httptest.ResponseRecorder, probe *http.Request, kind string) {
	switch kind {
	case "embedding":
		h.HandleEmbeddings(rec, probe)
	case "image":
		h.HandleImages(rec, probe)
	case "tts":
		h.HandleAudioSpeech(rec, probe)
	case "stt":
		h.HandleAudioTranscriptions(rec, probe)
	case "video":
		h.HandleVideoGenerations(rec, probe)
	case "systemone":
		h.HandleSystemone(rec, probe)
	default:
		h.ChatH.HandleChatCompletions(rec, probe)
	}
}

// isProbeKind reports whether the dashboard asked for something this handler
// knows how to probe. "" is this port's LLM sentinel; "llm" is the explicit
// spelling upstream's dashboard sends. Both are always probeable and fall
// through to the chat lane in probeFor/dispatchProbe/verdictForKind, matching
// upstream pingModelByKind, which probes an unrecognized kind as chat.
func isProbeKind(kind string) bool {
	switch kind {
	case "", "llm", "embedding", "image", "tts", "stt", "video", "systemone":
		return true
	}
	return false
}

// probePath names the endpoint a probe is dispatched through, so a failure
// reads as "the wrong lane" instead of an anonymous probe.
func probePath(kind string) string {
	switch kind {
	case "embedding":
		return "/embeddings"
	case "image":
		return "/images/generations"
	case "tts":
		return "/audio/speech"
	case "stt":
		return "/audio/transcriptions"
	case "video":
		return "/videos/generations"
	case "systemone":
		return "/systemone"
	}
	return "/chat/completions"
}

// probePayload is a probe body plus the content type it must be sent with.
// Multipart probes carry their own type, which is why it is not a constant.
type probePayload struct {
	body        io.Reader
	contentType string
}

// probeFor builds the request the named kind would receive from a real client.
// The payloads ask something the provider can actually answer: a probe that
// asks for nothing answers a working credential with a false failure.
func probeFor(kind, model string) probePayload {
	switch kind {
	case "embedding":
		return jsonProbe(map[string]any{"model": model, "input": "test"})
	case "image", "video":
		return jsonProbe(map[string]any{"model": model, "prompt": "test"})
	case "tts":
		return jsonProbe(map[string]any{
			"model": model,
			"input": "Hello, this is a probe.",
			"voice": "alloy",
		})
	case "stt":
		buf := &bytes.Buffer{}
		mw := multipart.NewWriter(buf)
		_ = mw.WriteField("model", model)
		if file, err := mw.CreateFormFile("file", "probe.wav"); err == nil {
			_, _ = file.Write(silentWAV())
		}
		_ = mw.Close()
		return probePayload{body: buf, contentType: mw.FormDataContentType()}
	case "systemone":
		provider := ""
		modelID := model
		if idx := strings.Index(model, "/"); idx >= 0 {
			provider = model[:idx]
			modelID = model[idx+1:]
		}
		if providers.GetProviderModelPayloadShape(provider, modelID) == "fields" {
			return jsonProbe(map[string]any{
				"model": model,
				"state": "Customer: I was charged twice for my order this morning.",
				"fields": map[string]any{
					"probe": map[string]any{
						"type":         "text",
						"instructions": "Extract the billing issue reported by the customer.",
					},
				},
			})
		}
		return jsonProbe(map[string]any{
			"model": model,
			"state": "Customer: I was charged twice for my order this morning.",
			"questions": map[string]any{
				"probe": map[string]any{
					"type":         "noul",
					"instructions": "Is the customer reporting a billing problem?",
				},
			},
		})
	}
	return jsonProbe(map[string]any{
		"model":      model,
		"messages":   []map[string]string{{"role": "user", "content": "hi"}},
		"max_tokens": probeMaxTokens,
		"stream":     false,
	})
}

func jsonProbe(payload map[string]any) probePayload {
	encoded, err := json.Marshal(payload)
	if err != nil {
		encoded = []byte("{}")
	}
	return probePayload{body: bytes.NewReader(encoded), contentType: "application/json"}
}

// silentWAV builds a 250 ms silent 16 kHz mono WAV. A provider rejects an
// empty or wrong-format upload, and that rejection would report the credential
// as broken when the model itself is fine.
func silentWAV() []byte {
	const (
		sampleRate    = 16000
		channels      = 1
		bitsPerSample = 16
		durationMs    = 250
	)
	sampleCount := max(1, sampleRate*durationMs/1000)
	dataSize := sampleCount * channels * bitsPerSample / 8

	buf := make([]byte, 44+dataSize)
	copy(buf[0:], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:], uint32(36+dataSize))
	copy(buf[8:], "WAVE")
	copy(buf[12:], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:], 16) // PCM header size
	binary.LittleEndian.PutUint16(buf[20:], 1)  // PCM
	binary.LittleEndian.PutUint16(buf[22:], channels)
	binary.LittleEndian.PutUint32(buf[24:], sampleRate)
	binary.LittleEndian.PutUint32(buf[28:], sampleRate*channels*bitsPerSample/8)
	binary.LittleEndian.PutUint16(buf[32:], channels*bitsPerSample/8)
	binary.LittleEndian.PutUint16(buf[34:], bitsPerSample)
	copy(buf[36:], "data")
	binary.LittleEndian.PutUint32(buf[40:], uint32(dataSize))
	return buf
}

// testModelResult is the dashboard verdict. It mirrors upstream's
// {ok, latencyMs, error, status, note} so the SPA can render the server's own
// measurement instead of its browser clock.
type testModelResult struct {
	OK        bool   `json:"ok"`
	LatencyMs int64  `json:"latencyMs"`
	Status    int    `json:"status,omitempty"`
	Note      string `json:"note,omitempty"`
	Error     string `json:"error,omitempty"`
	Blocked   bool   `json:"blocked,omitempty"`
	ResetAt   string `json:"resetAt,omitempty"`
}

// readProbeResult decides pass or fail from the probe response.
func readProbeResult(rec *httptest.ResponseRecorder, kind string) testModelResult {
	status := rec.Code
	body, _ := io.ReadAll(io.LimitReader(rec.Body, probeBodyReadCap))
	parsed := parseProbeBody(body)

	// Check for inconclusive mid-stream timeout / abort (e.g. status 499/504 with valid first token stream data)
	if (status == 499 || status == 504) && hasReceivedFirstToken(body) {
		return testModelResult{OK: true, Status: status, Note: "inconclusive (first token received)"}
	}
	if (status == 499 || status == 504) && len(bytes.TrimSpace(body)) == 0 {
		return testModelResult{Status: status, Error: ""}
	}

	if status != http.StatusOK {
		errText := probeErrorText(body, parsed)
		res := testModelResult{
			Status: status,
			Error:  "HTTP " + strconv.Itoa(status) + probeDetail(errText),
		}
		if resetAt, blocked := cooldownVerdict(errText); blocked {
			res.Blocked = true
			res.ResetAt = resetAt
		}
		return res
	}

	return verdictForKind(kind, parsed, status)
}

func hasReceivedFirstToken(body []byte) bool {
	lines := bytes.Split(body, []byte("\n"))
	for _, line := range lines {
		line = bytes.TrimSpace(line)
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		payload := bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))
		if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) {
			continue
		}
		var chunk struct {
			Choices []any `json:"choices"`
		}
		if json.Unmarshal(payload, &chunk) == nil && len(chunk.Choices) > 0 {
			return true
		}
	}
	return false
}
