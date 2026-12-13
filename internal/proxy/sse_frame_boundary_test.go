package proxy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"9router/proxy/internal/translator"
)

// shortWriter accepts only accept bytes per Write and then reports err.
// Mutex-guarded like mockResponseWriter: the heartbeat goroutine writes it
// while the test reads a snapshot.
type shortWriter struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	accept int
	err    error
	header http.Header
}

func (s *shortWriter) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func (s *shortWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.accept
	if n > len(p) {
		n = len(p)
	}
	if n < 0 {
		n = 0
	}
	s.buf.Write(p[:n])
	return n, s.err
}

func (s *shortWriter) Header() http.Header {
	if s.header == nil {
		s.header = make(http.Header)
	}
	return s.header
}

func (s *shortWriter) WriteHeader(int) {}

func (s *shortWriter) Flush() {}

var errShortWrite = errors.New("short write")

// CR-only streams are not produced by any lane here (every producer ends
// lines with LF or CRLF). Deterministic contract: the scanner never emits
// a heartbeat mid-frame for CR-only input, a trailing CR stays pending,
// and the boundary resolves when the next byte lands — heartbeat deferral,
// never injection.
func TestHeartbeatWriterCROnlyDefersWithoutInjecting(t *testing.T) {
	ctx := translator.WithClientFormat(context.Background(), translator.ClientFormatResponses)
	rec := &mockResponseWriter{}
	hw := NewHeartbeatWriter(ctx, rec, 5*time.Millisecond)
	defer hw.Close()

	frame := "event: response.output_text.delta\rdata: {\"type\":\"response.output_text.delta\",\"sequence_number\":1,\"delta\":\"hi\"}\r\r"
	if _, err := hw.Write([]byte(frame)); err != nil {
		t.Fatalf("Write CR-only frame: %v", err)
	}
	time.Sleep(12 * time.Millisecond)
	if got := rec.String(); got != frame {
		t.Fatalf("heartbeat injected into CR-only frame:\nwant %q\ngot %q", frame, got)
	}

	// Next byte proves the trailing CR was a lone-CR line ending; the frame
	// completes its line, and only then may a heartbeat follow.
	next := "event: response.output_text.delta\rdata: {\"type\":\"response.output_text.delta\",\"sequence_number\":2,\"delta\":\"yo\"}\r\r"
	if _, err := hw.Write([]byte(next)); err != nil {
		t.Fatalf("Write next CR-only frame: %v", err)
	}
	if got := rec.String(); !strings.HasPrefix(got, frame+next) {
		t.Fatalf("client bytes not preserved verbatim:\nwant prefix %q\ngot %q", frame+next, got)
	}
}

// CRLF blank-line terminator split across writes: CR ends one Write, LF
// begins the next. No heartbeat may land between them, and the completed
// frame must reach the client byte-for-byte.
func TestHeartbeatWriterCRLFBlankSplitAcrossWrites(t *testing.T) {
	ctx := translator.WithClientFormat(context.Background(), translator.ClientFormatResponses)
	rec := &mockResponseWriter{}
	hw := NewHeartbeatWriter(ctx, rec, 5*time.Millisecond)
	defer hw.Close()

	head := "event: response.output_text.delta\r\ndata: {\"type\":\"response.output_text.delta\",\"sequence_number\":1,\"delta\":\"hi\"}\r\n"
	if _, err := hw.Write([]byte(head)); err != nil {
		t.Fatalf("Write head: %v", err)
	}
	time.Sleep(12 * time.Millisecond)
	if got := rec.String(); got != head {
		t.Fatalf("heartbeat injected before split CRLF terminator:\nwant %q\ngot %q", head, got)
	}
	if _, err := hw.Write([]byte("\r")); err != nil {
		t.Fatalf("Write CR half: %v", err)
	}
	time.Sleep(12 * time.Millisecond)
	if got := rec.String(); got != head+"\r" {
		t.Fatalf("heartbeat split CRLF blank line:\nwant %q\ngot %q", head+"\r", got)
	}
	if _, err := hw.Write([]byte("\n")); err != nil {
		t.Fatalf("Write LF half: %v", err)
	}
	if got := rec.String(); !strings.HasPrefix(got, head+"\r\n") {
		t.Fatalf("completed CRLF frame not verbatim:\nwant prefix %q\ngot %q", head+"\r\n", got)
	}
}

// Short write + error: the scanner must track only bytes the client
// accepted (b[:n]), and Write must return the downstream (n, err)
// untouched. A heartbeat decision made from rejected bytes would inject
// into a frame the client never fully received.
func TestHeartbeatWriterShortWriteScansAcceptedPrefixOnly(t *testing.T) {
	ctx := translator.WithClientFormat(context.Background(), translator.ClientFormatResponses)

	t.Run("accepted prefix stops before blank line", func(t *testing.T) {
		sw := &shortWriter{accept: 20, err: errShortWrite}
		hw := NewHeartbeatWriter(ctx, sw, 5*time.Millisecond)
		defer hw.Close()

		frame := "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"sequence_number\":1,\"delta\":\"hi\"}\n\n"
		n, err := hw.Write([]byte(frame))
		if n != 20 || !errors.Is(err, errShortWrite) {
			t.Fatalf("Write = (%d, %v), want (20, %v)", n, err, errShortWrite)
		}
		if got := sw.String(); got != frame[:20] {
			t.Fatalf("client bytes = %q, want accepted prefix %q", got, frame[:20])
		}
		// Accepted prefix is mid-line: no heartbeat may follow.
		time.Sleep(12 * time.Millisecond)
		if got := sw.String(); got != frame[:20] {
			t.Fatalf("heartbeat injected after short write:\nwant %q\ngot %q", frame[:20], got)
		}
	})

	t.Run("accepted prefix ends exactly at blank line", func(t *testing.T) {
		frame := "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"sequence_number\":1,\"delta\":\"hi\"}\n\n"
		sw := &shortWriter{accept: len(frame), err: errShortWrite}
		hw := NewHeartbeatWriter(ctx, sw, 5*time.Millisecond)
		defer hw.Close()

		n, err := hw.Write([]byte(frame))
		if n != len(frame) || !errors.Is(err, errShortWrite) {
			t.Fatalf("Write = (%d, %v), want (%d, %v)", n, err, len(frame), errShortWrite)
		}
		if got := sw.String(); got != frame {
			t.Fatalf("client bytes = %q, want %q", got, frame)
		}
		// Boundary reached: heartbeat is allowed after idle and must carry
		// the comment frame only at the boundary (no identity observed yet).
		time.Sleep(12 * time.Millisecond)
		if got := sw.String(); !strings.HasPrefix(got, frame) {
			t.Fatalf("heartbeat before completed frame:\nwant prefix %q\ngot %q", frame, got)
		}
	})

	t.Run("zero accepted with error", func(t *testing.T) {
		sw := &shortWriter{accept: 0, err: errShortWrite}
		hw := NewHeartbeatWriter(ctx, sw, 5*time.Millisecond)
		defer hw.Close()

		frame := "event: response.output_text.delta\ndata: {}\n\n"
		n, err := hw.Write([]byte(frame))
		if n != 0 || !errors.Is(err, errShortWrite) {
			t.Fatalf("Write = (%d, %v), want (0, %v)", n, err, errShortWrite)
		}
		if got := sw.String(); got != "" {
			t.Fatalf("client bytes = %q, want empty", got)
		}
	})
}

func TestHeartbeatWriterDoesNotInjectInsideSSEFrame(t *testing.T) {
	tests := []struct {
		name string
		nl   string
	}{
		{name: "LF", nl: "\n"},
		{name: "CRLF", nl: "\r\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name+" split before blank terminator", func(t *testing.T) {
			ctx := translator.WithClientFormat(context.Background(), translator.ClientFormatResponses)
			rec := &mockResponseWriter{}
			hw := NewHeartbeatWriter(ctx, rec, 5*time.Millisecond)
			defer hw.Close()

			nl := tt.nl
			frame := fmt.Sprintf(
				"event: response.output_text.delta%s"+
					"data: {\"type\":\"response.output_text.delta\",\"sequence_number\":1,\"delta\":\"hi\"}%s%s",
				nl, nl, nl,
			)
			// Cut after the data line's newline, before the blank terminator.
			cut := strings.Index(frame, nl+nl) + len(nl)
			first := frame[:cut]
			second := frame[cut:]
			if _, err := hw.Write([]byte(first)); err != nil {
				t.Fatalf("Write first half: %v", err)
			}
			time.Sleep(12 * time.Millisecond)

			if got := rec.String(); got != first {
				t.Fatalf("heartbeat injected inside partial frame:\nwant output %q\ngot %q", first, got)
			}
			if _, err := hw.Write([]byte(second)); err != nil {
				t.Fatalf("Write second half: %v", err)
			}

			// Heartbeat may follow the completed frame, but frame content remains intact.
			out := rec.String()
			if !strings.HasPrefix(out, frame) {
				t.Fatalf("output frame was not preserved verbatim:\nwant prefix %q\ngot %q", frame, out)
			}
		})
	}
}
