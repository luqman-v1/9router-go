package media

import (
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/providers"
)

// The image answer must carry the usage the upstream reported: an `usage`
// member mirroring the upstream object (same member names, details included)
// plus the X-Usage-* headers and Access-Control-Expose-Headers that let a
// browser client read them (upstream decolua/9router#c430752d).
func TestHandleImages_Codex_ReturnsUsageToClient(t *testing.T) {
	const usage = `{"input_tokens":120,"output_tokens":45,"total_tokens":165,"input_tokens_details":{"cached_tokens":30},"output_tokens_details":{"reasoning_tokens":12}}`
	up := newCodexImageUpstream(t, codexImageStream("aW1hZ2U=", usage), http.StatusOK)
	overrideCodexProvider(t, providers.ProviderConfig{
		BaseURL:    up.server.URL + "/backend-api/codex/responses",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	})
	handler, _ := newCodexImageHandler(t)

	req := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(`{"model":"codex/gpt-5.6-sol-image","prompt":"a red fox"}`))
	rec := httptest.NewRecorder()
	handler.HandleImages(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var served map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &served); err != nil {
		t.Fatalf("parse response: %v", err)
	}
	servedUsage, ok := served["usage"].(map[string]any)
	if !ok {
		t.Fatalf("response carries no usage member: %s", rec.Body.String())
	}
	// The reported object is echoed as the upstream spelled it, details and all.
	if servedUsage["input_tokens"] != float64(120) || servedUsage["output_tokens"] != float64(45) {
		t.Errorf("usage = %v, want the reported input/output counts", servedUsage)
	}
	if details, _ := servedUsage["input_tokens_details"].(map[string]any); details == nil || details["cached_tokens"] != float64(30) {
		t.Errorf("usage details dropped: %v", servedUsage)
	}
	for header, want := range map[string]string{
		"X-Usage-Prompt-Tokens":     "120",
		"X-Usage-Completion-Tokens": "45",
		"X-Usage-Total-Tokens":      "165",
	} {
		if got := rec.Header().Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
	if exposed := rec.Header().Get("Access-Control-Expose-Headers"); !strings.Contains(exposed, "X-Usage-Total-Tokens") {
		t.Errorf("Access-Control-Expose-Headers = %q, want the X-Usage-* names", exposed)
	}
}

// The native Images edits path answers the same shape (upstream's
// nativeImageEdit branch carries usage identically).
func TestHandleImages_Codex_NativeEditReturnsUsageToClient(t *testing.T) {
	const image = `{"created":123,"data":[{"b64_json":"ZWRpdGVk"}],"usage":{"prompt_tokens":18,"completion_tokens":7,"total_tokens":25}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(image))
	}))
	defer server.Close()

	overrideCodexProvider(t, providers.ProviderConfig{
		BaseURL:    server.URL + "/backend-api/codex/responses",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	})
	handler, _ := newCodexImageHandler(t)

	req := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(
		`{"model":"codex/gpt-image-2.5","prompt":"make it blue","image":"data:image/png;base64,cmVm"}`))
	rec := httptest.NewRecorder()
	handler.HandleImages(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var served map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &served); err != nil {
		t.Fatalf("parse response: %v", err)
	}
	servedUsage, ok := served["usage"].(map[string]any)
	if !ok {
		t.Fatalf("native edit carries no usage member: %s", rec.Body.String())
	}
	if servedUsage["total_tokens"] != float64(25) {
		t.Errorf("usage = %v, want total_tokens 25", servedUsage)
	}
	if got := rec.Header().Get("X-Usage-Total-Tokens"); got != "25" {
		t.Errorf("X-Usage-Total-Tokens = %q, want 25", got)
	}
}

// A turn the upstream never billed must keep the old response shape: no usage
// member, no usage headers.
func TestHandleImages_Codex_NoUsageKeepsTheOldShape(t *testing.T) {
	const stream = "event: response.output_item.done\n" +
		"data: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"image_generation_call\",\"result\":\"aW1hZ2U=\"}}\n\n"
	up := newCodexImageUpstream(t, stream, http.StatusOK)
	overrideCodexProvider(t, providers.ProviderConfig{
		BaseURL:    up.server.URL + "/backend-api/codex/responses",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	})
	handler, _ := newCodexImageHandler(t)

	req := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(`{"model":"codex/gpt-5.6-sol-image","prompt":"a red fox"}`))
	rec := httptest.NewRecorder()
	handler.HandleImages(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "usage") {
		t.Errorf("an unbilled turn must not carry a usage member: %s", rec.Body.String())
	}
	for _, header := range []string{"X-Usage-Prompt-Tokens", "X-Usage-Completion-Tokens", "X-Usage-Total-Tokens", "Access-Control-Expose-Headers"} {
		if rec.Header().Get(header) != "" {
			t.Errorf("%s set on an unbilled turn: %q", header, rec.Header().Get(header))
		}
	}
}
