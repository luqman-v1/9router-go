package chat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	json "encoding/json/v2"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/db"
	"9router/proxy/internal/translator"
)

// Oversized inline image compaction on the stored request-detail path.
// Ported from OmniRoute main 332e93b95
// (open-sse/handlers/chatCore/logTruncation.ts collapseOversizedDataUrlForLog):
// an image data URL larger than the text limit is replaced by a compact
// reference (mime, base64 length, sha256 fingerprint, short head) instead of
// being head/tail-truncated into a corrupt half-image. The reference keeps only
// a 64-char head, never the base64 payload.
//
// Compaction runs inside extractContent, ahead of the per-message truncation
// that would otherwise cut an image to 500 bytes, and again over the whole
// redacted payload (see logUsage/LogFailure). The redaction engine masks
// credentials before the second pass, so these pin compaction with the existing
// credential mask intact.

const testImageMime = "image/png"

// syntheticImageBase64 is a deterministic, valid-base64 stand-in for image
// bytes. It is generated, never a real image, and no assertion depends on its
// content beyond length and the leading magic the head keeps.
//
// The bytes are a full-period LCG over the 64-symbol base64 alphabet, so every
// 64-char window is distinct. A repeating alphabet would let a long probe
// string recur by coincidence and report a leak that is not there.
func syntheticImageBase64(n int) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	var b strings.Builder
	b.Grow(n)
	x := uint32(0x9e3779b9)
	for range n {
		x = x*1664525 + 1013904223
		b.WriteByte(alphabet[x>>26])
	}
	return b.String()
}

// imageRefHeadLen is the documented head the reference keeps.
const imageRefHeadLen = 64

// storedPayloadLeaksBase64 reports whether a stored payload carries base64
// image bytes the reference must not have kept.
//
// The walk decodes every string that holds an image reference and compares its
// base64 against the original, so the only bytes allowed are the head. Comparing
// the whole row for a fixed slice is not enough: a slice can recur by
// coincidence, and a longer stored string can hold one as a fragment.
func storedPayloadLeaksBase64(t *testing.T, payload any, b64 string) bool {
	t.Helper()
	leaked := false
	var walk func(v any)
	walk = func(v any) {
		switch tv := v.(type) {
		case string:
			checkImageRefString(t, tv, b64, &leaked)
		case map[string]any:
			for _, val := range tv {
				walk(val)
			}
		case []any:
			for _, val := range tv {
				walk(val)
			}
		}
	}
	walk(payload)
	return leaked
}

// checkImageRefString decodes one stored string as an image reference and
// reports whether its base64 is longer than the head.
func checkImageRefString(t *testing.T, s string, b64 string, leaked *bool) {
	t.Helper()
	start := strings.Index(s, `{"_omniroute_image_ref"`)
	if start < 0 {
		anchor := strings.Index(s, `"_omniroute_image_ref"`)
		if anchor < 0 {
			return
		}
		start = strings.LastIndexByte(s[:anchor], '{')
	}
	var ref map[string]any
	if err := json.Unmarshal([]byte(s[start:]), &ref); err != nil {
		return
	}
	head, _ := ref["head"].(string)
	if len(head) > imageRefHeadLen {
		*leaked = true
		return
	}
	// The head is the data-url prefix followed by that many base64 characters.
	// Only those characters may appear; anything past them is the leak.
	prefix := "data:" + testImageMime + ";base64,"
	kept := len(head) - len(prefix)
	if kept < 0 {
		kept = 0
	}
	if strings.Contains(s[start:], b64[kept:]) {
		*leaked = true
	}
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
				if storedPayloadLeaksBase64(t, ref, b64) {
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
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("redacted payload is not JSON: %v", err)
	}
	if storedPayloadLeaksBase64(t, decoded, b64) {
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

// storedDetailData runs one real logging pass over a request body and returns
// the row text the Recent Requests tab would persist. It is the boundary the
// old tests never reached: they handed redactStoredSecrets an already-built
// payload, so the per-message truncation that runs first was never exercised.
func storedDetailData(t *testing.T, messages []map[string]any) string {
	t.Helper()
	database, cleanup := setupChatTestDB(t)
	t.Cleanup(cleanup)
	handler := NewChatHandler(db.NewRepo(database))

	body, err := json.Marshal(map[string]any{"model": "gpt-test", "messages": messages})
	if err != nil {
		t.Fatalf("marshal request body: %v", err)
	}
	handler.LogUsage(context.Background(),
		&UsageLogInfo{Provider: "openai", Model: "gpt-test", ConnectionID: "conn-1", Endpoint: "/v1/chat/completions"},
		&translator.OpenAIUsage{PromptTokens: 7, CompletionTokens: 3},
		42, body, nil,
	)

	var data string
	if err := database.QueryRow(`SELECT data FROM requestDetails WHERE status = 'success'`).Scan(&data); err != nil {
		t.Fatalf("read stored detail: %v", err)
	}
	return data
}

// TestStoredDetailCompactsOversizedImage covers the shape the issue reports: an
// array-content image_url block. The block used to be dropped at extractContent
// before redaction ever ran, so the row kept no trace of the image at all.
func TestStoredDetailCompactsOversizedImage(t *testing.T) {
	b64 := syntheticImageBase64(constants.MaxMessageContentLen + 2000)
	data := storedDetailData(t, []map[string]any{{
		"role": "user",
		"content": []any{
			map[string]any{"type": "text", "text": "look at this"},
			map[string]any{"type": "image_url", "image_url": map[string]any{
				"url": "data:" + testImageMime + ";base64," + b64,
			}},
		},
	}})

	if !strings.Contains(data, "_omniroute_image_ref") {
		t.Fatalf("stored detail carries no image reference: %s", data)
	}
	// The reference is nested inside the message content string, so the row is
	// decoded before the leak check walks it.
	var row map[string]any
	if err := json.Unmarshal([]byte(data), &row); err != nil {
		t.Fatalf("stored detail is not JSON: %v", err)
	}
	if storedPayloadLeaksBase64(t, row, b64) {
		t.Fatalf("stored detail retained raw base64 image bytes: %s", data)
	}
	// The reference describes the whole image, not the 500-byte fragment the
	// message truncation used to leave behind. Parse the row rather than
	// substring-match it: the reference is nested inside the message content
	// string, so the numbers are read back out of it.
	request_, _ := row["request"].(map[string]any)
	req, _ := request_["messages"].([]any)
	if len(req) == 0 {
		t.Fatalf("stored detail carries no messages: %s", data)
	}
	msg, _ := req[0].(map[string]any)
	text, _ := msg["content"].(string)
	start := strings.Index(text, `{"_omniroute_image_ref"`)
	if start < 0 {
		// json.Marshal emits fields in map order; the marker may not be first.
		anchor := strings.Index(text, `"_omniroute_image_ref"`)
		if anchor < 0 {
			t.Fatalf("message content carries no image reference: %q", text)
		}
		start = strings.LastIndexByte(text[:anchor], '{')
	}
	var ref map[string]any
	if err := json.Unmarshal([]byte(text[start:]), &ref); err != nil {
		t.Fatalf("image reference is not JSON: %v (%q)", err, text[start:])
	}
	if got, want := len(b64), int(ref["base64Bytes"].(float64)); got != want {
		t.Errorf("base64Bytes = %d, want the full image length %d", want, got)
	}
	sum := sha256.Sum256([]byte(b64))
	if want := hex.EncodeToString(sum[:])[:16]; ref["sha256"] != want {
		t.Errorf("sha256 = %v, want %q", ref["sha256"], want)
	}
	// The row is still a diagnostics row: the text beside the image survives.
	if !strings.Contains(data, "look at this") {
		t.Errorf("stored detail lost the text block beside the image: %s", data)
	}
}

// TestStoredDetailKeepsOrdinaryTruncation covers everything that is not an
// oversized image: ordinary text, a non-image data URL and a small inline image
// all keep the byte truncation they always had.
func TestStoredDetailKeepsOrdinaryTruncation(t *testing.T) {
	small := "data:" + testImageMime + ";base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAAB"
	oversize := strings.Repeat("z", constants.MaxMessageContentLen+1000)
	pdf := "data:application/pdf;base64," + syntheticImageBase64(constants.MaxMessageContentLen+1000)

	data := storedDetailData(t, []map[string]any{
		{"role": "user", "content": oversize},
		{"role": "user", "content": pdf},
		{"role": "user", "content": small},
	})

	if strings.Contains(data, "_omniroute_image_ref") {
		t.Fatalf("a non-image oversize value was compacted: %s", data)
	}
	if !strings.Contains(data, strings.Repeat("z", constants.MaxMessageContentLen)) {
		t.Errorf("ordinary text lost its truncation: %s", data)
	}
	if !strings.Contains(data, small) {
		t.Errorf("small inline image was altered: %s", data)
	}
}

// TestStoredDetailMasksCredentialBesideImage pins the order: the credential mask
// still runs, and compaction never resurrects the bytes it removed.
func TestStoredDetailMasksCredentialBesideImage(t *testing.T) {
	b64 := syntheticImageBase64(constants.MaxMessageContentLen + 2000)
	data := storedDetailData(t, []map[string]any{{
		"role":    "user",
		"content": "Authorization: " + pastedKey,
	}, {
		"role": "user",
		"content": []any{
			map[string]any{"type": "image_url", "image_url": map[string]any{
				"url": "data:" + testImageMime + ";base64," + b64,
			}},
		},
	}})

	if strings.Contains(data, pastedKey) {
		t.Fatalf("stored detail kept the pasted credential in the clear: %s", data)
	}
	if !strings.Contains(data, "[REDACTED]") {
		t.Errorf("stored detail carries no mask where the credential was: %s", data)
	}
	if !strings.Contains(data, "_omniroute_image_ref") {
		t.Errorf("stored detail lost the image reference: %s", data)
	}
	var row map[string]any
	if err := json.Unmarshal([]byte(data), &row); err != nil {
		t.Fatalf("stored detail is not JSON: %v", err)
	}
	if storedPayloadLeaksBase64(t, row, b64) {
		t.Errorf("stored detail retained raw base64 image bytes: %s", data)
	}
}
