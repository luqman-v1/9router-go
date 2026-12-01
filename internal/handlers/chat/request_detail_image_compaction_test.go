package chat

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"9router/proxy/internal/constants"
)

// Oversized inline image compaction on the stored request-detail path.
// Ported from OmniRoute main 332e93b95
// (open-sse/handlers/chatCore/logTruncation.ts collapseOversizedDataUrlForLog):
// an image data URL larger than the text limit is replaced by a compact
// reference (mime, base64 length, sha256 fingerprint, short head) instead of
// being head/tail-truncated into a corrupt half-image. The reference keeps only
// a 64-char head, never the base64 payload.
//
// The redaction engine runs before compaction (see logUsage/LogFailure), so
// these pin compaction on the already-redacted payload, with the existing
// credential mask intact.

const testImageMime = "image/png"

// syntheticImageBase64 is a deterministic, valid-base64 stand-in for image
// bytes. It is generated, never a real image, and no assertion depends on its
// content beyond length and the leading magic the head keeps.
func syntheticImageBase64(n int) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	var b strings.Builder
	b.Grow(n)
	for i := range n {
		b.WriteByte(alphabet[i%len(alphabet)])
	}
	return b.String()
}

func imageRefFields(t *testing.T, ref any) map[string]any {
	t.Helper()
	m, ok := ref.(map[string]any)
	if !ok {
		t.Fatalf("image reference is not an object: %T", ref)
	}
	return m
}

func TestCollapseOversizedDataURLForLog(t *testing.T) {
	over := constants.MaxMessageContentLen + 1000
	b64 := syntheticImageBase64(over)
	full := "data:" + testImageMime + ";base64," + b64
	sum := sha256.Sum256([]byte(b64))
	wantHash := hex.EncodeToString(sum[:])[:16]

	tests := []struct {
		name      string
		value     string
		wantRef   bool
		wantSame  bool
		wantMime  string
		wantBytes int
	}{
		{
			name:     "oversized image data url collapses to a reference",
			value:    full,
			wantRef:  true,
			wantMime: testImageMime,
			// base64 length is the character count, matching the JS .length.
			wantBytes: len(b64),
		},
		{
			name:     "string at the limit is untouched",
			value:    strings.Repeat("y", constants.MaxMessageContentLen),
			wantSame: true,
		},
		{
			name:     "oversized non-image string is returned unchanged",
			value:    strings.Repeat("z", over),
			wantSame: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := collapseOversizedDataURLForLog(tt.value)
			if tt.wantSame {
				gotStr, ok := got.(string)
				if !ok {
					t.Fatalf("value returned non-string: %T", got)
				}
				if gotStr != tt.value {
					t.Errorf("value altered: got %d bytes, want %d", len(gotStr), len(tt.value))
				}
				return
			}
			if tt.wantRef {
				ref := imageRefFields(t, got)
				if ref["_omniroute_image_ref"] != true {
					t.Errorf("missing _omniroute_image_ref marker: %v", ref)
				}
				if ref["mime"] != tt.wantMime {
					t.Errorf("mime = %v, want %q", ref["mime"], tt.wantMime)
				}
				if ref["base64Bytes"] != tt.wantBytes {
					t.Errorf("base64Bytes = %v, want %d", ref["base64Bytes"], tt.wantBytes)
				}
				if ref["sha256"] != wantHash {
					t.Errorf("sha256 = %v, want %q", ref["sha256"], wantHash)
				}
				head, _ := ref["head"].(string)
				if len(head) > 64 {
					t.Errorf("head longer than 64 chars: %d", len(head))
				}
				if !strings.HasPrefix(head, "data:"+tt.wantMime+";base64,") {
					t.Errorf("head does not carry the data-url prefix: %q", head)
				}
				raw, _ := json.Marshal(ref)
				if strings.Contains(string(raw), b64[256:384]) {
					t.Errorf("reference leaked raw base64 payload beyond the head")
				}
			}
		})
	}
}

func TestRedactStoredSecretsCompactsOversizedImage(t *testing.T) {
	b64 := syntheticImageBase64(constants.MaxMessageContentLen + 2000)
	payload := map[string]any{
		"request": map[string]any{
			"messages": []any{
				map[string]any{
					"role": "user",
					"content": []any{
						map[string]any{"type": "text", "text": "look at this"},
						map[string]any{"type": "image_url", "image_url": map[string]any{
							"url": "data:" + testImageMime + ";base64," + b64,
						}},
					},
				},
			},
		},
	}

	out := redactStoredSecrets(payload)
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal redacted payload: %v", err)
	}
	// The reference keeps only the documented 64-char head; the base64
	// payload beyond it must be gone.
	if strings.Contains(string(raw), b64[256:384]) {
		t.Fatalf("redacted payload retained raw base64 image bytes beyond the head")
	}
	if !strings.Contains(string(raw), "_omniroute_image_ref") {
		t.Fatalf("redacted payload missing the image reference marker: %s", raw)
	}
}

func TestRedactStoredSecretsKeepsSmallImageInline(t *testing.T) {
	// A small inline image is under the text limit and must survive verbatim:
	// compaction is for oversized values only.
	small := "data:" + testImageMime + ";base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAAB"
	payload := map[string]any{
		"request": map[string]any{
			"messages": []any{
				map[string]any{"role": "user", "content": small},
			},
		},
	}

	out := redactStoredSecrets(payload)
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal redacted payload: %v", err)
	}
	if !strings.Contains(string(raw), small) {
		t.Fatalf("small inline image was altered: %s", raw)
	}
	if strings.Contains(string(raw), "_omniroute_image_ref") {
		t.Fatalf("small inline image was compacted: %s", raw)
	}
}
