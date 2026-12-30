package executor

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func envelopeResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}
}

// The plan gateway reports drain conditions inside a 200 envelope instead of
// failing the request. Each one has to reach the shared classifier as the
// status it already understands, otherwise a drained or gated connection stays
// eligible and keeps swallowing requests.
func TestZcodeEnvelopeError_mapsDrainCodesToAccountScopedStatuses(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want int
	}{
		{"quota exhausted 1005", `{"code":1005,"msg":"exceed quota limit","logid":"x"}`, http.StatusTooManyRequests},
		{"grant spent 1113", `{"code":1113,"msg":"Insufficient balance or no resource package"}`, http.StatusTooManyRequests},
		{"model concurrency 3009", `{"code":3009,"msg":"model concurrency limit exceeded"}`, http.StatusTooManyRequests},
		{"account concurrency 3008", `{"code":3008,"msg":"user concurrency limit exceeded"}`, http.StatusTooManyRequests},
		{"identity gate 3012", `{"code":3012,"msg":"request has been blocked due to unusual activity."}`, http.StatusForbidden},
	} {
		_, status, isErr := zcodeEnvelopeError(envelopeResponse(http.StatusOK, tc.body))
		if !isErr {
			t.Errorf("%s: envelope not detected as an error", tc.name)
			continue
		}
		if status != tc.want {
			t.Errorf("%s: status = %d, want %d", tc.name, status, tc.want)
		}
	}
}

// A real completion and a concurrency code that the retry path consumes must
// both pass through with their body intact.
func TestZcodeEnvelopeError_passesThroughRealResponses(t *testing.T) {
	body := `{"id":"msg_1","type":"message","content":[{"type":"text","text":"PONG"}]}`
	buffered, status, isErr := zcodeEnvelopeError(envelopeResponse(http.StatusOK, body))
	if isErr {
		t.Fatalf("a real completion was reported as an error (status %d)", status)
	}
	if string(buffered) != body {
		t.Errorf("body not preserved: %q", buffered)
	}

	buffered, _, isErr = zcodeEnvelopeError(envelopeResponse(http.StatusTooManyRequests,
		`{"code":3009,"msg":"model concurrency limit exceeded"}`))
	if !isErr {
		t.Error("a 429 must stay an error for the caller")
	}
	if len(buffered) == 0 {
		t.Error("429 body was dropped")
	}
}

// The plan gateway answers a request it chose not to dispatch with a bare
// ACK: HTTP 200, code 0, an empty msg and a log id, but no message content.
// It must reach the fallback layer as a 502 with a client-readable message,
// not a translated empty chat.completion ("first choice carries no content").
func TestZcodeEnvelopeError_reportsBareAckAsUpstreamFailure(t *testing.T) {
	ack := `{"code":0,"msg":"","logid":"20261127164602aaf9208f5089c6fe9ba4"}`
	buffered, status, isErr := zcodeEnvelopeError(envelopeResponse(http.StatusOK, ack))
	if !isErr {
		t.Fatal("bare ACK was not reported as an error")
	}
	if status != http.StatusBadGateway {
		t.Errorf("status = %d, want 502", status)
	}
	if !zcodeIsBareAck(buffered) {
		t.Errorf("buffered body %q was not recognised as a bare ACK", buffered)
	}

	rendered := zcodeAckErrorBody(buffered)
	var parsed struct {
		Error struct {
			Message string `json:"message"`
			Code    int    `json:"code"`
		} `json:"error"`
		UpstreamBody struct {
			LogID string `json:"logid"`
		} `json:"upstream_body"`
	}
	if err := json.Unmarshal(rendered, &parsed); err != nil {
		t.Fatalf("rendered error body is not JSON: %v (%s)", err, rendered)
	}
	if parsed.Error.Code != http.StatusBadGateway {
		t.Errorf("error.code = %d, want 502", parsed.Error.Code)
	}
	if !strings.Contains(parsed.Error.Message, "without returning a completion") {
		t.Errorf("error.message = %q, want an explicit no-completion reason", parsed.Error.Message)
	}
	if parsed.UpstreamBody.LogID == "" {
		t.Error("rendered error dropped the upstream log id")
	}
}

// Only the narrow ACK shape qualifies: a real Claude completion, a gateway
// error envelope and a success with content must all pass through untouched.
func TestZcodeIsBareAck_excludesRealResponses(t *testing.T) {
	for _, body := range []string{
		`{"id":"msg_1","type":"message","content":[{"type":"text","text":"PONG"}]}`,
		`{"code":1005,"msg":"exceed quota limit","logid":"x"}`,
		`{"code":0,"msg":"success","logid":"x","data":{"answer":"hi"}}`,
		`{"code":0,"msg":"","logid":"x","content":[{"type":"text","text":"hi"}]}`,
		`{"code":0,"msg":""}`,
		`not json`,
	} {
		if zcodeIsBareAck([]byte(body)) {
			t.Errorf("real response misclassified as a bare ACK: %s", body)
		}
	}
	if !zcodeIsBareAck([]byte(`{"code":"0","msg":"","logid":"x"}`)) {
		t.Error("string-shaped code 0 must also be recognised as a bare ACK")
	}
}

// The plan gateway silently acknowledges model requests carrying a pinned
// x-zcode-app-version from an older client (a default pinned to "3.16.3"
// turned every completion into an empty envelope), so the version sent must
// be the current shipped client's. ZCode 4.2.1's bundle builds
// X-ZCode-App-Version from its package version and "User-Agent: ZCode/<v>"
// (buildZCodeSourceHeadersFromContext); that pair dispatches normally
// including on glm-5.4, while "unknown" is refused 405 / code 3012 for
// glm-5.4 (measured live 2026-12-19: either half of the 4.2.1 identity —
// system blocks or headers — alone still 3012s).
func TestZcodePlanRequestHeadersArePinnedToCurrentClient(t *testing.T) {
	t.Setenv("ZCODE_IDENTITY_OS_VERSION", "")
	if zcodeAppVersion != "4.2.1" {
		t.Fatalf("zcodeAppVersion = %q, want 4.2.1", zcodeAppVersion)
	}
	if got := zcodeAppVer(); got != "4.2.1" {
		t.Fatalf("zcodeAppVer() = %q, want 4.2.1", got)
	}
	if got := zcodeSDKUserAgent(); got != "ZCode/4.2.1" {
		t.Fatalf("zcodeSDKUserAgent() = %q, want ZCode/4.2.1", got)
	}
	h := zcodeLLMHeaders("s", "r", "tr", "q", "dev-mid-1")
	if got := h["x-zcode-app-version"]; got != "4.2.1" {
		t.Fatalf("x-zcode-app-version = %q, want 4.2.1", got)
	}
	if got := h["user-agent"]; got != "ZCode/4.2.1" {
		t.Fatalf("user-agent = %q, want ZCode/4.2.1", got)
	}
	if got := h["x-device-mid"]; got != "dev-mid-1" {
		t.Fatalf("x-device-mid = %q, want dev-mid-1", got)
	}
	// The shipped client sends X-Os-Version only when its context carries
	// one; a literal "unknown" is a value no client emits.
	if _, ok := h["x-os-version"]; ok {
		t.Fatalf("x-os-version = %q, want absent without an env override", h["x-os-version"])
	}
}

func TestZcodePlatformAndOSCategoryMapping(t *testing.T) {
	tests := []struct {
		goos     string
		goarch   string
		platform string
		category string
	}{
		{"windows", "amd64", "win32-x64", "windows"},
		{"windows", "386", "win32-ia32", "windows"},
		{"darwin", "arm64", "darwin-arm64", "macos"},
		{"darwin", "amd64", "darwin-x64", "macos"},
		{"linux", "amd64", "linux-x64", "linux"},
	}
	for _, tt := range tests {
		if got := zcodePlatformFor(tt.goos, tt.goarch); got != tt.platform {
			t.Errorf("zcodePlatformFor(%q, %q) = %q, want %q", tt.goos, tt.goarch, got, tt.platform)
		}
		if got := zcodeOSCategoryFor(tt.goos); got != tt.category {
			t.Errorf("zcodeOSCategoryFor(%q) = %q, want %q", tt.goos, got, tt.category)
		}
	}
}
