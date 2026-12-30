package media

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestVideoBridgeSubtitleProbeMapsSubtitleOrdinal verifies that the ffmpeg
// -map ordinal counts ALL subtitle streams of the input, not just the
// allowlisted ones appended to the result (issue #2916): a non-allowlisted
// codec (dvd_subtitle) preceding an allowlisted one (subrip) must still map
// 0:s:1 so the subrip stream is probed.
func TestVideoBridgeSubtitleProbeMapsSubtitleOrdinal(t *testing.T) {
	videoProbeJSON := `{"streams": [{"index": 0, "codec_name": "h264", "width": 640, "height": 360}], "format": {"duration": "5.0", "format_name": "matroska"}}`
	subtitleProbeJSON := `{"streams": [{"index": 1, "codec_type": "subtitle", "codec_name": "dvd_subtitle"}, {"index": 2, "codec_type": "subtitle", "codec_name": "subrip"}]}`
	var ffmpegMaps []string
	prev := videoBridgeCommandRunner
	defer func() { videoBridgeCommandRunner = prev }()
	videoBridgeCommandRunner = func(ctx context.Context, executable string, args ...string) (string, string, error) {
		switch executable {
		case "ffprobe":
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "-select_streams v:0") {
				return videoProbeJSON, "", nil
			}
			if strings.Contains(joined, "-select_streams s") {
				return subtitleProbeJSON, "", nil
			}
			return "", "", fmt.Errorf("unexpected ffprobe args: %v", args)
		case "ffmpeg":
			for i := 0; i+1 < len(args); i++ {
				if args[i] == "-map" {
					ffmpegMaps = append(ffmpegMaps, args[i+1])
				}
			}
			outIdx := -1
			for i := len(args) - 1; i >= 0; i-- {
				if strings.HasSuffix(args[i], ".vtt") {
					outIdx = i
					break
				}
			}
			if outIdx < 0 {
				return "", "", fmt.Errorf("ffmpeg: no output path in args %v", args)
			}
			if err := os.MkdirAll(filepath.Dir(args[outIdx]), 0o700); err != nil {
				return "", "", err
			}
			if err := os.WriteFile(args[outIdx], []byte("WEBVTT\n\n00:00.000 --> 00:02.000\nhi\n"), 0o600); err != nil {
				return "", "", err
			}
			return "", "", nil
		default:
			return "", "", fmt.Errorf("unexpected executable %q", executable)
		}
	}
	result, err := videoBridgeExtractSubtitles(context.Background(), []byte("fake video bytes"))
	if err != nil {
		t.Fatalf("videoBridgeExtractSubtitles: unexpected error: %v", err)
	}
	if len(ffmpegMaps) != 1 {
		t.Fatalf("expected 1 ffmpeg -map call for the allowlisted subrip stream, got %d", len(ffmpegMaps))
	}
	if ffmpegMaps[0] != "0:s:1" {
		t.Fatalf("ffmpeg -map = %q, want %q (subrip is subtitle ordinal 1 after dvd_subtitle)", ffmpegMaps[0], "0:s:1")
	}
	if len(result.Streams) != 1 {
		t.Fatalf("expected exactly 1 returned subtitle stream, got %d", len(result.Streams))
	}
	got := result.Streams[0]
	if got.CodecName != "subrip" || got.StreamIndex != 2 {
		t.Fatalf("returned stream = codec %q index %d, want subrip index 2", got.CodecName, got.StreamIndex)
	}
	if !strings.Contains(got.WebVTT, "WEBVTT") {
		t.Fatalf("returned WebVTT %q does not look like WebVTT", got.WebVTT)
	}
}
