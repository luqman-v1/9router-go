package guardrails

import (
	"context"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/models"
)

const restoreSession = "sess-reversible-1"

func expectPlaceholder(kind, value string) string {
	return valuePlaceholder(kind, value)
}

func runMaskingInbound(t *testing.T, body string) string {
	t.Helper()
	return runMaskingInboundWith(t, body, "", restoreSession)
}

func runMaskingInboundWith(t *testing.T, body, apiKeyID, sessionID string) string {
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
	if sessionID != "" {
		req.Header.Set("X-Session-Id", sessionID)
	}
	if apiKeyID != "" {
		ctx := context.WithValue(req.Context(), middleware.ApiKeyContextKey, &models.APIKey{ID: apiKeyID})
		req = req.WithContext(ctx)
	}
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

func toolCallArgsFrame(args string) string {
	return `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call-1","type":"function","function":{"name":"echo_text","arguments":"` + args + `"}}]}}]}` + "\n\n"
}

func joinedToolCallArgs(t *testing.T, body string) string {
	t.Helper()
	var joined strings.Builder
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var frame struct {
			Choices []struct {
				Delta struct {
					ToolCalls []struct {
						Function struct {
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &frame); err != nil {
			t.Fatalf("stream frame did not decode: %v (%s)", err, line)
		}
		for _, c := range frame.Choices {
			for _, tc := range c.Delta.ToolCalls {
				joined.WriteString(tc.Function.Arguments)
			}
		}
	}
	return joined.String()
}

func TestReversibleMaskRestoreStreamedToolCallArguments(t *testing.T) {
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
	out.Write([]byte(toolCallArgsFrame(`{\"text\":\"USER=` + placeholder[:cut])))
	out.Write([]byte(toolCallArgsFrame(placeholder[cut:] + `\"}`)))
	out.Close()

	got := joinedToolCallArgs(t, rec.Body.String())
	if got != `{"text":"USER=root"}` {
		t.Fatalf("restored original missing from streamed tool-call arguments: %q", got)
	}
	if strings.Contains(got, placeholder) {
		t.Fatalf("placeholder survived in streamed tool-call arguments: %q", got)
	}
}

func TestReversibleMaskRestoreStreamedToolCallArgumentsStayInTheSession(t *testing.T) {
	placeholder := expectPlaceholder("user", "root")
	runMaskingInbound(t, `{"model":"claude-sonnet","messages":[{"role":"user","content":"login as root now"}]}`)

	rec := httptest.NewRecorder()
	ctx := handlerutil.WithSessionID(context.Background(), "sess-other")
	ctx = WithPolicy(ctx, &Policy{Engine: restoreEngine()})
	out := ApplyOutbound(ctx, rec, FormatOpenAI)
	if out == nil {
		t.Fatal("no outbound tap for an enabled policy")
	}
	out.Write([]byte(toolCallArgsFrame(`{\"text\":\"USER=` + placeholder + `\"}`)))
	out.Close()

	got := joinedToolCallArgs(t, rec.Body.String())
	if !strings.Contains(got, placeholder) {
		t.Fatalf("placeholder restored for a different session in tool-call arguments: %q", got)
	}
}

func TestReversibleMaskRestoreStreamedContentAndToolCallArguments(t *testing.T) {
	rootPh := expectPlaceholder("user", "root")
	adminPh := expectPlaceholder("user", "admin")
	runMaskingInbound(t, `{"model":"claude-sonnet","messages":[{"role":"user","content":"login as root and admin now"}]}`)

	rec := httptest.NewRecorder()
	ctx := handlerutil.WithSessionID(context.Background(), restoreSession)
	ctx = WithPolicy(ctx, &Policy{Engine: restoreEngine()})
	out := ApplyOutbound(ctx, rec, FormatOpenAI)
	if out == nil {
		t.Fatal("no outbound tap for an enabled policy")
	}
	frame := `data: {"choices":[{"delta":{"content":"hi ` + rootPh + `","tool_calls":[{"index":0,"id":"call-1","type":"function","function":{"name":"echo_text","arguments":"{\"text\":\"` + adminPh + `\"}"}}]}}]}` + "\n\n"
	out.Write([]byte(frame))
	out.Close()

	var content strings.Builder
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var decoded struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &decoded); err != nil {
			t.Fatalf("stream frame did not decode: %v (%s)", err, line)
		}
		for _, c := range decoded.Choices {
			content.WriteString(c.Delta.Content)
		}
	}
	if got := content.String(); got != "hi root" {
		t.Fatalf("content slot = %q, want %q", got, "hi root")
	}
	if got := joinedToolCallArgs(t, rec.Body.String()); got != `{"text":"admin"}` {
		t.Fatalf("tool-call arguments slot = %q, want %q", got, `{"text":"admin"}`)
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

func TestReversibleMaskRestoreFallsBackToAPIKeyWithoutSessionHeader(t *testing.T) {
	placeholder := expectPlaceholder("user", "root")
	const keyID = "key-fallback-1"

	seen := runMaskingInboundWith(t, `{"model":"claude-sonnet","messages":[{"role":"user","content":"login as root now"}]}`, keyID, "")
	if !strings.Contains(seen, placeholder) {
		t.Fatalf("inbound mask did not write placeholder %s; body: %s", placeholder, seen)
	}

	ctx := WithPolicy(context.Background(), &Policy{
		Engine: restoreEngine(),
		Target: Target{APIKeyID: keyID},
	})

	reply := []byte(`{"choices":[{"message":{"content":"hello ` + placeholder + ` and bye"}}]}`)
	buffered, _ := ApplyBuffered(ctx, reply)
	if !strings.Contains(string(buffered), "hello root and bye") {
		t.Fatalf("buffered reply did not restore using API key scope: %s", buffered)
	}

	rec := httptest.NewRecorder()
	out := ApplyOutbound(ctx, rec, FormatOpenAI)
	if out == nil {
		t.Fatal("no outbound tap for an enabled policy")
	}
	cut := 5
	out.Write([]byte(toolCallArgsFrame(`{\"text\":\"USER=` + placeholder[:cut])))
	out.Write([]byte(toolCallArgsFrame(placeholder[cut:] + `\"}`)))
	out.Close()

	if got := joinedToolCallArgs(t, rec.Body.String()); got != `{"text":"USER=root"}` {
		t.Fatalf("streamed tool-call arguments did not restore using API key scope: %q", got)
	}
}

func TestReversibleMaskRestoreIsolatesAPIKeys(t *testing.T) {
	placeholder := expectPlaceholder("user", "root")
	runMaskingInboundWith(t, `{"model":"claude-sonnet","messages":[{"role":"user","content":"login as root now"}]}`, "key-iso-a", "")
	reply := []byte(`{"choices":[{"message":{"content":"hello ` + placeholder + `"}}]}`)

	otherKeyCtx := WithPolicy(context.Background(), &Policy{
		Engine: restoreEngine(),
		Target: Target{APIKeyID: "key-iso-b"},
	})
	out, _ := ApplyBuffered(otherKeyCtx, reply)
	if !strings.Contains(string(out), placeholder) {
		t.Fatalf("placeholder restored for a different API key: %s", out)
	}

	keylessCtx := WithPolicy(context.Background(), &Policy{Engine: restoreEngine()})
	out, _ = ApplyBuffered(keylessCtx, reply)
	if !strings.Contains(string(out), placeholder) {
		t.Fatalf("placeholder restored for a keyless caller: %s", out)
	}
}

func TestReversibleMaskRestoreIsolatesKeysSharingSessionHeader(t *testing.T) {
	placeholder := expectPlaceholder("user", "root")
	runMaskingInboundWith(t, `{"model":"claude-sonnet","messages":[{"role":"user","content":"login as root now"}]}`, "key-shared-a", "sess-shared")
	reply := []byte(`{"choices":[{"message":{"content":"hello ` + placeholder + `"}}]}`)

	sameKeyCtx := handlerutil.WithSessionID(context.Background(), "sess-shared")
	sameKeyCtx = WithPolicy(sameKeyCtx, &Policy{
		Engine: restoreEngine(),
		Target: Target{APIKeyID: "key-shared-a"},
	})
	out, _ := ApplyBuffered(sameKeyCtx, reply)
	if !strings.Contains(string(out), "hello root") {
		t.Fatalf("same key + same session did not restore: %s", out)
	}

	otherKeyCtx := handlerutil.WithSessionID(context.Background(), "sess-shared")
	otherKeyCtx = WithPolicy(otherKeyCtx, &Policy{
		Engine: restoreEngine(),
		Target: Target{APIKeyID: "key-shared-b"},
	})
	out, _ = ApplyBuffered(otherKeyCtx, reply)
	if !strings.Contains(string(out), placeholder) {
		t.Fatalf("placeholder leaked across API keys with the same session header: %s", out)
	}

	noSessionSameKeyCtx := WithPolicy(context.Background(), &Policy{
		Engine: restoreEngine(),
		Target: Target{APIKeyID: "key-shared-a"},
	})
	out, _ = ApplyBuffered(noSessionSameKeyCtx, reply)
	if !strings.Contains(string(out), placeholder) {
		t.Fatalf("session-scoped placeholder leaked to sessionless request on same key: %s", out)
	}
}

func TestReversibleMaskRestoreKeylessWithoutSessionRecordsNothing(t *testing.T) {
	placeholder := expectPlaceholder("user", "root")
	seen := runMaskingInboundWith(t, `{"model":"claude-sonnet","messages":[{"role":"user","content":"login as root now"}]}`, "", "")
	if !strings.Contains(seen, placeholder) {
		t.Fatalf("inbound mask did not write placeholder %s; body: %s", placeholder, seen)
	}
	reply := []byte(`{"choices":[{"message":{"content":"hello ` + placeholder + `"}}]}`)
	out, _ := ApplyBuffered(WithPolicy(context.Background(), &Policy{Engine: restoreEngine()}), reply)
	if !strings.Contains(string(out), placeholder) {
		t.Fatalf("keyless sessionless request restored placeholder: %s", out)
	}
}
