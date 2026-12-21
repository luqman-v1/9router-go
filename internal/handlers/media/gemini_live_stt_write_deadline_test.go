package media

import (
	"bytes"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// TestTranscribeGeminiLive_WriteDeadlineOnStalledUpstream: the fake server
// accepts the handshake, answers setupComplete, and then never reads again.
// The receive buffer is pinned to 4 KiB so the client's writes block after a
// few chunks; without a write deadline streamAudio wedges forever (the
// goroutine, socket and handler leak). With the fix each WriteJSON carries the
// same budget as the reads and a stalled upstream surfaces as 504.
func TestTranscribeGeminiLive_WriteDeadlineOnStalledUpstream(t *testing.T) {
	audio := bytes.Repeat([]byte{0x07, 0x00}, 1_900_000) // 3.8 MB, under the PCM cap
	srv := newLiveSTTServer(t, func(conn *websocket.Conn) {
		if tcp, ok := conn.UnderlyingConn().(*net.TCPConn); ok {
			_ = tcp.SetReadBuffer(4096) // freeze the receive window: writes must block
		}
		sendFrame(t, conn, map[string]any{"setupComplete": map[string]any{}})
		<-t.Context().Done() // never read again: a blocked client write must not recover
	})
	start := time.Now()
	_, err := transcribeGeminiLive(t.Context(),
		"ws://"+strings.TrimPrefix(srv.URL, "http://")+"/v1beta/models",
		"live-model", "key-1", audio, geminiLivePCMMime,
		map[string]string{"turn_timeout_ms": "700"})
	elapsed := time.Since(start)
	var liveErr *liveSTTError
	if !errors.As(err, &liveErr) {
		t.Fatalf("expected liveSTTError, got %v", err)
	}
	if liveErr.status != http.StatusGatewayTimeout {
		t.Fatalf("status = %d (%s), want 504 from the write deadline", liveErr.status, liveErr.message)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("call returned after %s; the write deadline did not bound it", elapsed)
	}
}
