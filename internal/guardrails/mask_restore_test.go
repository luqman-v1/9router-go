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

func expectPlaceholder(kind, value string) string {
	sum := sha256.Sum256([]byte(value))
	return PlaceholderPrefix + normaliseKind(kind) + "_" + hex.EncodeToString(sum[:4]) + PlaceholderSuffix
}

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

func TestReversibleCustomRegexMaskRoundTrip(t *testing.T) {
	placeholder := expectPlaceholder("user", "root")

	seen := runMaskingInbound(t, `{"model":"claude-sonnet","messages":[{"role":"user","content":"login as root now"}]}`)
	if !strings.Contains(seen, placeholder) {
		t.Fatalf("inbound mask did not write the value-specific placeholder %s; downstream body: %s", placeholder, seen)
	}
	if strings.Contains(seen, "root") || strings.Contains(seen, "_[REDACT_USER]_") {
		t.Fatalf("inbound mask wrote the raw value or the static replacement: %s", seen)
	}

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
	cut := 5
	out.Write([]byte(`data: {"choices":[{"delta":{"content":"hello ` + placeholder[:cut] + `"}}]}` + "\n\n"))
	out.Write([]byte(`data: {"choices":[{"delta":{"content":"` + placeholder[cut:] + ` and bye"}}]}` + "\n\n"))
	out.Close()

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
