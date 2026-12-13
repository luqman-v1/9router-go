package executor

// The Windsurf wire codec: a hand-rolled protobuf encoder and decoder for
// Codeium's gRPC-web GetChatMessage exchange, plus the gRPC-web framing
// (0x00 data frames, 0x80 trailer frames) it travels in.
//
// This lives apart from ForwardWindsurf because it shares nothing with it but
// the message shapes: no http.Request, no client, no provider config. A bug in
// the varint encoder and a bug in the request path are different problems, and
// they read better in different files.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"io"
	"strings"
	"time"
)

func wsVarint(v uint64) []byte {
	var out []byte
	for v >= 0x80 {
		out = append(out, byte(v)|0x80)
		v >>= 7
	}
	out = append(out, byte(v))
	return out
}

func wsTag(fieldNum, wireType int) []byte { return wsVarint(uint64(fieldNum<<3 | wireType)) }

func wsField(tag, payload []byte) []byte {
	out := append([]byte{}, tag...)
	out = append(out, wsVarint(uint64(len(payload)))...)
	return append(out, payload...)
}

func wsStr(fieldNum int, s string) []byte   { return wsField(wsTag(fieldNum, 2), []byte(s)) }
func wsMsg(fieldNum int, msg []byte) []byte { return wsField(wsTag(fieldNum, 2), msg) }
func wsVarintField(fieldNum int, v uint64) []byte {
	return append(wsTag(fieldNum, 0), wsVarint(v)...)
}

func wsMetadata(apiKey, sessionID string) []byte {
	return bytes.Join([][]byte{
		wsStr(1, apiKey), wsStr(2, wsIDEName), wsStr(3, wsIDEVers),
		wsStr(4, wsExtVers), wsStr(5, sessionID), wsStr(6, wsLocale),
	}, nil)
}

func wsChatMessage(role, content, toolCallID string) []byte {
	parts := [][]byte{wsStr(1, role), wsStr(2, content)}
	if toolCallID != "" {
		parts = append(parts, wsStr(3, toolCallID))
	}
	return bytes.Join(parts, nil)
}

func wsGetChatMessageRequest(apiKey, model string, messages [][]byte) []byte {
	parts := [][]byte{
		wsMsg(1, wsMetadata(apiKey, wsRandHex(16))), // metadata
		wsStr(2, wsRandHex(16)),                     // cascade_id
		wsMsg(3, wsStr(1, model)),                   // model_or_alias
	}
	for _, m := range messages {
		parts = append(parts, wsMsg(4, m)) // repeated messages
	}
	return bytes.Join(parts, nil)
}

// wsGRPCWebFrame wraps a protobuf payload in a gRPC-web frame:
// 1 flag byte (0x00 = no compression) + big-endian 32-bit length + payload.
func wsGRPCWebFrame(payload []byte) []byte {
	frame := make([]byte, 5+len(payload))
	frame[0] = 0x00
	frame[1] = byte(len(payload) >> 24)
	frame[2] = byte(len(payload) >> 16)
	frame[3] = byte(len(payload) >> 8)
	frame[4] = byte(len(payload))
	copy(frame[5:], payload)
	return frame
}

// ─── Protobuf CompletionChunk decoder ───────────────────────────────────────

type wsChunk struct {
	kind             string // "content" | "done" | "error" | "unknown"
	text             string
	promptTokens     int
	completionTokens int
	message          string
}

func wsReadVarint(buf []byte, off int) (uint64, int) {
	var result uint64
	var shift uint
	for off < len(buf) {
		b := buf[off]
		off++
		result |= uint64(b&0x7f) << shift
		if b&0x80 == 0 {
			break
		}
		shift += 7
	}
	return result, off
}

// wsDecodeStringField walks a message buffer looking for the first field with
// fieldNum==target, returning its string payload. Empty/absent → "".
func wsDecodeStringField(buf []byte, target int) string {
	off := 0
	for off < len(buf) {
		tag, o := wsReadVarint(buf, off)
		off = o
		fieldNum := int(tag >> 3)
		wireType := int(tag & 0x07)
		switch wireType {
		case 2:
			ln, o := wsReadVarint(buf, off)
			off = o
			if ln > uint64(len(buf)-off) {
				return ""
			}
			if fieldNum == target {
				return string(buf[off : off+int(ln)])
			}
			off += int(ln)
		case 0:
			_, off = wsReadVarint(buf, off)
		case 1:
			off += 8
		case 5:
			off += 4
		default:
			return ""
		}
	}
	return ""
}

// wsDecodeDoneChunk parses DoneChunk{field 1 = UsageStats{1=prompt, 2=completion}}.
func wsDecodeDoneChunk(buf []byte) (int, int) {
	off := 0
	var usage []byte
	for off < len(buf) {
		tag, o := wsReadVarint(buf, off)
		off = o
		fieldNum := int(tag >> 3)
		wireType := int(tag & 0x07)
		if wireType == 2 {
			ln, o := wsReadVarint(buf, off)
			off = o
			if ln > uint64(len(buf)-off) {
				break
			}
			if fieldNum == 1 {
				usage = buf[off : off+int(ln)]
			}
			off += int(ln)
		} else if wireType == 0 {
			_, off = wsReadVarint(buf, off)
		} else {
			break
		}
	}
	if usage == nil {
		return 0, 0
	}
	var prompt, completion int
	off = 0
	for off < len(usage) {
		tag, o := wsReadVarint(usage, off)
		off = o
		fieldNum := int(tag >> 3)
		wireType := int(tag & 0x07)
		switch wireType {
		case 0:
			v, o := wsReadVarint(usage, off)
			off = o
			switch fieldNum {
			case 1:
				prompt = int(v)
			case 2:
				completion = int(v)
			}
		case 2:
			ln, o := wsReadVarint(usage, off)
			off = o
			off += int(ln)
		default:
			return prompt, completion
		}
	}
	return prompt, completion
}

// wsDecodeCompletionChunk decodes one CompletionChunk (oneof: 1=ContentChunk,
// 2=ToolCallChunk skipped, 3=DoneChunk, 4=ErrorChunk).
func wsDecodeCompletionChunk(buf []byte) wsChunk {
	off := 0
	for off < len(buf) {
		tag, o := wsReadVarint(buf, off)
		off = o
		fieldNum := int(tag >> 3)
		wireType := int(tag & 0x07)
		if wireType == 2 {
			ln, o := wsReadVarint(buf, off)
			off = o
			if ln > uint64(len(buf)-off) {
				break
			}
			payload := buf[off : off+int(ln)]
			off += int(ln)
			switch fieldNum {
			case 1:
				if text := wsDecodeStringField(payload, 1); text != "" {
					return wsChunk{kind: "content", text: text}
				}
			case 3:
				p, c := wsDecodeDoneChunk(payload)
				return wsChunk{kind: "done", promptTokens: p, completionTokens: c}
			case 4:
				msg := wsDecodeStringField(payload, 1)
				if msg == "" {
					msg = "unknown windsurf error"
				}
				return wsChunk{kind: "error", message: msg}
			}
		} else if wireType == 0 {
			_, off = wsReadVarint(buf, off)
		} else if wireType == 1 {
			off += 8
		} else if wireType == 5 {
			off += 4
		} else {
			break
		}
	}
	return wsChunk{kind: "unknown"}
}

// wsRandHex returns n random bytes hex-encoded (session/cascade ids).
func wsRandHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand failing is unrecoverable; fall back to time-based so the
		// executor still runs (id is opaque to the upstream).
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// wsOpenAIMessagesToWs converts OpenAI messages to the wire form Windsurf needs.
func wsOpenAIMessagesToWs(messages []jsontext.Value) [][]byte {
	out := [][]byte{}
	for _, m := range messages {
		var msg struct {
			Role       string `json:"role"`
			Content    any    `json:"content"`
			ToolCallID string `json:"tool_call_id"`
		}
		if err := json.Unmarshal(m, &msg); err != nil {
			continue
		}
		var contentBuilder strings.Builder
		switch c := msg.Content.(type) {
		case string:
			contentBuilder.WriteString(c)
		case []any:
			for _, p := range c {
				if pm, ok := p.(map[string]any); ok {
					if t, ok := pm["text"].(string); ok {
						contentBuilder.WriteString(t)
					}
				}
			}
		}
		role := msg.Role
		if role == "" {
			role = "user"
		}
		out = append(out, wsChatMessage(role, contentBuilder.String(), msg.ToolCallID))
	}
	return out
}

// ForwardWindsurf implements the Executor signature.

func wsGRPCStatus(trailer []byte) string {
	s := string(trailer)
	var status, msg string
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "grpc-status:"); ok {
			status = strings.TrimSpace(v)
		} else if v, ok := strings.CutPrefix(line, "grpc-message:"); ok {
			msg = strings.TrimSpace(v)
		}
	}
	if status != "" && status != "0" {
		if msg != "" {
			return msg
		}
		return "gRPC status " + status
	}
	return ""
}

// wsReadFrames reads the upstream body, draining complete gRPC-web frames into
// onFrame (returning false stops reading). Handles trailer (0x80) and multi-flag
// frames accumulated across reads.
func wsReadFrames(ctx context.Context, body io.Reader, onFrame func(flag byte, payload []byte) bool) error {
	reader := bufio.NewReader(body)
	pending := []byte{}
	for {
		buf := make([]byte, wsReadSize)
		n, err := reader.Read(buf)
		if n > 0 {
			pending = append(pending, buf[:n]...)
			var continueReading bool
			pending, continueReading = wsDrainFrames(pending, onFrame)
			if !continueReading {
				return nil
			}
		}
		if err != nil {
			if err == io.EOF {
				break
			}
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
	}
	_, _ = wsDrainFrames(pending, onFrame)
	return nil
}

// wsDrainFrames pulls every complete frame from pending (5-byte header + payload),
// returning the leftover bytes and false if onFrame said stop.
func wsDrainFrames(pending []byte, onFrame func(flag byte, payload []byte) bool) ([]byte, bool) {
	off := 0
	for off+5 <= len(pending) {
		flag := pending[off]
		ln := int(pending[off+1])<<24 | int(pending[off+2])<<16 | int(pending[off+3])<<8 | int(pending[off+4])
		if ln < 0 || off+5+ln > len(pending) {
			break
		}
		if !onFrame(flag, pending[off+5:off+5+ln]) {
			return pending[off:], false
		}
		off += 5 + ln
	}
	return pending[off:], true
}

func wsJSONError(message string) []byte {
	b, _ := json.Marshal(map[string]any{
		"error": map[string]any{"message": message, "type": "windsurf_error", "code": ""},
	})
	return b
}
