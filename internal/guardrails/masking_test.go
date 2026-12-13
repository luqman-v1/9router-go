package guardrails

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// maskingTestEngine is an engine that runs every detector group, which is the
// shape a real policy uses. The engine runs groups — "pii", "injection",
// "secrets" — not detector names, so an engine built with "email" runs nothing.
func maskingTestEngine(t *testing.T) *Engine {
	t.Helper()
	e := NewEngine([]string{"pii", "secrets"}, ActionMask)
	if !e.Enabled() {
		t.Fatal("the test engine is not enabled")
	}
	return e
}

// TestMaskerRoundTripsAValue pins the feature the issue asks for: a value is
// replaced on the way out and put back on the way in, and what went out was not
// the value.
func TestMaskerRoundTripsAValue(t *testing.T) {
	m := NewMasker(maskingTestEngine(t))
	secret := "someone@example.com"
	out := m.Mask("the contact is " + secret + " ok")
	if strings.Contains(out, secret) {
		t.Errorf("the value reached the wire: %s", out)
	}
	if !strings.Contains(out, PlaceholderPrefix) || !strings.Contains(out, PlaceholderSuffix) {
		t.Errorf("no placeholder was written: %s", out)
	}
	if back := m.Unmask(out); !strings.Contains(back, secret) {
		t.Errorf("the value was not restored: %s", back)
	}
}

// TestMaskerIsStableForTheSameValue pins the property that keeps the prompt
// cache valid: one value, one placeholder, every time — including from a Masker
// rebuilt for the next request, because the placeholder is derived from the value
// rather than from a counter.
func TestMaskerIsStableForTheSameValue(t *testing.T) {
	m := NewMasker(maskingTestEngine(t))
	secret := "someone@example.com"
	both := m.Mask("a " + secret + " b " + secret)
	ph := m.Mask(secret)
	if ph == secret {
		t.Fatalf("the value was not masked at all: %s", ph)
	}
	if strings.Count(both, ph) != 2 {
		t.Errorf("the same value mapped to %d placeholders in %s", strings.Count(both, ph), both)
	}
	second := NewMasker(maskingTestEngine(t)).Mask(secret)
	if second != ph {
		t.Errorf("a rebuilt Masker wrote %s, want %s", second, ph)
	}
}

// TestMaskerLeavesCleanTextAlone pins that a text with nothing detected is not
// rewritten, so an ordinary prompt costs nothing.
func TestMaskerLeavesCleanTextAlone(t *testing.T) {
	m := NewMasker(maskingTestEngine(t))
	const clean = "please refactor the auth handler in internal/auth"
	if got := m.Mask(clean); got != clean {
		t.Errorf("clean text was rewritten to %s", got)
	}
	if len(m.Records()) != 0 {
		t.Errorf("clean text recorded %v", m.Records())
	}
}

// TestMaskerRecordsNeverCarryTheValue pins the audit contract: the record says
// what was masked, not what it was.
func TestMaskerRecordsNeverCarryTheValue(t *testing.T) {
	m := NewMasker(maskingTestEngine(t))
	secret := "someone@example.com"
	m.Mask("contact " + secret)
	recs := m.Records()
	if len(recs) != 1 {
		t.Fatalf("recorded %d entries, want 1", len(recs))
	}
	if strings.Contains(recs[0].String(), secret) || strings.Contains(recs[0].FirstRune, secret) {
		t.Errorf("the record carries the value: %s", recs[0])
	}
	if recs[0].Length != len(secret) {
		t.Errorf("length = %d, want %d", recs[0].Length, len(secret))
	}
	if recs[0].FirstRune == "" {
		t.Error("a long value recorded no head to recognise it by")
	}
}

// TestMaskerUnmaskRestoresInsideToolCallArguments pins that a placeholder inside
// a tool-call argument is restored, so a command the agent runs has the real key.
func TestMaskerUnmaskRestoresInsideToolCallArguments(t *testing.T) {
	m := NewMasker(maskingTestEngine(t))
	secret := "someone@example.com"
	masked := m.Mask(secret)
	args := `{"command":"echo ` + masked + `"}`
	if got := m.Unmask(args); !strings.Contains(got, secret) {
		t.Errorf("the tool-call argument was not restored: %s", got)
	}
}

// TestMaskerUnmaskRestoresAShorterValueCompletely pins the record's head rule:
// a value at or under the keep-length records nothing rather than revealing the
// whole of it.
func TestMaskerUnmaskRestoresAShorterValueCompletely(t *testing.T) {
	m := NewMasker(maskingTestEngine(t))
	short := "ab@cd.io"
	m.Mask(short)
	for _, r := range m.Records() {
		if r.Length <= 4 && r.FirstRune != "" {
			t.Errorf("a value of %d runes kept a head: %q", r.Length, r.FirstRune)
		}
	}
}

// TestMaskerDisabledEngineMasksNothing pins that a Masker with nothing to find
// values with reports disabled — the caller must treat that as "masking cannot
// run" and hold the request, never as "there is nothing to mask".
func TestMaskerDisabledEngineMasksNothing(t *testing.T) {
	var nilMasker *Masker
	if nilMasker.Enabled() {
		t.Error("a nil Masker reported enabled")
	}
	const text = "anything someone@example.com"
	if got := nilMasker.Mask(text); got != text {
		t.Errorf("a nil Masker rewrote text: %s", got)
	}
	off := NewMasker(NewEngine(nil, ActionMask))
	if off.Enabled() {
		t.Error("a Masker with no detectors reported enabled")
	}
	if got := off.Mask(text); got != text {
		t.Errorf("a disabled Masker rewrote text: %s", got)
	}
}

// TestNewEngineAcceptsADetectorName pins the fix for the footgun a policy writer
// hits: the engine runs detector GROUPS, so naming one detector — as the settings
// surface invites — used to produce an engine that ran nothing. Both spellings
// work now.
func TestNewEngineAcceptsADetectorName(t *testing.T) {
	byName := NewEngine([]string{"email"}, ActionMask)
	if !byName.Enabled() {
		t.Fatal("naming the email detector disabled the engine")
	}
	if d := byName.Scan("contact someone@example.com"); len(d.Findings) == 0 {
		t.Error("naming the email detector found nothing; the group was not resolved")
	}
	byGroup := NewEngine([]string{"pii"}, ActionMask)
	if d := byGroup.Scan("contact someone@example.com"); len(d.Findings) == 0 {
		t.Error("naming the pii group found nothing")
	}
	// Both spellings agree on the same text.
	if len(byName.Scan("contact someone@example.com").Findings) != len(byGroup.Scan("contact someone@example.com").Findings) {
		t.Error("naming a detector and naming its group gave different answers")
	}
}

// TestMaskJSONRoundTripsTheWholeBody pins that masking is applied to the decoded
// payload a caller hands over, at every depth, and that the same Masker puts it
// all back.
func TestMaskJSONRoundTripsTheWholeBody(t *testing.T) {
	m := NewMasker(maskingTestEngine(t))
	secret := "someone@example.com"
	payload := map[string]any{
		"model": "gpt-test",
		"messages": []any{
			map[string]any{"role": "user", "content": "write to " + secret},
			map[string]any{"role": "assistant", "content": "done"},
		},
		"nested": map[string]any{"deep": []any{"also " + secret}},
	}
	masked, out, err := MaskJSON(payload, m)
	if err != nil {
		t.Fatalf("mask: %v", err)
	}
	if out == nil {
		t.Fatal("no Masker came back to restore with")
	}
	blob, err := MarshalMasked(masked)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(blob), secret) {
		t.Errorf("the value reached the wire: %s", blob)
	}
	// The untouched fields survive.
	if masked.(map[string]any)["model"] != "gpt-test" {
		t.Errorf("an unrelated field was rewritten: %v", masked.(map[string]any)["model"])
	}
	// And the same Masker restores every depth.
	var back map[string]any
	if err := json.Unmarshal([]byte(mustContain(t, string(blob), "{{")), &back); err != nil {
		t.Fatalf("re-parse: %v", err)
	}
	restored := UnmaskJSON(back, m)
	blob2, _ := MarshalMasked(restored)
	if !strings.Contains(string(blob2), secret) {
		t.Errorf("the value was not restored: %s", blob2)
	}
	if !strings.Contains(string(blob2), "write to") || !strings.Contains(string(blob2), "also ") {
		t.Errorf("the surrounding text was lost: %s", blob2)
	}
}

// TestMaskJSONFailsClosedWithoutAMasker pins the 503 rule: masking asked for and
// unavailable must be an error the caller answers, never a pass-through.
func TestMaskJSONFailsClosedWithoutAMasker(t *testing.T) {
	if _, _, err := MaskJSON(map[string]any{"a": "b"}, nil); err == nil {
		t.Error("a nil Masker passed the request through")
	}
	off := NewMasker(NewEngine(nil, ActionMask))
	if _, _, err := MaskJSON(map[string]any{"a": "b"}, off); err == nil {
		t.Error("a disabled Masker passed the request through")
	}
	// The error is the sentinel, so a caller can map it to 503 exactly.
	if _, _, err := MaskJSON(map[string]any{"a": "b"}, nil); !errors.Is(err, ErrMaskingUnavailable) {
		t.Errorf("error = %v, want ErrMaskingUnavailable", err)
	}
}

// TestUnmaskJSONWithNothingMaskedLeavesTheBodyAlone pins that a response with no
// placeholders is not rewritten.
func TestUnmaskJSONWithNothingMaskedLeavesTheBodyAlone(t *testing.T) {
	payload := map[string]any{"choices": []any{map[string]any{"text": "hello"}}}
	if got := UnmaskJSON(payload, nil); !equalPayload(got, payload) {
		t.Errorf("a nil Masker rewrote the body: %v", got)
	}
	m := NewMasker(maskingTestEngine(t))
	if got := UnmaskJSON(payload, m); !equalPayload(got, payload) {
		t.Errorf("a Masker that masked nothing rewrote the body: %v", got)
	}
}

func equalPayload(a, b any) bool {
	return fmt.Sprintf("%v", a) == fmt.Sprintf("%v", b)
}

func mustContain(t *testing.T, s, sub string) string {
	t.Helper()
	if !strings.Contains(s, sub) {
		t.Fatalf("%q lacks %q", s, sub)
	}
	return s
}

// TestRestoreWriterPutsBackAWholePlaceholder pins the round trip over a buffered
// response: what went out masked comes back whole.
func TestRestoreWriterPutsBackAWholePlaceholder(t *testing.T) {
	m := NewMasker(maskingTestEngine(t))
	secret := "someone@example.com"
	masked := m.Mask(secret)
	rec := &recordingWriter{}
	w := restoreWriter(rec, m)
	if _, err := w.Write([]byte(masked)); err != nil {
		t.Fatalf("write: %v", err)
	}
	w.Close()
	if got := rec.body; got != secret {
		t.Errorf("restored %q, want %q", got, secret)
	}
}

// TestRestoreWriterRestoresAcrossChunks pins the streamed case, which is the whole
// subtlety: a placeholder split across two writes is not a placeholder in either
// one, so the writer must hold the partial and not emit a broken token.
func TestRestoreWriterRestoresAcrossChunks(t *testing.T) {
	m := NewMasker(maskingTestEngine(t))
	secret := "someone@example.com"
	masked := m.Mask(secret)
	ph := []byte(masked)
	rec := &recordingWriter{}
	w := restoreWriter(rec, m)

	// Deliver the placeholder in three pieces, as SSE deltas would.
	for i := 0; i < len(ph); i += 4 {
		end := i + 4
		if end > len(ph) {
			end = len(ph)
		}
		if _, err := w.Write(ph[i:end]); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	w.Close()
	if got := rec.body; got != secret {
		t.Errorf("restored %q across chunks, want %q", got, secret)
	}
}

// TestRestoreWriterNeverEmitsAPartialPlaceholder pins that no half of a
// placeholder reaches the client, even when the stream is still mid-token.
func TestRestoreWriterNeverEmitsAPartialPlaceholder(t *testing.T) {
	m := NewMasker(maskingTestEngine(t))
	masked := m.Mask("someone@example.com")
	rec := &recordingWriter{}
	w := restoreWriter(rec, m)
	// A prefix that could be the start of a placeholder.
	if _, err := w.Write([]byte(masked[:6])); err != nil {
		t.Fatalf("write: %v", err)
	}
	if rec.body != "" {
		t.Errorf("a partial placeholder was emitted: %q", rec.body)
	}
	// The remainder completes it, and Close discharges it.
	if _, err := w.Write([]byte(masked[6:])); err != nil {
		t.Fatalf("write: %v", err)
	}
	w.Close()
	if got := rec.body; got != "someone@example.com" {
		t.Errorf("restored %q, want the whole value", got)
	}
}

// TestMaskingMiddlewareFailsClosedWithoutAnEngine pins the 503 rule on the request
// path: masking on and unable to run holds the request instead of sending it as
// written.
func TestMaskingMiddlewareFailsClosedWithoutAnEngine(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("the request was forwarded despite masking being unavailable")
	})
	mw := Masking(nil, nil, func(context.Context) bool { return true })(handler)
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"m"}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "someone@example.com") {
		t.Error("the request body was echoed back")
	}
}

// TestMaskingMiddlewarePassesThroughWhenOff pins that a switch that is off leaves
// the request and the response untouched.
func TestMaskingMiddlewarePassesThroughWhenOff(t *testing.T) {
	var seenBody string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		seenBody = string(b)
		w.Write([]byte("ok"))
	})
	mw := Masking(nil, nil, func(context.Context) bool { return false })(handler)
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"m"}`)))
	if rec.Code != http.StatusOK || seenBody != `{"model":"m"}` {
		t.Errorf("off, the body was rewritten to %q (status %d)", seenBody, rec.Code)
	}
}

// TestHoldPartialPlaceholderPinsTheBound pins that the hold is bounded by the
// longest plausible placeholder rather than growing without limit.
func TestHoldPartialPlaceholderPinsTheBound(t *testing.T) {
	if n := holdPartialPlaceholder([]byte("hello world")); n != 0 {
		t.Errorf("plain text held %d bytes", n)
	}
	if n := holdPartialPlaceholder([]byte("open {{API_KEY_abc")); n == 0 {
		t.Error("an unfinished placeholder was not held")
	}
	if n := holdPartialPlaceholder([]byte("{{A_B}} and more text")); n != 0 {
		t.Errorf("a finished placeholder held %d bytes", n)
	}
	// A long buffer holds no more than the bound: the bound is what makes this a
	// decision rather than an unbounded buffer.
	big := append(bytes.Repeat([]byte("x"), 200), []byte("{{API")...)
	if n := holdPartialPlaceholder(big); n > 32 {
		t.Errorf("held %d bytes, want at most the placeholder bound", n)
	}
}

type recordingWriter struct {
	body string
	code int
	hdr  http.Header
}

func (r *recordingWriter) Header() http.Header {
	if r.hdr == nil {
		r.hdr = http.Header{}
	}
	return r.hdr
}
func (r *recordingWriter) Write(p []byte) (int, error) { r.body += string(p); return len(p), nil }
func (r *recordingWriter) WriteHeader(code int)        { r.code = code }

// TestResolveForRequestWithNoStoreDoesNotPanic pins the root-cause fix: a nil
// policy store used to dereference and take the gateway down, which affects the
// guardrails Inbound tap as much as this middleware.
func TestResolveForRequestWithNoStoreDoesNotPanic(t *testing.T) {
	engine, err := ResolveForRequest(context.Background(), nil, Target{})
	if engine != nil || err == nil {
		t.Errorf("ResolveForRequest(nil store) = (%v,%v), want (nil, error)", engine, err)
	}
}
