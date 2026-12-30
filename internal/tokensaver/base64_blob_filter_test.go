package tokensaver

import (
	"encoding/json"
	"strings"
	"testing"
)

func bigBase64Blob(chars int) string {
	return strings.Repeat("QUJD", chars/4)
}

// A 40k-char data URI collapses to the marker with the prefix kept.
func TestBase64BlobCollapsesDataURI(t *testing.T) {
	blob := bigBase64Blob(40000)
	in := `{"name":"logo","mime":"image/png","data":"data:image/png;base64,` + blob + `"}`
	got := CompressTextWithCommand(in, "curl -s https://example.com/logo", DefaultRTKConfig())
	if !strings.Contains(got, "data:image/png;base64,… (40000 base64 chars elided)") {
		t.Fatalf("the data-URI prefix was not kept with the marker:\n%s", truncateForMessage(got))
	}
	if strings.Contains(got, blob[:64]) {
		t.Fatal("the base64 run survived the rewrite")
	}
}

// A bare run inside a JSON string collapses without breaking the document.
func TestBase64BlobKeepsJSONParseable(t *testing.T) {
	blob := bigBase64Blob(20000)
	in := `{"ok":true,"thumbnail":"` + blob + `"}`
	got := CompressTextWithCommand(in, "curl -s https://example.com/thumb", DefaultRTKConfig())
	var decoded map[string]any
	if err := json.Unmarshal([]byte(got), &decoded); err != nil {
		t.Fatalf("the rewritten document no longer parses: %v\n%s", err, truncateForMessage(got))
	}
	if s, _ := decoded["thumbnail"].(string); !strings.Contains(s, "base64 chars elided") {
		t.Fatalf("the thumbnail field lost its marker: %v", decoded["thumbnail"])
	}
}

// Short base64 — JWTs, tokens, ids — stays verbatim: the model may need it.
func TestBase64BlobKeepsShortTokens(t *testing.T) {
	jwt := strings.Repeat("eyJhbGciOi", 10) // 100 chars, well under 512
	in := "Authorization: Bearer " + jwt + "\n" + strings.Repeat("filler line\n", 80)
	got := CompressTextWithCommand(in, "cat notes.txt", DefaultRTKConfig())
	if !strings.Contains(got, jwt) {
		t.Fatalf("a short token was rewritten:\n%s", truncateForMessage(got))
	}
	// A 400-char run is still under the threshold.
	run400 := bigBase64Blob(400)
	got2 := CompressTextWithCommand("prefix "+run400+" suffix\n"+strings.Repeat("filler line\n", 80), "cat blob.txt", DefaultRTKConfig())
	if !strings.Contains(got2, run400) {
		t.Fatal("a 400-char run was rewritten although the threshold is 512")
	}
}

// A body with no qualifying run is byte-identical (min-save heuristic).
func TestBase64BlobShortBodyUntouched(t *testing.T) {
	in := "data:image/png;base64," + bigBase64Blob(200)
	if got, _ := collapseBase64Blobs(in); got != in {
		t.Fatalf("a sub-threshold body was rewritten:\nwant %q\ngot  %q", in, got)
	}
}

// Unknown-tool content is never rewritten: only the tool-known and
// command-known lanes carry the rewrite.
func TestBase64BlobLaneDiscipline(t *testing.T) {
	in := "blob: " + bigBase64Blob(4000) + "\n"
	if got := CompressTextWithCommand(in, "", DefaultRTKConfig()); strings.Contains(got, "base64 chars elided") {
		t.Fatalf("content-only lane rewrote the blob:\n%s", truncateForMessage(got))
	}
	if got := compressTextWithTool(in, "bash", DefaultRTKConfig()); !strings.Contains(got, "base64 chars elided") {
		t.Fatalf("the tool-known lane did not collapse the blob:\n%s", truncateForMessage(got))
	}
}

// The per-filter toggle disables the rewrite.
func TestBase64BlobToggleOff(t *testing.T) {
	cfg := DefaultRTKConfig()
	cfg.Filters = map[string]bool{"base64-blob": false}
	in := "blob: " + bigBase64Blob(4000) + "\n"
	if got := compressTextWithTool(in, "bash", cfg); got != in {
		t.Fatalf("rtkFilters[base64-blob]=false did not disable the rewrite:\n%s", truncateForMessage(got))
	}
}
