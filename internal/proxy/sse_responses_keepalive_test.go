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

// Before any real identity exists the keep-alive is the comment frame: a
// synthetic id would break openai-node's identity guard.
func TestHeartbeatWriterResponsesInProgress_CommentBeforeCreated(t *testing.T) {
	rec := &mockResponseWriter{}
	hw := NewHeartbeatWriterResponses(context.Background(), rec, 20*time.Millisecond)
	defer hw.Close()

	time.Sleep(60 * time.Millisecond)

	out := rec.String()
	if !strings.Contains(out, ": keep-alive\n\n") {
		t.Errorf("keep-alive before response.created must be the comment frame, got %q", out)
	}
	if strings.Contains(out, "response.in_progress") {
		t.Errorf("keep-alive before response.created must not emit a synthetic event, got %q", out)
	}
}

// A /v1/responses client gets its keep-alive in the Responses dialect once the
// real `response.created` has been written downstream: a complete
// `response.in_progress` event reusing that identity (OmniRoute 332e93b95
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
	ev := lastKeepalive(t, out)
	if ev.Response.ID != "resp_real" || ev.Response.CreatedAt != 1700000000 || ev.Response.Model != "m1" {
		t.Errorf("keep-alive did not reuse the real identity: %+v", ev.Response)
	}
	if ev.Response.Status != "in_progress" || ev.Response.Object != "response" || ev.Response.Output == nil {
		t.Errorf("keep-alive is not a complete Response object: %+v", ev.Response)
	}
}

// The keep-alive's sequence_number continues past the highest observed event,
// so gap-detecting clients never see a duplicate.
func TestHeartbeatWriterResponsesInProgress_SequenceAfterObservedMax(t *testing.T) {
	rec := &mockResponseWriter{}
	hw := NewHeartbeatWriterResponses(context.Background(), rec, 20*time.Millisecond)
	defer hw.Close()

	created := "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":7,\"response\":{\"id\":\"resp_real\",\"object\":\"response\",\"created_at\":1700000000,\"status\":\"in_progress\",\"model\":\"m1\"}}\n\n"
	if _, err := hw.Write([]byte(created)); err != nil {
		t.Fatalf("Write: %v", err)
	}

	time.Sleep(60 * time.Millisecond)

	frames := keepaliveFrames(t, rec.String())
	var seq int64
	for i := len(frames) - 1; i >= 0; i-- {
		var ev struct {
			Type           string `json:"type"`
			SequenceNumber int64  `json:"sequence_number"`
		}
		if err := json.Unmarshal([]byte(frames[i]), &ev); err != nil {
			t.Fatalf("frame %d is not one JSON object: %v (%q)", i, err, frames[i])
		}
		if ev.Type == "response.in_progress" {
			seq = ev.SequenceNumber
			break
		}
	}
	if seq != 8 {
		t.Errorf("keep-alive sequence_number = %d, want 8 (max observed 7 + 1)", seq)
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
	// stay the comment frame rather than splice "resp_half" into an event.
	out := rec.String()
	if strings.Contains(out, "response.in_progress") {
		t.Errorf("keep-alive spliced a partial frame into an event: %q", out)
	}
	if !strings.Contains(out, ": keep-alive\n\n") {
		t.Errorf("keep-alive after a partial frame must be the comment frame, got %q", out)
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
	t.Run("comment before identity", func(t *testing.T) {
		rec := &mockResponseWriter{}
		hw := NewHeartbeatWriter(context.Background(), rec, 20*time.Millisecond)
		defer hw.Close()
		NewHeartbeatWriterResponsesFor(hw)

		time.Sleep(60 * time.Millisecond)

		if out := rec.String(); !strings.Contains(out, ": keep-alive\n\n") {
			t.Errorf("installed keep-alive before identity must be the comment frame, got %q", out)
		}
	})

	t.Run("event after identity", func(t *testing.T) {
		rec := &mockResponseWriter{}
		hw := NewHeartbeatWriter(context.Background(), rec, 20*time.Millisecond)
		defer hw.Close()
		NewHeartbeatWriterResponsesFor(hw)

		created := "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":1,\"response\":{\"id\":\"resp_real\",\"object\":\"response\",\"created_at\":1700000000,\"status\":\"in_progress\",\"model\":\"m1\"}}\n\n"
		if _, err := hw.Write([]byte(created)); err != nil {
			t.Fatalf("Write: %v", err)
		}

		time.Sleep(60 * time.Millisecond)

		if out := rec.String(); strings.Contains(out, ": keep-alive") {
			t.Errorf("installed Responses keep-alive still sent a comment, got %q", out)
		}
		lastKeepalive(t, rec.String())
	})
}

var _ http.ResponseWriter = (*mockResponseWriter)(nil)
