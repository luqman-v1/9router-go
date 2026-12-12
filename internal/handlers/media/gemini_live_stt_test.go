package media

import (
	"bytes"
	"context"
	"encoding/base64"
	json "encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// newLiveSTTServer stands in for the Gemini Live endpoint. It answers the
// handshake, records the frames it receives, and drives the server side of the
// protocol: top-level setupComplete, then transcription deltas, then
// turnComplete.
type liveSTTServer struct {
	URL      string
	frames   []map[string]any
	upgrader websocket.Upgrader
}

func newLiveSTTServer(t *testing.T, script func(conn *websocket.Conn)) *liveSTTServer {
	t.Helper()
	s := &liveSTTServer{upgrader: websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := s.upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		defer conn.Close()
		// Read the setup frame before the script drives anything.
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var frame map[string]any
		if err := json.Unmarshal(data, &frame); err == nil {
			s.frames = append(s.frames, frame)
		}
		script(conn)
	}))
	t.Cleanup(srv.Close)
	s.URL = srv.URL
	return s
}

func sendFrame(t *testing.T, conn *websocket.Conn, frame map[string]any) {
	t.Helper()
	if err := conn.WriteJSON(frame); err != nil {
		t.Errorf("write frame: %v", err)
	}
}

func TestToLiveWSURL(t *testing.T) {
	tests := []struct {
		name    string
		base    string
		token   string
		want    string
		wantErr bool
	}{
		{
			name:  "rest base becomes the documented BidiGenerateContent endpoint",
			base:  "https://generativelanguage.googleapis.com/v1beta/models",
			token: "key-1",
			want:  "wss://generativelanguage.googleapis.com/ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent?key=key-1",
		},
		{
			name:  "a trailing slash does not double up",
			base:  "https://host.example/v1beta/models/",
			token: "t",
			want:  "wss://host.example/ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent?key=t",
		},
		{name: "a non-http scheme is rejected", base: "ftp://host/v1beta/models", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := toLiveWSURL(tt.base, tt.token)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected an error, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("toLiveWSURL: %v", err)
			}
			if got != tt.want {
				t.Errorf("toLiveWSURL = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestTranscribeGeminiLive_StreamsAudioAndSettlesOnTurnComplete drives the whole
// session against a stand-in server: the setup frame must carry the model and
// the system instruction, every audio byte must go up as base64
// realtimeInput.audio PCM chunks followed by audioStreamEnd, and the run ends
// on turnComplete with the accumulated transcript.
func TestTranscribeGeminiLive_StreamsAudioAndSettlesOnTurnComplete(t *testing.T) {
	// Raw 16 kHz PCM skips the ffmpeg decode, so the test needs no ffmpeg.
	audio := bytes.Repeat([]byte{0x01, 0x02, 0x03, 0x04}, 5000) // 20000 bytes
	var received int
	sawStreamEnd := false

	srv := newLiveSTTServer(t, func(conn *websocket.Conn) {
		sendFrame(t, conn, map[string]any{"setupComplete": map[string]any{}})
		// Drain the audio chunks and audioStreamEnd, then answer.
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var frame map[string]any
			if err := json.Unmarshal(data, &frame); err != nil {
				continue
			}
			ri, ok := frame["realtimeInput"].(map[string]any)
			if !ok {
				continue
			}
			if end, _ := ri["audioStreamEnd"].(bool); end {
				sawStreamEnd = true
				sendFrame(t, conn, map[string]any{"serverContent": map[string]any{
					"inputTranscription": map[string]any{"text": "hello "},
				}})
				sendFrame(t, conn, map[string]any{"serverContent": map[string]any{
					"inputTranscription": map[string]any{"text": "world"},
				}})
				sendFrame(t, conn, map[string]any{"serverContent": map[string]any{"turnComplete": true}})
				return
			}
			if a, ok := ri["audio"].(map[string]any); ok {
				data, _ := a["data"].(string)
				raw, _ := base64.StdEncoding.DecodeString(data)
				received += len(raw)
				if mime, _ := a["mimeType"].(string); mime != geminiLivePCMMime {
					t.Errorf("audio mimeType = %q, want %q", mime, geminiLivePCMMime)
				}
			}
		}
	})

	result, err := transcribeGeminiLive(context.Background(),
		"ws://"+strings.TrimPrefix(srv.URL, "http://")+"/v1beta/models",
		"live-model", "key-1", audio, geminiLivePCMMime,
		map[string]string{"prompt": "transcribe", "language": "id"})
	if err != nil {
		t.Fatalf("transcribeGeminiLive: %v", err)
	}
	if result.text != "hello world" {
		t.Errorf("transcript = %q, want %q", result.text, "hello world")
	}
	if len(result.chunks) != 2 || result.chunks[0] != "hello " || result.chunks[1] != "world" {
		t.Errorf("chunks = %q, want the two raw deltas", result.chunks)
	}
	if received != len(audio) {
		t.Errorf("streamed %d audio bytes, want %d", received, len(audio))
	}
	if !sawStreamEnd {
		t.Errorf("stream was never closed with audioStreamEnd")
	}
	setup, ok := srv.frames[0]["setup"].(map[string]any)
	if !ok {
		t.Fatalf("no setup frame: %v", srv.frames)
	}
	if got, _ := setup["model"].(string); got != "models/live-model" {
		t.Errorf("setup.model = %q, want models/live-model", got)
	}
	gen, _ := setup["generationConfig"].(map[string]any)
	if _, has := gen["inputAudioTranscription"]; !has {
		t.Errorf("setup must request inputAudioTranscription: %v", gen)
	}
	if mods, _ := gen["responseModalities"].([]any); len(mods) != 1 || mods[0] != "AUDIO" {
		t.Errorf("conversational live model must answer AUDIO: %v", gen)
	}
	sys, _ := setup["systemInstruction"].(map[string]any)
	parts, _ := sys["parts"].([]any)
	if len(parts) == 0 {
		t.Fatalf("setup.systemInstruction has no parts: %v", setup)
	}
	first, _ := parts[0].(map[string]any)
	if text, _ := first["text"].(string); !strings.Contains(text, "Language: id.") {
		t.Errorf("system instruction = %q, want the language appended to the prompt", text)
	}
}

// TestTranscribeGeminiLive_TranscriptionOnlyModel: gemini-3.5-transcribe-live
// answers TEXT and carries no system instruction.
func TestTranscribeGeminiLive_TranscriptionOnlyModel(t *testing.T) {
	srv := newLiveSTTServer(t, func(conn *websocket.Conn) {
		sendFrame(t, conn, map[string]any{"setupComplete": map[string]any{}})
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
		sendFrame(t, conn, map[string]any{"serverContent": map[string]any{"turnComplete": true}})
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	})
	_, err := transcribeGeminiLive(context.Background(),
		"ws://"+strings.TrimPrefix(srv.URL, "http://")+"/v1beta/models",
		"gemini-3.5-transcribe-live", "key-1", []byte{0x01, 0x02}, geminiLivePCMMime, nil)
	if err != nil {
		t.Fatalf("transcribeGeminiLive: %v", err)
	}
	setup, _ := srv.frames[0]["setup"].(map[string]any)
	gen, _ := setup["generationConfig"].(map[string]any)
	if mods, _ := gen["responseModalities"].([]any); len(mods) != 1 || mods[0] != "TEXT" {
		t.Errorf("transcribe-live model must answer TEXT: %v", gen)
	}
	if _, has := setup["systemInstruction"]; has {
		t.Errorf("transcribe-live model must not send a systemInstruction: %v", setup)
	}
}

// TestTranscribeGeminiLive_PartialTranscriptOnClose: a graceful (1000) close
// with a transcript settles on the text; the same close with silence is a hard
// error.
func TestTranscribeGeminiLive_PartialTranscriptOnClose(t *testing.T) {
	tests := []struct {
		name    string
		delta   string
		wantErr bool
	}{
		{name: "a partial transcript beats a hard error", delta: "half a sen"},
		{name: "silence is a hard error", delta: "", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newLiveSTTServer(t, func(conn *websocket.Conn) {
				sendFrame(t, conn, map[string]any{"setupComplete": map[string]any{}})
				// Drain through audioStreamEnd so the client is parked in its
				// read loop before the close lands.
				for {
					_, data, err := conn.ReadMessage()
					if err != nil {
						return
					}
					var frame map[string]any
					if err := json.Unmarshal(data, &frame); err != nil {
						continue
					}
					if ri, ok := frame["realtimeInput"].(map[string]any); ok {
						if end, _ := ri["audioStreamEnd"].(bool); end {
							break
						}
					}
				}
				if tt.delta != "" {
					sendFrame(t, conn, map[string]any{"serverContent": map[string]any{
						"inputTranscription": map[string]any{"text": tt.delta},
					}})
				}
				// Graceful close without turnComplete.
				_ = conn.WriteControl(websocket.CloseMessage,
					websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
			})
			result, err := transcribeGeminiLive(context.Background(),
				"ws://"+strings.TrimPrefix(srv.URL, "http://")+"/v1beta/models",
				"live-model", "key-1", []byte{0x01, 0x02}, geminiLivePCMMime, nil)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected an error, got %+v", result)
				}
				return
			}
			if err != nil {
				t.Fatalf("transcribeGeminiLive: %v", err)
			}
			if result.text != tt.delta {
				t.Errorf("transcript = %q, want the partial %q", result.text, tt.delta)
			}
		})
	}
}

// TestTranscribeGeminiLive_ServerContentBeforeSetupIsIgnored: a
// serverContent frame arriving before the top-level setupComplete ack must not
// stream audio or settle the turn.
func TestTranscribeGeminiLive_ServerContentBeforeSetupIsIgnored(t *testing.T) {
	srv := newLiveSTTServer(t, func(conn *websocket.Conn) {
		sendFrame(t, conn, map[string]any{"serverContent": map[string]any{"turnComplete": true}})
		sendFrame(t, conn, map[string]any{"setupComplete": map[string]any{}})
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var frame map[string]any
			if err := json.Unmarshal(data, &frame); err != nil {
				continue
			}
			if ri, ok := frame["realtimeInput"].(map[string]any); ok {
				if end, _ := ri["audioStreamEnd"].(bool); end {
					sendFrame(t, conn, map[string]any{"serverContent": map[string]any{"turnComplete": true}})
					return
				}
			}
		}
	})
	result, err := transcribeGeminiLive(context.Background(),
		"ws://"+strings.TrimPrefix(srv.URL, "http://")+"/v1beta/models",
		"live-model", "key-1", []byte{0x01, 0x02}, geminiLivePCMMime, nil)
	if err != nil {
		t.Fatalf("transcribeGeminiLive: %v", err)
	}
	if result.text != "" {
		t.Errorf("pre-setup turnComplete must not settle: %q", result.text)
	}
}

func TestTranscribeGeminiLive_EmptyAudio(t *testing.T) {
	_, err := transcribeGeminiLive(context.Background(), "https://host/v1beta/models", "m", "k", nil, "audio/wav", nil)
	var liveErr *liveSTTError
	if err == nil {
		t.Fatal("expected an error for empty audio")
	}
	if !errors.As(err, &liveErr) || liveErr.status != http.StatusBadRequest {
		t.Errorf("error = %v, want a 400 liveSTTError", err)
	}
}

func TestTranscribeGeminiLive_InvalidPCMLength(t *testing.T) {
	_, err := transcribeGeminiLive(context.Background(), "https://host/v1beta/models", "m", "k", []byte{0x01}, geminiLivePCMMime, nil)
	var liveErr *liveSTTError
	if !errors.As(err, &liveErr) || liveErr.status != http.StatusBadRequest {
		t.Errorf("odd-length raw PCM must be a 400, got %v", err)
	}
}

func TestLiveSystemInstruction(t *testing.T) {
	tests := []struct {
		name string
		form map[string]string
		want string
	}{
		{name: "the default directive", form: nil, want: "Transcribe the spoken audio verbatim."},
		{name: "the prompt shapes the default", form: map[string]string{"prompt": "spell it out"},
			want: "spell it out"},
		{name: "the language is appended", form: map[string]string{"prompt": "spell it out", "language": "de"},
			want: "spell it out Language: de."},
		{name: "system_instruction replaces the default wholesale",
			form: map[string]string{"system_instruction": "only numbers", "prompt": "ignored", "language": "ignored"},
			want: "only numbers"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := liveSystemInstruction(tt.form); got != tt.want {
				t.Errorf("liveSystemInstruction = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestLiveTimeoutFieldClampsAtMax(t *testing.T) {
	form := map[string]string{
		"setup_timeout_ms": "999999999",
		"turn_timeout_ms":  "not-a-number",
	}
	if got := liveTimeoutField(form, "setup_timeout_ms", time.Second); got != geminiLiveMaxTimeout {
		t.Errorf("an oversized timeout = %v, want the %v ceiling", got, geminiLiveMaxTimeout)
	}
	if got := liveTimeoutField(form, "turn_timeout_ms", 7*time.Second); got != 7*time.Second {
		t.Errorf("an unparseable timeout = %v, want the fallback", got)
	}
	if got := liveTimeoutField(nil, "turn_timeout_ms", 7*time.Second); got != 7*time.Second {
		t.Errorf("a missing timeout = %v, want the fallback", got)
	}
}
