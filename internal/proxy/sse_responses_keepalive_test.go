package proxy

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// keepaliveFrames returns the `data:` payloads of every complete SSE event in out.
func keepaliveFrames(t *testing.T, out string) []string {
	t.Helper()
	var frames []string
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if strings.HasPrefix(line, "data:") {
			frames = append(frames, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan: %v", err)
	}
	return frames
}

// keepaliveEvent is the subset of a `response.in_progress` event a strict
// Responses decoder validates.
type keepaliveEvent struct {
	Type     string `json:"type"`
	Response struct {
		ID        string `json:"id"`
		Object    string `json:"object"`
		CreatedAt int64  `json:"created_at"`
		Status    string `json:"status"`
		Model     string `json:"model"`
		Output    []any  `json:"output"`
	} `json:"response"`
}

// lastKeepalive decodes the final `response.in_progress` event in out.
func lastKeepalive(t *testing.T, out string) keepaliveEvent {
	t.Helper()
	frames := keepaliveFrames(t, out)
	for i := len(frames) - 1; i >= 0; i-- {
		var ev keepaliveEvent
		if err := json.Unmarshal([]byte(frames[i]), &ev); err != nil {
			t.Fatalf("frame %d is not one JSON object: %v (%q)", i, err, frames[i])
		}
		if ev.Type == "response.in_progress" {
			return ev
		}
	}
	t.Fatalf("no response.in_progress keep-alive in %q", out)
	return keepaliveEvent{}
}

// A /v1/responses client gets its keep-alive in the Responses dialect: a
// complete `response.in_progress` event, never the ": keep-alive\n\n" comment
// every Chat lane sends. Once the real `response.created` has been written
// downstream the frame reuses that identity (OmniRoute 332e93b95
// responsesKeepaliveFrame.ts, prior art — not decolua parity).
func TestHeartbeatWriterResponsesInProgress_UsesRealIdentityAfterCreated(t *testing.T) {
	rec := &mockResponseWriter{}
	hw := NewHeartbeatWriterResponses(context.Background(), rec, 20*time.Millisecond)
	defer hw.Close()

	created := "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":1,\"response\":{\"id\":\"resp_real\",\"object\":\"response\",\"created_at\":1700000000,\"status\":\"in_progress\",\"model\":\"m1\"}}\n\n"
	if _, err := hw.Write([]byte(created)); err != nil {
		t.Fatalf("Write: %v", err)
	}

	time.Sleep(70 * time.Millisecond)

	out := rec.String()
	if strings.Contains(out, ": keep-alive") {
		t.Errorf("Responses keep-alive must not be a comment frame, got %q", out)
	}
	ev := lastKeepalive(t, out)
	if ev.Response.ID != "resp_real" || ev.Response.CreatedAt != 1700000000 || ev.Response.Model != "m1" {
		t.Errorf("keep-alive did not reuse the real identity: %+v", ev.Response)
	}
	if ev.Response.Status != "in_progress" || ev.Response.Object != "response" || ev.Response.Output == nil {
		t.Errorf("keep-alive is not a complete Response object: %+v", ev.Response)
	}
}

// Before any identity exists the frame still has to decode: strict clients
// validate `response.id` as a string and abort on the first bad frame.
func TestHeartbeatWriterResponsesInProgress_SyntheticIdentityBeforeCreated(t *testing.T) {
	rec := &mockResponseWriter{}
	hw := NewHeartbeatWriterResponses(context.Background(), rec, 20*time.Millisecond)
	defer hw.Close()

	time.Sleep(60 * time.Millisecond)

	ev := lastKeepalive(t, rec.String())
	if ev.Response.ID == "" || ev.Response.Model == "" || ev.Response.CreatedAt == 0 {
		t.Errorf("synthetic keep-alive is missing identity fields: %+v", ev.Response)
	}
	if ev.Response.Status != "in_progress" {
		t.Errorf("synthetic keep-alive status = %q, want in_progress", ev.Response.Status)
	}
}

// The identity may only be taken from a whole frame: half an event on the wire
// is not an identity.
func TestHeartbeatWriterResponsesInProgress_IgnoresPartialFrame(t *testing.T) {
	rec := &mockResponseWriter{}
	hw := NewHeartbeatWriterResponses(context.Background(), rec, 20*time.Millisecond)
	defer hw.Close()

	if _, err := hw.Write([]byte("event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_half")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	time.Sleep(60 * time.Millisecond)

	// The partial line is still in the writer's tail, so the keep-alive must
	// carry the synthetic identity rather than "resp_half".
	if ev := lastKeepalive(t, rec.String()); strings.Contains(ev.Response.ID, "resp_half") {
		t.Errorf("keep-alive reused an identity from a partial frame: %+v", ev.Response)
	}
}

// Every other lane keeps the comment heartbeat.
func TestHeartbeatWriterDefault_KeepsCommentFrame(t *testing.T) {
	rec := &mockResponseWriter{}
	hw := NewHeartbeatWriter(context.Background(), rec, 20*time.Millisecond)
	defer hw.Close()

	if _, err := hw.Write([]byte("event: response.created\ndata: {\"type\":\"response.created\"}\n\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}

	time.Sleep(60 * time.Millisecond)

	if out := rec.String(); !strings.Contains(out, ": keep-alive\n\n") {
		t.Errorf("default heartbeat changed, got %q", out)
	}
}

// The writer already exists on the lanes that commit the 200 through it, so the
// Responses shape is installed on it rather than built beside it.
func TestNewHeartbeatWriterResponsesFor_InstallsOnExistingWriter(t *testing.T) {
	rec := &mockResponseWriter{}
	hw := NewHeartbeatWriter(context.Background(), rec, 20*time.Millisecond)
	defer hw.Close()
	NewHeartbeatWriterResponsesFor(hw)

	time.Sleep(60 * time.Millisecond)

	if out := rec.String(); strings.Contains(out, ": keep-alive") {
		t.Errorf("installed Responses keep-alive still sent a comment, got %q", out)
	}
	lastKeepalive(t, rec.String())
}

var _ http.ResponseWriter = (*mockResponseWriter)(nil)
