package media

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/handlerutil"
)

// Video Bridge — the modality bridge broker from OmniRoute
// (src/app/api/modality-bridge/video/extract/route.ts): one authenticated
// internal loopback path that extracts subtitles (?subtitles=1), audio
// (?mode=audio) or sampled frames (default / ?mode=frames) from an uploaded
// video so a text-only model can serve a video request. The bridge is
// best-effort: every failure is surfaced with its own status, never silently
// degraded.

const (
	// VideoBridgeExtractPath is the single authenticated broker path.
	VideoBridgeExtractPath = "/api/modality-bridge/video/extract"
	// VideoBridgeBrokerHeader carries the process-local broker token.
	VideoBridgeBrokerHeader = "X-9Router-Video-Bridge-Broker"

	videoBridgeMaxInputBytes       = 50 << 20 // 50 MiB
	videoBridgeMaxDurationSeconds  = 600
	videoBridgeTimeoutMinMs        = 1_000
	videoBridgeTimeoutMaxMs        = 120_000
	videoBridgeSubtitleDeadline    = 10 * time.Second
	videoBridgeQueueConcurrency    = 1
	videoBridgeQueueMaxPending     = 4
	videoBridgeQueueMaxQueuedBytes = 100 << 20 // 100 MiB
)

// frameOnlyQueryKeys are the parameters only the frame path accepts; audio
// mode refuses them.
var frameOnlyQueryKeys = []string{"frames", "samplingPolicy", "start", "end"}

// Broker token: a process-local secret minted once. Internal callers read it
// through BuildVideoBridgeBrokerHeaders; the broker stamps it into subtitle
// responses so a caller can prove the payload came from this process.
var (
	brokerTokenOnce sync.Once
	brokerToken     string
)

func currentBrokerToken() string {
	brokerTokenOnce.Do(func() {
		raw := make([]byte, 16)
		if _, err := rand.Read(raw); err != nil {
			// A broker without a token authenticates nothing; fail loudly
			// rather than serve an open extractor.
			panic("video bridge broker token generation failed: " + err.Error())
		}
		brokerToken = hex.EncodeToString(raw)
	})
	return brokerToken
}

// BuildVideoBridgeBrokerHeaders returns the headers that authenticate a
// request into the broker.
func BuildVideoBridgeBrokerHeaders() map[string]string {
	return map[string]string{VideoBridgeBrokerHeader: currentBrokerToken()}
}

// CurrentVideoBridgeBrokerFingerprint returns the token stamped into subtitle
// probe responses.
func CurrentVideoBridgeBrokerFingerprint() string {
	return currentBrokerToken()
}

// verifyVideoBridgeBrokerRequest admits only a loopback peer carrying the
// process-local token — the same two checks the reference makes
// (peer-locality header + timing-safe token compare).
func verifyVideoBridgeBrokerRequest(r *http.Request) bool {
	addr, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || !addr.Addr().Unmap().IsLoopback() {
		return false
	}
	provided := strings.TrimSpace(r.Header.Get(VideoBridgeBrokerHeader))
	expected := currentBrokerToken()
	if len(provided) != len(expected) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1
}

// videoBridgeBrokerTimeout is the wall clock the broker grants one extraction.
// VIDEO_BRIDGE_TIMEOUT_MS overrides it for tests; the value is clamped to the
// reference's [1s, 120s] window.
func videoBridgeBrokerTimeout() time.Duration {
	ms := int64(videoBridgeTimeoutMaxMs)
	if raw := strings.TrimSpace(os.Getenv("VIDEO_BRIDGE_TIMEOUT_MS")); raw != "" {
		if parsed, err := strconv.ParseInt(raw, 10, 64); err == nil {
			ms = parsed
		}
	}
	if ms < videoBridgeTimeoutMinMs {
		ms = videoBridgeTimeoutMinMs
	}
	if ms > videoBridgeTimeoutMaxMs {
		ms = videoBridgeTimeoutMaxMs
	}
	return time.Duration(ms) * time.Millisecond
}

// Typed extraction failures the handler maps onto the reference's failure
// taxonomy.
var (
	errVideoDurationExceeded   = errors.New("video bridge input exceeds the duration limit")
	errVideoRuntimeUnavailable = errors.New("video extraction runtime is unavailable")
)

func makeVideoRuntimeUnavailableError(executable string) error {
	return fmt.Errorf("%w: %s", errVideoRuntimeUnavailable, executable)
}

// Result shapes (JSON tags mirror the reference wire contract).
type videoFrameResult struct {
	DataURI          string  `json:"dataUri"`
	TimestampSeconds float64 `json:"timestampSeconds"`
}

type videoFocusWindow struct {
	StartSeconds float64 `json:"startSeconds"`
	EndSeconds   float64 `json:"endSeconds"`
}

type videoSamplingMeta struct {
	CandidateCount  int               `json:"candidateCount"`
	FocusWindow     *videoFocusWindow `json:"focusWindow,omitempty"`
	PolicyEffective string            `json:"policyEffective"`
	PolicyRequested string            `json:"policyRequested"`
}

type videoFramesResult struct {
	DurationSeconds float64            `json:"durationSeconds"`
	Frames          []videoFrameResult `json:"frames"`
	Sampling        videoSamplingMeta  `json:"sampling"`
}

type videoFocusBounds struct {
	StartSeconds float64
	EndSeconds   float64
}

type videoAudioResult struct {
	Channels     int    `json:"channels"`
	DataURI      string `json:"dataUri"`
	SampleRateHz int    `json:"sampleRateHz"`
}

type videoAudioEnvelope struct {
	Audio           videoAudioResult `json:"audio"`
	DurationSeconds float64          `json:"durationSeconds"`
}

type videoSubtitleStream struct {
	CodecName   string `json:"codecName"`
	StreamIndex int    `json:"streamIndex"`
	WebVTT      string `json:"webvtt"`
}

type videoSubtitleResult struct {
	DurationSeconds float64               `json:"durationSeconds"`
	FormatName      string                `json:"formatName"`
	Streams         []videoSubtitleStream `json:"streams"`
}

// subtitleProbeResponse stamps the broker fingerprint onto the probe result.
type subtitleProbeResponse struct {
	videoSubtitleResult
	Fingerprint string `json:"fingerprint"`
}

// VideoBridgeHandler serves the broker path. The extractors are fields so
// tests can substitute fakes; zero funcs fall back to the ffmpeg runtime.
type VideoBridgeHandler struct {
	queue *videoExtractionQueue

	extractFrames    func(ctx context.Context, input []byte, frameCount int, policy string, focus *videoFocusBounds) (*videoFramesResult, error)
	extractAudio     func(ctx context.Context, input []byte) (*videoAudioEnvelope, error)
	extractSubtitles func(ctx context.Context, input []byte) (*videoSubtitleResult, error)
}

// NewVideoBridgeHandler builds the broker with the default ffmpeg-backed
// extractors and the bounded extraction queue.
func NewVideoBridgeHandler() *VideoBridgeHandler {
	return &VideoBridgeHandler{
		queue: newVideoExtractionQueue(
			videoBridgeQueueConcurrency,
			videoBridgeQueueMaxPending,
			videoBridgeQueueMaxQueuedBytes,
		),
		extractFrames:    videoBridgeExtractFrames,
		extractAudio:     videoBridgeExtractAudio,
		extractSubtitles: videoBridgeExtractSubtitles,
	}
}

func writeBridgeInvalid(w http.ResponseWriter, status int, message string) {
	// The reference answers every refusal as an invalid_request-typed error
	// with the status it earned (400/403/404/413/...).
	handlerutil.WriteJSONErrorType(w, status, "invalid_request", "invalid_request", message)
}

// HandleVideoExtract serves POST /api/modality-bridge/video/extract.
func (h *VideoBridgeHandler) HandleVideoExtract(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != VideoBridgeExtractPath {
		writeBridgeInvalid(w, http.StatusNotFound, "Invalid Video Bridge broker request")
		return
	}
	if !verifyVideoBridgeBrokerRequest(r) {
		writeBridgeInvalid(w, http.StatusForbidden, "This endpoint requires an authenticated internal loopback request")
		return
	}
	if ct := r.Header.Get("Content-Type"); !strings.EqualFold(ct, "application/octet-stream") {
		writeBridgeInvalid(w, http.StatusBadRequest, "Video Bridge broker requires application/octet-stream")
		return
	}

	q := r.URL.Query()
	if q.Get("subtitles") == "1" {
		h.handleSubtitleProbe(w, r, q)
		return
	}

	mode := "frames"
	if q.Has("mode") {
		mode = q.Get("mode")
		if mode != "frames" && mode != "audio" {
			writeBridgeInvalid(w, http.StatusBadRequest, "Video Bridge broker mode must be frames or audio")
			return
		}
	}
	if mode == "audio" {
		for _, key := range frameOnlyQueryKeys {
			if q.Has(key) {
				writeBridgeInvalid(w, http.StatusBadRequest, "Video Bridge audio mode does not accept frame parameters")
				return
			}
		}
		h.runOperation(w, r, videoBridgeBrokerTimeout(), h.audioOperation)
		return
	}

	frameCount, ok := parseFrameCount(q)
	if !ok {
		writeBridgeInvalid(w, http.StatusBadRequest, "Video Bridge frame count must be between 1 and 16")
		return
	}
	policy := parseSamplingPolicy(q)
	focus, focusOK := parseFocusWindow(q)
	if !focusOK {
		writeBridgeInvalid(w, http.StatusBadRequest, "Video Bridge focus window bounds are invalid")
		return
	}
	h.runOperation(w, r, videoBridgeBrokerTimeout(), func(ctx context.Context, input []byte) (any, error) {
		return h.extractFrames(ctx, input, frameCount, policy, focus)
	})
}

func (h *VideoBridgeHandler) handleSubtitleProbe(w http.ResponseWriter, r *http.Request, q map[string][]string) {
	for key := range q {
		if key != "subtitles" {
			writeBridgeInvalid(w, http.StatusBadRequest, "Video Bridge subtitle probe accepts no other parameters")
			return
		}
	}
	h.runOperation(w, r, videoBridgeSubtitleDeadline, func(ctx context.Context, input []byte) (any, error) {
		result, err := h.extractSubtitles(ctx, input)
		if err != nil {
			return nil, err
		}
		return subtitleProbeResponse{videoSubtitleResult: *result, Fingerprint: CurrentVideoBridgeBrokerFingerprint()}, nil
	})
}

func (h *VideoBridgeHandler) audioOperation(ctx context.Context, input []byte) (any, error) {
	return h.extractAudio(ctx, input)
}

// runOperation is the shared body-validation → queue → error-mapping path all
// three operations ride: declared-length pre-check, bounded read,
// actual-size check, then one bounded slot on the extraction queue.
func (h *VideoBridgeHandler) runOperation(w http.ResponseWriter, r *http.Request, timeout time.Duration, op func(ctx context.Context, input []byte) (any, error)) {
	input, status, message := readValidatedVideoBrokerBody(r)
	if status != 0 {
		writeBridgeInvalid(w, status, message)
		return
	}

	// One merged context carries both the client abort and the broker wall
	// clock; the watcher goroutine exits when either side closes.
	deadlineCtx, deadlineCancel := context.WithTimeout(context.Background(), timeout)
	defer deadlineCancel()
	abortDone := make(chan struct{})
	defer close(abortDone)
	go func() {
		select {
		case <-r.Context().Done():
			deadlineCancel()
		case <-deadlineCtx.Done():
		case <-abortDone:
		}
	}()

	var result any
	err := h.queue.Run(deadlineCtx, int64(len(input)), func(ctx context.Context) error {
		var runErr error
		result, runErr = op(ctx, input)
		return runErr
	})
	switch {
	case r.Context().Err() != nil:
		writeBridgeInvalid(w, 499, "Video extraction was aborted")
	case errors.Is(deadlineCtx.Err(), context.DeadlineExceeded):
		writeBridgeInvalid(w, http.StatusGatewayTimeout, "Video extraction deadline exceeded")
	case errors.Is(err, errVideoQueueCapacity):
		w.Header().Set("Retry-After", "1")
		writeBridgeInvalid(w, http.StatusServiceUnavailable, "Video extraction capacity is temporarily unavailable")
	case errors.Is(err, errVideoRuntimeUnavailable), errors.Is(err, exec.ErrNotFound):
		writeBridgeInvalid(w, http.StatusServiceUnavailable, "Video extraction runtime is unavailable")
	case errors.Is(err, errVideoDurationExceeded):
		writeBridgeInvalid(w, http.StatusBadRequest, "Video Bridge input exceeds the duration limit")
	case err != nil:
		writeBridgeInvalid(w, http.StatusUnprocessableEntity, "Video extraction failed")
	default:
		w.Header().Set("Cache-Control", "no-store")
		handlerutil.WriteJSON(w, http.StatusOK, result)
	}
}

// readValidatedVideoBrokerBody enforces the input byte budget the same way the
// reference does: declared header first (413 before the body is read), bounded
// read, then actual-size and declared-vs-actual checks. status 0 means the
// body is valid.
func readValidatedVideoBrokerBody(r *http.Request) (input []byte, status int, message string) {
	tooLarge := func() ([]byte, int, string) {
		return nil, http.StatusRequestEntityTooLarge, "Video Bridge input exceeds the byte limit"
	}
	if raw := r.Header.Get("Content-Length"); raw != "" {
		declared, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || declared < 1 || declared > videoBridgeMaxInputBytes {
			return tooLarge()
		}
	}
	limited := io.LimitReader(r.Body, videoBridgeMaxInputBytes+1)
	input, err := io.ReadAll(limited)
	if err != nil {
		return nil, http.StatusBadRequest, "Video Bridge input could not be read"
	}
	if len(input) > videoBridgeMaxInputBytes {
		return tooLarge()
	}
	if len(input) < 1 || len(input) > videoBridgeMaxInputBytes {
		return tooLarge()
	}
	if raw := r.Header.Get("Content-Length"); raw != "" {
		declared, _ := strconv.ParseInt(raw, 10, 64)
		if declared != int64(len(input)) {
			return tooLarge()
		}
	}
	return input, 0, ""
}

var frameCountRE = regexp.MustCompile(`^\d{1,2}$`)

// parseFrameCount validates the whole frames-mode query: any key outside the
// allowlist, a frames value outside 1..16 (one or two digits only), or a bad
// sampling policy makes the whole parse fail, exactly like the reference's
// null return.
func parseFrameCount(q map[string][]string) (int, bool) {
	allowed := map[string]bool{"mode": true, "frames": true, "samplingPolicy": true, "start": true, "end": true}
	for key := range q {
		if !allowed[key] {
			return 0, false
		}
	}
	var raw string
	if values := q["frames"]; len(values) > 0 {
		raw = values[0]
	}
	if raw == "" || !frameCountRE.MatchString(raw) {
		return 0, false
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 || value > 16 {
		return 0, false
	}
	if s := q["samplingPolicy"]; len(s) > 0 {
		switch s[0] {
		case "uniform", "scene_aware", "segment_aware":
		default:
			return 0, false
		}
	}
	return value, true
}

func parseSamplingPolicy(q map[string][]string) string {
	if s := q["samplingPolicy"]; len(s) > 0 && (s[0] == "scene_aware" || s[0] == "segment_aware") {
		return s[0]
	}
	return "uniform"
}

// parseFocusWindow parses start/end seconds: present-but-invalid bounds fail
// (ok=false); an empty value reads as unset.
func parseFocusWindow(q map[string][]string) (*videoFocusBounds, bool) {
	startRaw, hasStart := q["start"]
	endRaw, hasEnd := q["end"]
	if !hasStart && !hasEnd {
		return nil, true
	}
	parse := func(values []string) (float64, bool) {
		if len(values) == 0 || values[0] == "" {
			return 0, true // unset
		}
		value, err := strconv.ParseFloat(values[0], 64)
		if err != nil || value < 0 {
			return 0, false
		}
		return value, true
	}
	bounds := &videoFocusBounds{}
	if hasStart {
		v, ok := parse(startRaw)
		if !ok {
			return nil, false
		}
		bounds.StartSeconds = v
	}
	if hasEnd {
		v, ok := parse(endRaw)
		if !ok {
			return nil, false
		}
		bounds.EndSeconds = v
	}
	return bounds, true
}
