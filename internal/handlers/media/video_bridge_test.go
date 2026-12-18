package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	json "encoding/json/v2"
)

// The Video Bridge broker is the internal endpoint that extracts subtitles,
// audio, or sampled frames from uploaded video so a text-only model can serve
// a video request. Contract (issue #2711, OmniRoute
// src/app/api/modality-bridge/video/extract/route.ts): one authenticated
// loopback path, three mutually exclusive modes, hard limits (50 MiB input,
// 600 s duration, queue concurrency 1 / maxPending 4 / maxQueuedBytes
// 100 MiB, bounded wall clock), oversize input refused before any extraction,
// and best-effort failure (the caller sees the failure, never a silent
// degradation).

func bridgeAuthedRequest(t *testing.T, target string, body []byte) *http.Request {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(body))
	r.RemoteAddr = "127.0.0.1:41234"
	for k, v := range BuildVideoBridgeBrokerHeaders() {
		r.Header.Set(k, v)
	}
	r.Header.Set("Content-Type", "application/octet-stream")
	return r
}

func newTestVideoBridge(t *testing.T, hooks *videoBridgeTestHooks) *VideoBridgeHandler {
	t.Helper()
	h := NewVideoBridgeHandler()
	if hooks != nil {
		hooks.apply(t, h)
	}
	return h
}

// videoBridgeTestHooks swaps the extractors for fakes; nil funcs keep the
// default (which needs ffmpeg and is covered separately).
type videoBridgeTestHooks struct {
	frames    func(ctx context.Context, input []byte, frameCount int, policy string, focus *videoFocusBounds) (*videoFramesResult, error)
	audio     func(ctx context.Context, input []byte) (*videoAudioEnvelope, error)
	subtitles func(ctx context.Context, input []byte) (*videoSubtitleResult, error)

	framesCalled    atomic.Int32
	audioCalled     atomic.Int32
	subtitlesCalled atomic.Int32
}

func (hk *videoBridgeTestHooks) apply(t *testing.T, h *VideoBridgeHandler) {
	t.Helper()
	if hk.frames != nil {
		wrapped := hk.frames
		hk.frames = func(ctx context.Context, in []byte, n int, p string, f *videoFocusBounds) (*videoFramesResult, error) {
			hk.framesCalled.Add(1)
			return wrapped(ctx, in, n, p, f)
		}
		h.extractFrames = hk.frames
	}
	if hk.audio != nil {
		wrapped := hk.audio
		hk.audio = func(ctx context.Context, in []byte) (*videoAudioEnvelope, error) {
			hk.audioCalled.Add(1)
			return wrapped(ctx, in)
		}
		h.extractAudio = hk.audio
	}
	if hk.subtitles != nil {
		wrapped := hk.subtitles
		hk.subtitles = func(ctx context.Context, in []byte) (*videoSubtitleResult, error) {
			hk.subtitlesCalled.Add(1)
			return wrapped(ctx, in)
		}
		h.extractSubtitles = hk.subtitles
	}
}

func fakeFramesResult() *videoFramesResult {
	return &videoFramesResult{
		DurationSeconds: 12.5,
		Frames: []videoFrameResult{
			{DataURI: "data:image/jpeg;base64,AAAA", TimestampSeconds: 1.25},
		},
		Sampling: videoSamplingMeta{
			CandidateCount:  0,
			PolicyEffective: "uniform",
			PolicyRequested: "uniform",
		},
	}
}

func TestVideoBridgeAuthenticatesInternalLoopbackOnly(t *testing.T) {
	h := newTestVideoBridge(t, &videoBridgeTestHooks{
		frames: func(context.Context, []byte, int, string, *videoFocusBounds) (*videoFramesResult, error) {
			return fakeFramesResult(), nil
		},
	})

	// No broker header at all.
	r := bridgeAuthedRequest(t, VideoBridgeExtractPath+"?frames=3", []byte("video"))
	r.Header.Del(VideoBridgeBrokerHeader)
	w := httptest.NewRecorder()
	h.HandleVideoExtract(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("no token: got %d, want 403", w.Code)
	}

	// A wrong token.
	r = bridgeAuthedRequest(t, VideoBridgeExtractPath+"?frames=3", []byte("video"))
	r.Header.Set(VideoBridgeBrokerHeader, "0123456789abcdef0123456789abcdef")
	w = httptest.NewRecorder()
	h.HandleVideoExtract(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("wrong token: got %d, want 403", w.Code)
	}

	// Right token, but the peer is not loopback.
	r = bridgeAuthedRequest(t, VideoBridgeExtractPath+"?frames=3", []byte("video"))
	r.RemoteAddr = "203.0.113.7:51000"
	w = httptest.NewRecorder()
	h.HandleVideoExtract(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("non-loopback peer: got %d, want 403", w.Code)
	}

	// A GET never extracts.
	r = bridgeAuthedRequest(t, VideoBridgeExtractPath+"?frames=3", []byte("video"))
	r.Method = http.MethodGet
	w = httptest.NewRecorder()
	h.HandleVideoExtract(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("GET: got %d, want 404", w.Code)
	}

	// Authenticated loopback POST passes.
	r = bridgeAuthedRequest(t, VideoBridgeExtractPath+"?frames=3", []byte("video"))
	w = httptest.NewRecorder()
	h.HandleVideoExtract(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("authenticated POST: got %d body %s, want 200", w.Code, w.Body.String())
	}
}

func TestVideoBridgeRequiresOctetStream(t *testing.T) {
	h := newTestVideoBridge(t, &videoBridgeTestHooks{
		frames: func(context.Context, []byte, int, string, *videoFocusBounds) (*videoFramesResult, error) {
			return fakeFramesResult(), nil
		},
	})
	r := bridgeAuthedRequest(t, VideoBridgeExtractPath+"?frames=3", []byte("video"))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.HandleVideoExtract(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", w.Code)
	}
	if !strings.Contains(w.Body.String(), "application/octet-stream") {
		t.Fatalf("body %s does not name the required content type", w.Body.String())
	}
}

func TestVideoBridgeModeAndParamMatrix(t *testing.T) {
	var callsMu sync.Mutex
	var frameCalls []struct {
		frameCount int
		policy     string
		focus      *videoFocusBounds
	}
	hooks := &videoBridgeTestHooks{
		frames: func(_ context.Context, _ []byte, frameCount int, policy string, focus *videoFocusBounds) (*videoFramesResult, error) {
			callsMu.Lock()
			frameCalls = append(frameCalls, struct {
				frameCount int
				policy     string
				focus      *videoFocusBounds
			}{frameCount, policy, focus})
			callsMu.Unlock()
			return fakeFramesResult(), nil
		},
		audio: func(context.Context, []byte) (*videoAudioEnvelope, error) {
			return &videoAudioEnvelope{
				Audio:           videoAudioResult{Channels: 1, DataURI: "data:audio/wav;base64,AA", SampleRateHz: 16000},
				DurationSeconds: 3,
			}, nil
		},
		subtitles: func(context.Context, []byte) (*videoSubtitleResult, error) {
			return &videoSubtitleResult{DurationSeconds: 3, FormatName: "matroska,webm"}, nil
		},
	}
	h := newTestVideoBridge(t, hooks)

	cases := []struct {
		name   string
		target string
		want   int
	}{
		{"subtitle probe rejects other params", "?subtitles=1&mode=frames", 400},
		{"bogus mode", "?mode=bogus", 400},
		{"audio mode rejects frame params", "?mode=audio&frames=3", 400},
		{"audio mode rejects sampling policy", "?mode=audio&samplingPolicy=uniform", 400},
		{"audio mode rejects focus window", "?mode=audio&start=1", 400},
		{"frame count zero", "?frames=0", 400},
		{"frame count over 16", "?frames=17", 400},
		{"frame count not digits", "?frames=abc", 400},
		{"frame count three digits", "?frames=007", 400},
		{"missing frames param", "", 400},
		{"bogus sampling policy", "?frames=3&samplingPolicy=bogus", 400},
		{"unknown query key", "?frames=3&bogus=1", 400},
		{"non-numeric start", "?frames=3&start=abc", 400},
		{"negative start", "?frames=3&start=-1", 400},
		{"start above end is validated by the runtime, not the parser", "?frames=3&start=8&end=2", 200},
		{"explicit frames mode", "?mode=frames&frames=2", 200},
		{"audio mode", "?mode=audio", 200},
		{"subtitle probe", "?subtitles=1", 200},
		{"scene-aware frames with focus window", "?frames=3&samplingPolicy=scene_aware&start=2&end=8", 200},
		{"segment-aware frames", "?frames=3&samplingPolicy=segment_aware", 200},
		{"empty start treated as unset", "?frames=3&start=&end=", 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			h.HandleVideoExtract(w, bridgeAuthedRequest(t, VideoBridgeExtractPath+tc.target, []byte("video")))
			if w.Code != tc.want {
				t.Fatalf("got %d body %s, want %d", w.Code, w.Body.String(), tc.want)
			}
		})
	}

	// The scene-aware request reaches the extractor with its parsed params.
	callsMu.Lock()
	var sceneAware, segmentAware, emptyWindow bool
	for _, call := range frameCalls {
		if call.policy == "scene_aware" {
			sceneAware = true
			if call.frameCount != 3 {
				t.Errorf("scene_aware frameCount = %d, want 3", call.frameCount)
			}
			if call.focus == nil || call.focus.StartSeconds != 2 || call.focus.EndSeconds != 8 {
				t.Errorf("scene_aware focus = %+v, want [2, 8]", call.focus)
			}
		}
		if call.policy == "segment_aware" {
			segmentAware = true
		}
		if call.policy == "uniform" && call.focus != nil && call.focus.StartSeconds == 0 && call.focus.EndSeconds == 0 {
			emptyWindow = true
		}
	}
	if !sceneAware || !segmentAware || !emptyWindow {
		t.Fatalf("recorded calls missing scene_aware/segment_aware/uniform-with-empty-window: %+v", frameCalls)
	}
	callsMu.Unlock()

	// The subtitle probe response carries the broker fingerprint so a caller
	// can prove the payload came from this process.
	w := httptest.NewRecorder()
	h.HandleVideoExtract(w, bridgeAuthedRequest(t, VideoBridgeExtractPath+"?subtitles=1", []byte("video")))
	var probe struct {
		Fingerprint string `json:"fingerprint"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &probe); err != nil {
		t.Fatalf("subtitle probe body %s: %v", w.Body.String(), err)
	}
	if probe.Fingerprint == "" || probe.Fingerprint != CurrentVideoBridgeBrokerFingerprint() {
		t.Fatalf("fingerprint %q does not match the process broker token", probe.Fingerprint)
	}

	// The audio response nests under "audio" with the duration beside it.
	w = httptest.NewRecorder()
	h.HandleVideoExtract(w, bridgeAuthedRequest(t, VideoBridgeExtractPath+"?mode=audio", []byte("video")))
	var audio struct {
		Audio           videoAudioResult `json:"audio"`
		DurationSeconds float64          `json:"durationSeconds"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &audio); err != nil {
		t.Fatalf("audio body %s: %v", w.Body.String(), err)
	}
	if audio.Audio.Channels != 1 || audio.Audio.SampleRateHz != 16000 || audio.DurationSeconds != 3 {
		t.Fatalf("audio response = %+v", audio)
	}

	// Every success response is no-store: an extraction is per-input work.
	w = httptest.NewRecorder()
	h.HandleVideoExtract(w, bridgeAuthedRequest(t, VideoBridgeExtractPath+"?frames=3", []byte("video")))
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
	var frames videoFramesResult
	if err := json.Unmarshal(w.Body.Bytes(), &frames); err != nil {
		t.Fatalf("frames body %s: %v", w.Body.String(), err)
	}
	if frames.Sampling.PolicyEffective != "uniform" || len(frames.Frames) != 1 {
		t.Fatalf("frames response = %+v", frames)
	}
}

func TestVideoBridgeOversizeInputNeverCallsExtractor(t *testing.T) {
	hooks := &videoBridgeTestHooks{
		frames: func(context.Context, []byte, int, string, *videoFocusBounds) (*videoFramesResult, error) {
			t.Error("extractor ran for an oversize request")
			return nil, errors.New("must not run")
		},
	}
	h := newTestVideoBridge(t, hooks)

	// Declared Content-Length over the cap is refused before the body is read.
	r := bridgeAuthedRequest(t, VideoBridgeExtractPath+"?frames=3", []byte("video"))
	r.Header.Set("Content-Length", strconv.FormatInt(videoBridgeMaxInputBytes+1, 10))
	w := httptest.NewRecorder()
	h.HandleVideoExtract(w, r)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("declared oversize: got %d, want 413", w.Code)
	}
	if hooks.framesCalled.Load() != 0 {
		t.Fatal("extractor ran for a declared-oversize request")
	}

	// A declared length that disagrees with the actual body is refused too.
	r = bridgeAuthedRequest(t, VideoBridgeExtractPath+"?frames=3", []byte("video"))
	r.Header.Set("Content-Length", "2")
	w = httptest.NewRecorder()
	h.HandleVideoExtract(w, r)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("length mismatch: got %d, want 413", w.Code)
	}

	// An empty body is refused.
	r = bridgeAuthedRequest(t, VideoBridgeExtractPath+"?frames=3", nil)
	w = httptest.NewRecorder()
	h.HandleVideoExtract(w, r)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("empty body: got %d, want 413", w.Code)
	}

	// An actual body over the cap is refused by the bounded read.
	big := bytes.Repeat([]byte("a"), videoBridgeMaxInputBytes+1)
	r = bridgeAuthedRequest(t, VideoBridgeExtractPath+"?frames=3", big)
	w = httptest.NewRecorder()
	h.HandleVideoExtract(w, r)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("bounded read: got %d, want 413", w.Code)
	}
	if hooks.framesCalled.Load() != 0 {
		t.Fatal("extractor ran for an actual-oversize request")
	}

	// The refusal is an invalid_request error, not a server error.
	if !strings.Contains(w.Body.String(), "invalid_request") {
		t.Fatalf("body %s does not carry the invalid_request type", w.Body.String())
	}
}

func TestVideoBridgeQueueCapacity503(t *testing.T) {
	release := make(chan struct{})
	hooks := &videoBridgeTestHooks{
		frames: func(ctx context.Context, _ []byte, _ int, _ string, _ *videoFocusBounds) (*videoFramesResult, error) {
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return fakeFramesResult(), nil
		},
	}
	h := newTestVideoBridge(t, hooks)

	// One request holds the single slot; four fill the pending list.
	hold := make(chan error, 1)
	go func() {
		w := httptest.NewRecorder()
		h.HandleVideoExtract(w, bridgeAuthedRequest(t, VideoBridgeExtractPath+"?frames=1", []byte("video")))
		hold <- fmt.Errorf("holder status %d", w.Code)
	}()
	// Wait until the holder is active.
	deadline := time.Now().Add(2 * time.Second)
	for h.queue.activeCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if h.queue.activeCount() != 1 {
		t.Fatal("holder never became active")
	}
	pending := make([]chan error, 4)
	for i := range pending {
		done := make(chan error, 1)
		pending[i] = done
		go func() {
			w := httptest.NewRecorder()
			h.HandleVideoExtract(w, bridgeAuthedRequest(t, VideoBridgeExtractPath+"?frames=1", []byte("video")))
			done <- fmt.Errorf("pending status %d", w.Code)
		}()
	}
	// Wait for the four to be queued.
	deadline = time.Now().Add(2 * time.Second)
	for h.queue.pendingCount() < 4 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if h.queue.pendingCount() != 4 {
		t.Fatalf("pending = %d, want 4", h.queue.pendingCount())
	}

	// The next request is refused with 503 and a Retry-After hint.
	w := httptest.NewRecorder()
	h.HandleVideoExtract(w, bridgeAuthedRequest(t, VideoBridgeExtractPath+"?frames=1", []byte("video")))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d body %s, want 503", w.Code, w.Body.String())
	}
	if ra := w.Header().Get("Retry-After"); ra != "1" {
		t.Fatalf("Retry-After = %q, want 1", ra)
	}
	close(release)
	for _, done := range pending {
		if err := <-done; !strings.Contains(err.Error(), "status 200") {
			t.Errorf("pending request failed: %v", err)
		}
	}
	if err := <-hold; !strings.Contains(err.Error(), "status 200") {
		t.Errorf("holder failed: %v", err)
	}
}

func TestVideoBridgeDeadlineExceeded504(t *testing.T) {
	t.Setenv("VIDEO_BRIDGE_TIMEOUT_MS", "1000")
	hooks := &videoBridgeTestHooks{
		frames: func(ctx context.Context, _ []byte, _ int, _ string, _ *videoFocusBounds) (*videoFramesResult, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	h := newTestVideoBridge(t, hooks)
	w := httptest.NewRecorder()
	h.HandleVideoExtract(w, bridgeAuthedRequest(t, VideoBridgeExtractPath+"?frames=1", []byte("video")))
	if w.Code != http.StatusGatewayTimeout {
		t.Fatalf("got %d body %s, want 504", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "deadline exceeded") {
		t.Fatalf("body %s does not name the deadline", w.Body.String())
	}
}

func TestVideoBridgeClientAbort499(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	hooks := &videoBridgeTestHooks{
		frames: func(ctx context.Context, _ []byte, _ int, _ string, _ *videoFocusBounds) (*videoFramesResult, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	h := newTestVideoBridge(t, hooks)
	r := bridgeAuthedRequest(t, VideoBridgeExtractPath+"?frames=1", []byte("video"))
	rCtx, cancel := context.WithCancel(r.Context())
	r = r.WithContext(rCtx)
	done := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		h.HandleVideoExtract(w, r)
		done <- w.Code
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case code := <-done:
		if code != 499 {
			t.Fatalf("got %d, want 499 (client aborted)", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not return after client abort")
	}
}

func TestVideoBridgeFailureTaxonomy(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantBody   string
	}{
		{
			name:       "duration over the cap is an invalid request",
			err:        errVideoDurationExceeded,
			wantStatus: http.StatusBadRequest,
			wantBody:   "duration limit",
		},
		{
			name:       "missing runtime binaries are unavailable",
			err:        fmt.Errorf("ffprobe: %w", exec.ErrNotFound),
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   "runtime is unavailable",
		},
		{
			name:       "anything else is an extraction failure",
			err:        errors.New("ffmpeg exited 1"),
			wantStatus: http.StatusUnprocessableEntity,
			wantBody:   "extraction failed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hooks := &videoBridgeTestHooks{
				frames: func(context.Context, []byte, int, string, *videoFocusBounds) (*videoFramesResult, error) {
					return nil, tc.err
				},
			}
			h := newTestVideoBridge(t, hooks)
			w := httptest.NewRecorder()
			h.HandleVideoExtract(w, bridgeAuthedRequest(t, VideoBridgeExtractPath+"?frames=1", []byte("video")))
			if w.Code != tc.wantStatus {
				t.Fatalf("got %d body %s, want %d", w.Code, w.Body.String(), tc.wantStatus)
			}
			if !strings.Contains(w.Body.String(), tc.wantBody) {
				t.Fatalf("body %s missing %q", w.Body.String(), tc.wantBody)
			}
		})
	}
}

func TestVideoExtractionQueueBounds(t *testing.T) {
	t.Run("serial execution", func(t *testing.T) {
		q := newVideoExtractionQueue(1, 4, 100<<20)
		var active, overlap atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				err := q.Run(context.Background(), 1, func(context.Context) error {
					if active.Add(1) > 1 {
						overlap.Add(1)
					}
					time.Sleep(5 * time.Millisecond)
					active.Add(-1)
					return nil
				})
				if err != nil {
					t.Errorf("Run: %v", err)
				}
			}()
		}
		wg.Wait()
		if overlap.Load() != 0 {
			t.Fatalf("concurrency 1 observed %d overlaps", overlap.Load())
		}
	})

	t.Run("pending bound", func(t *testing.T) {
		q := newVideoExtractionQueue(1, 2, 100<<20)
		block := make(chan struct{})
		release := make(chan struct{})
		go func() {
			_ = q.Run(context.Background(), 1, func(context.Context) error {
				close(block)
				<-release
				return nil
			})
		}()
		<-block
		var wg sync.WaitGroup
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_ = q.Run(context.Background(), 1, func(context.Context) error { return nil })
			}()
		}
		// Wait for the two to be queued, then the next must be refused.
		time.Sleep(50 * time.Millisecond)
		err := q.Run(context.Background(), 1, func(context.Context) error { return nil })
		if !errors.Is(err, errVideoQueueCapacity) {
			t.Fatalf("err = %v, want errVideoQueueCapacity", err)
		}
		close(release)
		wg.Wait()
	})

	t.Run("queued bytes bound", func(t *testing.T) {
		q := newVideoExtractionQueue(1, 4, 100)
		block := make(chan struct{})
		release := make(chan struct{})
		go func() {
			_ = q.Run(context.Background(), 1, func(context.Context) error {
				close(block)
				<-release
				return nil
			})
		}()
		<-block
		err := q.Run(context.Background(), 101, func(context.Context) error { return nil })
		if !errors.Is(err, errVideoQueueCapacity) {
			t.Fatalf("err = %v, want errVideoQueueCapacity", err)
		}
		close(release)
	})

	t.Run("aborted while waiting", func(t *testing.T) {
		q := newVideoExtractionQueue(1, 4, 100<<20)
		block := make(chan struct{})
		release := make(chan struct{})
		go func() {
			_ = q.Run(context.Background(), 1, func(context.Context) error {
				close(block)
				<-release
				return nil
			})
		}()
		<-block
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(20 * time.Millisecond)
			cancel()
		}()
		err := q.Run(ctx, 1, func(context.Context) error { return nil })
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		close(release)
	})
}

func TestVideoBridgeFrameTimestamps(t *testing.T) {
	got := calculateFrameTimestamps(10, 4)
	want := []float64{1.25, 3.75, 6.25, 8.75}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	// More frames than whole seconds clamp to the whole seconds.
	got = calculateFrameTimestamps(2.5, 8)
	if len(got) != 2 {
		t.Fatalf("clamped count = %d, want 2", len(got))
	}
}

func TestVideoBridgeSceneTimestampParsing(t *testing.T) {
	got := parseSceneChangeTimestamps(
		"frame=1 pts_time:0.2\nframe=2 pts_time:1.5\nframe=3 pts_time:9.9\nframe=4 pts_time:10.5",
		10,
	)
	want := []float64{0.2, 1.5, 9.9}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestVideoBridgeRuntimeUnavailableMapping(t *testing.T) {
	// The default runner surfaces a missing binary as a runtime-unavailable
	// failure, mapped to 503 by the handler.
	unavailable := makeVideoRuntimeUnavailableError("ffmpeg")
	if !errors.Is(unavailable, errVideoRuntimeUnavailable) {
		t.Fatal("makeVideoRuntimeUnavailableError did not wrap the sentinel")
	}
}
