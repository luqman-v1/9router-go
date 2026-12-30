package proxy

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/providers"
)

// TestBedrockBodySurvivesForwardReturn pins issue #2811: the response body
// must keep streaming after ForwardBedrock returns. bedrockConnectTimeout
// bounds dialling, not the read — a deferred cancel() fires the moment the
// function returns, while executor/bedrock.go only then starts reading the
// body, and net/http aborts an in-flight body once its request context is
// cancelled. Chunks are written with gaps so the cancel deterministically
// wins the race a single-Write mock would hide.
func TestBedrockBodySurvivesForwardReturn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		for i := 0; i < 3; i++ {
			fmt.Fprintf(w, "chunk%d\n", i)
			if flusher != nil {
				flusher.Flush()
			}
			time.Sleep(50 * time.Millisecond)
		}
	}))
	defer srv.Close()

	cfg := &providers.ProviderConfig{BaseURL: srv.URL, Format: "claude"}
	psd := map[string]any{
		"region":      "us-east-1",
		"accessKeyId": "«redacted:AKIA…»",
	}
	body := []byte(`{"model":"us.anthropic.claude-sonnet-5","messages":[{"role":"user","content":"hi"}]}`)

	resp, err := ForwardBedrock(t.Context(), srv.Client(), cfg, "bedrock", "secret-key-for-test", body, false, psd)
	if err != nil {
		t.Fatalf("ForwardBedrock: %v", err)
	}
	defer resp.Body.Close()

	data, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		t.Fatalf("read body: %v", readErr)
	}
	for _, want := range []string{"chunk0", "chunk1", "chunk2"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("body = %q, missing %q", data, want)
		}
	}
}
