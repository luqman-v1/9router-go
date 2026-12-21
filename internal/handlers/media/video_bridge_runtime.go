package media

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	json "encoding/json/v2"
)

// The default Video Bridge runtime: strictly local, array-argument ffmpeg /
// ffprobe against a temporary copy of the uploaded bytes (never a shell
// string), mirroring OmniRoute's videoBridgeRuntime / videoBridgeAudioExtraction
// / videoBridgeSubtitleRuntime. Every output is byte-capped; the duration cap
// is enforced by the probe before any extraction work.

const (
	videoFrameMaxBytes      = 4 << 20  // per frame
	videoFramesTotalMaxCap  = 23 << 20 // all frames of one request
	videoMaxDimension       = 8_192
	videoMaxPixels          = 33_554_432
	videoAudioMaxBytes      = 25 << 20
	videoAudioSampleRateHz  = 16_000
	videoAudioChannels      = 1
	videoSubtitleMaxStreams = 2
	videoSubtitleMaxBytes   = 256 << 10 // 256 KiB
	jpegFrameDataURIPrefix  = "data:image/jpeg;base64,"
)

var ptsTimeRE = regexp.MustCompile(`pts_time:([0-9]+(?:\.[0-9]*)?|\.[0-9]+)`)

type videoCommandRunner func(ctx context.Context, executable string, args ...string) (string, string, error)

func defaultVideoCommandRunner(ctx context.Context, executable string, args ...string) (string, string, error) {
	cmd := exec.CommandContext(ctx, executable, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), stderr.String(), err
	}
	return stdout.String(), stderr.String(), nil
}

// videoBridgeCommandRunner is a seam for tests to stub ffmpeg/ffprobe.
var videoBridgeCommandRunner = defaultVideoCommandRunner

func wrapRunnerError(executable string, err error) error {
	if errors.Is(err, exec.ErrNotFound) {
		return makeVideoRuntimeUnavailableError(executable)
	}
	return fmt.Errorf("%s failed: %w", executable, err)
}

type videoProbeMetadata struct {
	DurationSeconds float64
	FormatName      string
	Width           int
	Height          int
	StreamIndex     int
}

// probeLocalVideo validates the container through ffprobe: a decodable video
// stream, in-range dimensions, and a duration inside the cap.
func probeLocalVideo(ctx context.Context, runner videoCommandRunner, inputPath string, maxDurationSeconds float64) (videoProbeMetadata, error) {
	out, _, err := runner(ctx, "ffprobe",
		"-v", "error",
		"-select_streams", "v:0",
		"-show_entries", "stream=index,codec_name,width,height:format=duration,format_name",
		"-of", "json", inputPath)
	if err != nil {
		return videoProbeMetadata{}, wrapRunnerError("ffprobe", err)
	}
	var probe struct {
		Streams []struct {
			Index     int    `json:"index"`
			CodecName string `json:"codec_name"`
			Width     int    `json:"width"`
			Height    int    `json:"height"`
		} `json:"streams"`
		Format struct {
			Duration   string `json:"duration"`
			FormatName string `json:"format_name"`
		} `json:"format"`
	}
	if err := json.Unmarshal([]byte(out), &probe); err != nil {
		return videoProbeMetadata{}, fmt.Errorf("ffprobe output unparseable: %w", err)
	}
	if len(probe.Streams) == 0 {
		return videoProbeMetadata{}, errors.New("video bridge input has no video stream")
	}
	duration, err := strconv.ParseFloat(strings.TrimSpace(probe.Format.Duration), 64)
	if err != nil || duration <= 0 {
		return videoProbeMetadata{}, errors.New("video bridge input has no measurable duration")
	}
	if duration > maxDurationSeconds {
		return videoProbeMetadata{}, errVideoDurationExceeded
	}
	stream := probe.Streams[0]
	if stream.Width < 1 || stream.Height < 1 || stream.Width > videoMaxDimension || stream.Height > videoMaxDimension ||
		stream.Width*stream.Height > videoMaxPixels {
		return videoProbeMetadata{}, errors.New("video bridge input dimensions are out of range")
	}
	return videoProbeMetadata{
		DurationSeconds: duration,
		FormatName:      probe.Format.FormatName,
		Width:           stream.Width,
		Height:          stream.Height,
		StreamIndex:     stream.Index,
	}, nil
}

// writeVideoInputMaterial copies the uploaded bytes to a 0600 file under a
// fresh temp directory and returns its path plus a cleanup func.
func writeVideoInputMaterial(prefix string, input []byte) (dir string, inputPath string, cleanup func(), err error) {
	dir, err = os.MkdirTemp("", prefix)
	if err != nil {
		return "", "", nil, fmt.Errorf("video bridge temp dir: %w", err)
	}
	cleanup = func() { _ = os.RemoveAll(dir) }
	inputPath = filepath.Join(dir, "input.video")
	if err := os.WriteFile(inputPath, input, 0o600); err != nil {
		cleanup()
		return "", "", nil, fmt.Errorf("video bridge input write: %w", err)
	}
	return dir, inputPath, cleanup, nil
}

// resolveVideoFocusWindow clamps the request bounds into the video; nil when
// the request carried no bounds.
func resolveVideoFocusWindow(durationSeconds float64, bounds *videoFocusBounds) (*videoFocusWindow, error) {
	if bounds == nil || (bounds.StartSeconds == 0 && bounds.EndSeconds == 0) {
		return nil, nil
	}
	start := bounds.StartSeconds
	end := bounds.EndSeconds
	if bounds.EndSeconds == 0 {
		end = durationSeconds
	}
	if end <= start {
		return nil, errors.New("video focus window must have a positive duration")
	}
	return &videoFocusWindow{StartSeconds: start, EndSeconds: end}, nil
}

// calculateFrameTimestamps spreads the requested count across the window,
// clamped to the whole seconds it can fill.
func calculateFrameTimestamps(durationSeconds float64, requestedFrameCount int) []float64 {
	frameCount := requestedFrameCount
	if whole := int(durationSeconds); whole >= 1 && frameCount > whole {
		frameCount = whole
	}
	if frameCount < 1 {
		frameCount = 1
	}
	timestamps := make([]float64, frameCount)
	for i := range timestamps {
		timestamps[i] = (float64(i) + 0.5) * durationSeconds / float64(frameCount)
	}
	return timestamps
}

func parseSceneChangeTimestamps(output string, durationSeconds float64) []float64 {
	seen := map[float64]bool{}
	var out []float64
	for _, m := range ptsTimeRE.FindAllStringSubmatch(output, -1) {
		ts, err := strconv.ParseFloat(m[1], 64)
		if err != nil || ts <= 0 || ts >= durationSeconds {
			continue
		}
		ts, _ = strconv.ParseFloat(strconv.FormatFloat(ts, 'f', 3, 64), 64)
		if !seen[ts] {
			seen[ts] = true
			out = append(out, ts)
		}
	}
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// samplingDecision picks the frame timestamps for a policy. uniform spreads
// evenly; scene_aware / segment_aware sample around detected scene changes
// and fall back to uniform when the video shows none.
// shortcut: the reference's structural-analysis metrics (blur / freeze
// detection) are not ported; scene candidates drive both aware policies.
func samplingDecision(durationSeconds float64, requestedFrameCount int, policy string, sceneCandidates []float64, focus *videoFocusWindow) (videoSamplingMeta, []float64) {
	start, end := 0.0, durationSeconds
	if focus != nil {
		start, end = focus.StartSeconds, focus.EndSeconds
	}
	uniform := calculateFrameTimestamps(end-start, requestedFrameCount)
	for i := range uniform {
		uniform[i] += start
	}
	var inWindow []float64
	for _, c := range sceneCandidates {
		if c > start && c < end {
			inWindow = append(inWindow, c)
		}
	}
	if policy == "uniform" || len(inWindow) == 0 {
		return videoSamplingMeta{
			CandidateCount:  len(inWindow),
			FocusWindow:     focus,
			PolicyEffective: "uniform",
			PolicyRequested: policy,
		}, uniform
	}
	timestamps := make([]float64, 0, len(uniform))
	for i := range uniform {
		idx := i * (len(inWindow) - 1) / (len(uniform) - 1)
		if len(uniform) == 1 {
			idx = 0
		}
		timestamps = append(timestamps, inWindow[idx])
	}
	return videoSamplingMeta{
		CandidateCount:  len(inWindow),
		FocusWindow:     focus,
		PolicyEffective: policy,
		PolicyRequested: policy,
	}, timestamps
}

// videoBridgeExtractFrames samples the requested frames as bounded JPEG data
// URIs (policy: uniform | scene_aware | segment_aware).
func videoBridgeExtractFrames(ctx context.Context, input []byte, frameCount int, policy string, focus *videoFocusBounds) (*videoFramesResult, error) {
	_, inputPath, cleanup, err := writeVideoInputMaterial("9router-video-broker-", input)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	runner := defaultVideoCommandRunner
	meta, err := probeLocalVideo(ctx, runner, inputPath, videoBridgeMaxDurationSeconds)
	if err != nil {
		return nil, err
	}
	window, err := resolveVideoFocusWindow(meta.DurationSeconds, focus)
	if err != nil {
		return nil, err
	}
	var sceneCandidates []float64
	if policy != "uniform" {
		out, _, err := runner(ctx, "ffmpeg",
			"-nostdin", "-hide_banner", "-loglevel", "info",
			"-protocol_whitelist", "file", "-threads", "1",
			"-i", inputPath,
			"-vf", "select='gt(scene,0.3)',metadata=print",
			"-an", "-f", "null", "-")
		if err != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, ctx.Err()
			}
			return nil, wrapRunnerError("ffmpeg", err)
		}
		sceneCandidates = parseSceneChangeTimestamps(out, meta.DurationSeconds)
	}
	sampling, timestamps := samplingDecision(meta.DurationSeconds, frameCount, policy, sceneCandidates, window)

	frames := make([]videoFrameResult, 0, len(timestamps))
	totalBytes := 0
	for i, ts := range timestamps {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		framePath := filepath.Join(filepath.Dir(inputPath), fmt.Sprintf("frame-%02d.jpg", i))
		if _, _, err := runner(ctx, "ffmpeg",
			"-nostdin", "-hide_banner", "-loglevel", "error",
			"-protocol_whitelist", "file", "-threads", "1",
			"-ss", strconv.FormatFloat(ts, 'f', 3, 64),
			"-i", inputPath,
			"-frames:v", "1", "-q:v", "2",
			"-f", "image2", "-y", framePath); err != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, ctx.Err()
			}
			return nil, wrapRunnerError("ffmpeg", err)
		}
		frameBytes, err := os.ReadFile(framePath)
		if err != nil {
			return nil, fmt.Errorf("video frame %d unreadable: %w", i, err)
		}
		if len(frameBytes) < 1 || len(frameBytes) > videoFrameMaxBytes {
			return nil, fmt.Errorf("video frame %d outside the byte budget", i)
		}
		totalBytes += len(frameBytes)
		if totalBytes > videoFramesTotalMaxCap {
			return nil, errors.New("video frames exceed the total byte budget")
		}
		frames = append(frames, videoFrameResult{
			DataURI:          jpegFrameDataURIPrefix + base64.StdEncoding.EncodeToString(frameBytes),
			TimestampSeconds: ts,
		})
	}
	return &videoFramesResult{
		DurationSeconds: meta.DurationSeconds,
		Frames:          frames,
		Sampling:        sampling,
	}, nil
}

// videoBridgeExtractAudio renders the first audio stream as a bounded mono
// 16 kHz PCM WAV data URI.
func videoBridgeExtractAudio(ctx context.Context, input []byte) (*videoAudioEnvelope, error) {
	_, inputPath, cleanup, err := writeVideoInputMaterial("9router-video-audio-broker-", input)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	runner := defaultVideoCommandRunner
	meta, err := probeLocalVideo(ctx, runner, inputPath, videoBridgeMaxDurationSeconds)
	if err != nil {
		return nil, err
	}
	outputPath := filepath.Join(filepath.Dir(inputPath), "audio.wav")
	if _, _, err := runner(ctx, "ffmpeg",
		"-nostdin", "-hide_banner", "-loglevel", "error",
		"-protocol_whitelist", "file", "-threads", "1",
		"-i", inputPath,
		"-vn", "-map", "0:a:0",
		"-ac", strconv.Itoa(videoAudioChannels),
		"-ar", strconv.Itoa(videoAudioSampleRateHz),
		"-sample_fmt", "s16",
		"-t", strconv.FormatFloat(meta.DurationSeconds, 'f', 3, 64),
		"-f", "wav", "-y", outputPath); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, ctx.Err()
		}
		return nil, wrapRunnerError("ffmpeg", err)
	}
	audioBytes, err := os.ReadFile(outputPath)
	if err != nil {
		return nil, fmt.Errorf("video audio unreadable: %w", err)
	}
	if len(audioBytes) < 1 || len(audioBytes) > videoAudioMaxBytes {
		return nil, errors.New("video audio outside the byte budget")
	}
	return &videoAudioEnvelope{
		Audio: videoAudioResult{
			Channels:     videoAudioChannels,
			DataURI:      "data:audio/wav;base64," + base64.StdEncoding.EncodeToString(audioBytes),
			SampleRateHz: videoAudioSampleRateHz,
		},
		DurationSeconds: meta.DurationSeconds,
	}, nil
}

// videoSubtitleCodecAllowlist is the only subtitle codecs this probe touches.
var videoSubtitleCodecAllowlist = map[string]bool{"mov_text": true, "subrip": true, "webvtt": true}

// videoBridgeExtractSubtitles probes allowlisted subtitle streams and returns
// each as WebVTT text.
func videoBridgeExtractSubtitles(ctx context.Context, input []byte) (*videoSubtitleResult, error) {
	_, inputPath, cleanup, err := writeVideoInputMaterial("9router-video-subtitle-", input)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	runner := videoBridgeCommandRunner
	meta, err := probeLocalVideo(ctx, runner, inputPath, videoBridgeMaxDurationSeconds)
	if err != nil {
		return nil, err
	}
	out, _, err := videoBridgeCommandRunner(ctx, "ffprobe",
		"-v", "error",
		"-select_streams", "s",
		"-show_entries", "stream=index,codec_type,codec_name",
		"-of", "json", inputPath)
	if err != nil {
		return nil, wrapRunnerError("ffprobe", err)
	}
	var probe struct {
		Streams []struct {
			Index     int    `json:"index"`
			CodecType string `json:"codec_type"`
			CodecName string `json:"codec_name"`
		} `json:"streams"`
	}
	if err := json.Unmarshal([]byte(out), &probe); err != nil {
		return nil, fmt.Errorf("ffprobe output unparseable: %w", err)
	}
	result := &videoSubtitleResult{
		DurationSeconds: meta.DurationSeconds,
		FormatName:      meta.FormatName,
		Streams:         []videoSubtitleStream{},
	}
	deadlineAt := time.Now().Add(videoBridgeSubtitleDeadline)
	subtitleOrdinal := 0
	for _, stream := range probe.Streams {
		if stream.CodecType != "subtitle" {
			continue
		}
		// 0:s:N indexes ALL subtitle streams of the input, so count every
		// subtitle stream, not just the allowlisted ones we probe.
		subtitleOrdinal++
		if !videoSubtitleCodecAllowlist[stream.CodecName] {
			continue
		}
		if len(result.Streams) >= videoSubtitleMaxStreams {
			break
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		remaining := time.Until(deadlineAt)
		if remaining <= 0 {
			break
		}
		streamCtx, cancel := context.WithTimeout(ctx, remaining)
		outputPath := filepath.Join(filepath.Dir(inputPath), fmt.Sprintf("subtitle-%d.vtt", stream.Index))
		_, _, err := videoBridgeCommandRunner(streamCtx, "ffmpeg",
			"-nostdin", "-hide_banner", "-loglevel", "error",
			"-protocol_whitelist", "file", "-threads", "1",
			"-i", inputPath,
			"-map", fmt.Sprintf("0:s:%d", subtitleOrdinal-1),
			"-f", "webvtt", "-y", outputPath)
		cancel()
		if err != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, ctx.Err()
			}
			return nil, wrapRunnerError("ffmpeg", err)
		}
		webvtt, err := os.ReadFile(outputPath)
		if err != nil {
			return nil, fmt.Errorf("video subtitle stream %d unreadable: %w", stream.Index, err)
		}
		if len(webvtt) > videoSubtitleMaxBytes {
			return nil, errors.New("video subtitles exceed the byte budget")
		}
		result.Streams = append(result.Streams, videoSubtitleStream{
			CodecName:   stream.CodecName,
			StreamIndex: stream.Index,
			WebVTT:      string(webvtt),
		})
	}
	return result, nil
}
