package executor

import (
	"bytes"
	json "encoding/json/v2"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	// qoderMaxImageBytes: images larger than this are stubbed without an upload attempt.
	// Matches upstream MAX_IMAGE_BYTES (10MB).
	qoderMaxImageBytes = 10 * 1024 * 1024

	// qoderMaxPayloadBytes: drop remaining inlined binaries if the Qoder JSON
	// body would still exceed this. Matches upstream QODER_MAX_PAYLOAD_BYTES (6 MiB).
	qoderMaxPayloadBytes = 6 * 1024 * 1024

	// qoderInlineFallbackMaxBytes: if OSS upload fails, keep tiny data-URIs;
	// anything larger is stubbed. Matches upstream QODER_INLINE_FALLBACK_MAX_BYTES (512 KiB).
	qoderInlineFallbackMaxBytes = 512 * 1024
)

var (
	qoderImageMimeRegex = regexp.MustCompile(`(?i)^image/`)
	qoderDataURIRegex   = regexp.MustCompile(`(?i)data:[^;]+;base64,[A-Za-z0-9+/=\s]+`)
)

func qoderMimeExt(mime string) string {
	m := strings.ToLower(mime)
	switch {
	case strings.Contains(m, "png"):
		return "png"
	case strings.Contains(m, "jpeg") || strings.Contains(m, "jpg"):
		return "jpg"
	case strings.Contains(m, "gif"):
		return "gif"
	case strings.Contains(m, "webp"):
		return "webp"
	case strings.Contains(m, "bmp"):
		return "bmp"
	case strings.Contains(m, "pdf"):
		return "pdf"
	default:
		return "bin"
	}
}

func qoderDecodedBytes(b64 string) int {
	if b64 == "" {
		return 0
	}
	compact := strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, b64)
	return len(compact) * 3 / 4
}

func qoderStubText(name, mime string, sizeBytes int, reason string) string {
	label := name
	if label == "" {
		label = mime
	}
	if label == "" {
		label = "attachment"
	}
	size := ""
	if sizeBytes > 0 {
		size = fmt.Sprintf(", %d bytes", sizeBytes)
	}
	return fmt.Sprintf("[file omitted: %s%s — %s]", label, size, reason)
}

func qoderBuildMultipartFile(data []byte, fileName, mediaType string) (string, []byte) {
	boundary := fmt.Sprintf("----9routerQoder%x%s", time.Now().UnixNano(), uuid.NewString()[:8])
	if fileName == "" {
		fileName = "upload." + qoderMimeExt(mediaType)
	}
	if mediaType == "" {
		mediaType = "application/octet-stream"
	}

	var buf bytes.Buffer
	fmt.Fprintf(&buf, "--%s\r\nContent-Disposition: form-data; name=\"file\"; filename=\"%s\"\r\nContent-Type: %s\r\n\r\n",
		boundary, fileName, mediaType)
	buf.Write(data)
	fmt.Fprintf(&buf, "\r\n--%s--\r\n", boundary)

	return boundary, buf.Bytes()
}

func qoderExtractURLFromUploadResponse(body []byte) string {
	var val any
	if err := json.Unmarshal(body, &val); err != nil {
		return ""
	}
	root, ok := val.(map[string]any)
	if !ok {
		return ""
	}
	result := root
	if r, ok := root["result"].(map[string]any); ok {
		result = r
	}

	for _, arrCandidate := range []any{result["imageUrls"], result["image_urls"], root["imageUrls"], root["image_urls"]} {
		if arr, ok := arrCandidate.([]any); ok && len(arr) > 0 {
			if s, ok := arr[0].(string); ok && s != "" {
				return s
			}
		}
	}
	for _, key := range []string{"imageUrl", "image_url", "url", "ossUrl", "oss_url", "originalUrl", "originUrl", "link", "image"} {
		for _, candidate := range []map[string]any{result, root} {
			if v, ok := candidate[key].(string); ok && v != "" {
				return v
			}
		}
	}
	if innerBody, ok := root["body"].(string); ok && innerBody != "" {
		return qoderExtractURLFromUploadResponse([]byte(innerBody))
	}
	return ""
}

// qoderUploadFn is the signature for an image uploader, matching upstream defaultUploadImage.
