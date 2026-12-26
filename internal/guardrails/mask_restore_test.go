package guardrails

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/handlerutil"
)

const restoreSession = "sess-reversible-1"

// expectPlaceholder rebuilds the value-specific placeholder the mask writes:
// kind names what was found, the suffix is the first 8 hex chars of the
// value's sha256, so the same value always gets the same placeholder and the
// placeholder carries none of the value.
func expectPlaceholder(kind, value string) string {
	sum := sha256.Sum256([]byte(value))
	return PlaceholderPrefix + normaliseKind(kind) + "_" + hex.EncodeToString(sum[:4]) + PlaceholderSuffix
}

// runMaskingInbound pushes a chat request through the real inbound tap with a
// custom-regex mask policy and a session header, and returns what the
// downstream (the fake upstream) received.
func runMaskingInbound(t *testing.T, body string) string {
	t.Helper()
	store := jsonStore(`{"action":"mask","customPatterns":[{"name":"user","regex":"(root|admin)","replacement":"_[REDACT_USER]_"}]}`)
	var seen string
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("downstream read: %v", err)
		}
		seen = string(b)
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("X-Session-Id", restoreSession)
	Inbound(store, nil, nil)(next).ServeHTTP(httptest.NewRecorder(), req)
	return seen
}

func restoreEngine() *Engine {
	return NewEngineWithCustom(nil, ActionMask, []CustomPattern{
		{Name: "user", Regex: `(root|admin)`, Replacement: "_[REDACT_USER]_"},
	})
}

// TestReversibleCustomRegexMaskRoundTrip masks a custom-regex value inbound,
// feeds ONLY the placeholder to the fake upstream, and requires the reply to
// come back carrying the restored original.
func TestReversibleCustomRegexMaskRoundTrip(t *testing.T) {
	placeholder := expectPlaceholder("user", "root")

	seen := runMaskingInbound(t, `{"model":"claude-sonnet","messages":[{"role":"user","content":"login as root now"}]}`)
	if !strings.Contains(seen, placeholder) {
		t.Fatalf("inbound mask did not write the value-specific placeholder %s; downstream body: %s", placeholder, seen)
	}
	if strings.Contains(seen, "root") || strings.Contains(seen, "_[REDACT_USER]_") {
		t.Fatalf("inbound mask wrote the raw value or the static replacement: %s", seen)
	}

	// The upstream only ever saw the placeholder, so that is all its reply
	// can carry. The outbound tap must hand the agent the original back.
	reply := []byte(`{"choices":[{"message":{"content":"hello ` + placeholder + ` and bye"}}]}`)
	ctx := handlerutil.WithSessionID(context.Background(), restoreSession)
	ctx = WithPolicy(ctx, &Policy{Engine: restoreEngine()})
	out, _ := ApplyBuffered(ctx, reply)
	if !strings.Contains(string(out), "hello root and bye") {
		t.Fatalf("restored original missing from buffered reply: %s", out)
	}
	if strings.Contains(string(out), placeholder) {
		t.Fatalf("placeholder survived the outbound tap: %s", out)
	}
}

// TestReversibleMaskRestoreStreamed covers the SSE path with the placeholder
// split mid-token across two deltas.
func TestReversibleMaskRestoreStreamed(t *testing.T) {
	placeholder := expectPlaceholder("user", "root")
	runMaskingInbound(t, `{"model":"claude-sonnet","messages":[{"role":"user","content":"login as root now"}]}`)

	rec := httptest.NewRecorder()
	ctx := handlerutil.WithSessionID(context.Background(), restoreSession)
	ctx = WithPolicy(ctx, &Policy{Engine: restoreEngine()})
	out := ApplyOutbound(ctx, rec, FormatOpenAI)
	if out == nil {
		t.Fatal("no outbound tap for an enabled policy")
	}
	cut := 5 // "{{USE" | "R_<hash>}}"
	out.Write([]byte(`data: {"choices":[{"delta":{"content":"hello ` + placeholder[:cut] + `"}}]}` + "\n\n"))
	out.Write([]byte(`data: {"choices":[{"delta":{"content":"` + placeholder[cut:] + ` and bye"}}]}` + "\n\n"))
	out.Close()

	// The stream is judged on the text its deltas join into: the restored
	// value lands whole in one delta, the surrounding text may shift to the
	// next one — the same contract the redaction path has.
	var joined strings.Builder
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var frame struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &frame); err != nil {
			t.Fatalf("stream frame did not decode: %v (%s)", err, line)
		}
		for _, c := range frame.Choices {
			joined.WriteString(c.Delta.Content)
		}
	}
	got := joined.String()
	if !strings.Contains(got, "hello root and bye") {
		t.Fatalf("restored original missing from streamed reply: %q", got)
	}
	if strings.Contains(got, placeholder) {
		t.Fatalf("placeholder survived the streamed tap: %q", got)
	}
}

// TestReversibleMaskRestoreStaysInTheSession pins the security invariant: a
// placeholder is only restored for the session it was masked in, and a request
// with no session never restores.
func TestReversibleMaskRestoreStaysInTheSession(t *testing.T) {
	placeholder := expectPlaceholder("user", "root")
	runMaskingInbound(t, `{"model":"claude-sonnet","messages":[{"role":"user","content":"login as root now"}]}`)
	reply := []byte(`{"choices":[{"message":{"content":"hello ` + placeholder + ` and bye"}}]}`)
	engine := restoreEngine()

	other := handlerutil.WithSessionID(context.Background(), "sess-other")
	other = WithPolicy(other, &Policy{Engine: engine})
	out, _ := ApplyBuffered(other, reply)
	if !strings.Contains(string(out), placeholder) {
		t.Fatalf("placeholder was restored for a different session: %s", out)
	}

	noSession := WithPolicy(context.Background(), &Policy{Engine: engine})
	out, _ = ApplyBuffered(noSession, reply)
	if !strings.Contains(string(out), placeholder) {
		t.Fatalf("placeholder was restored without a session: %s", out)
	}
}
