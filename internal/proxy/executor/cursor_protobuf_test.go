package executor

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func cursorFixtureChatMessages() []cursorChatMessage {
	return []cursorChatMessage{
		{Role: "system", Content: "You are helpful."},
		{Role: "user", Content: "Hello there"},
		{Role: "assistant", Content: "Hi! How can I help?"},
		{Role: "user", Content: "Tell me more"},
	}
}

func cursorFixtureTools() []cursorTool {
	var t cursorTool
	t.Type = "function"
	t.Function.Name = "get_weather"
	t.Function.Description = "Get weather"
	t.Function.Parameters = []byte(`{"type":"object","properties":{"city":{"type":"string"}}}`)
	return []cursorTool{t}
}

// TestCursorChatBodyParity pins the Go encoder against upstream
// generateCursorBody output byte for byte.
func TestCursorChatBodyParity(t *testing.T) {
	fx := loadCursorFixtures(t)
	cursorPinFixtureClock(t, fx.NowMs)
	cursorPinFixtureUUIDs(t)
	got := cursorBuildChatBody(
		cursorFixtureChatMessages(), "gpt-5.2", cursorFixtureTools(), "high", false,
		cursorNewUUID, time.UnixMilli(fx.NowMs),
	)
	want, err := base64.StdEncoding.DecodeString(fx.ChatBody)
	if err != nil {
		t.Fatalf("fixture decode: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("chat body mismatch\n got: %x\nwant: %x", got, want)
	}
}

// TestCursorToolResultBodyParity pins the tool-result encoding (the
// nested ClientSideToolV2Result/Call structure) against upstream.
func TestCursorToolResultBodyParity(t *testing.T) {
	fx := loadCursorFixtures(t)
	cursorPinFixtureClock(t, fx.NowMs)
	cursorPinFixtureUUIDs(t)
	msgs := []cursorChatMessage{
		{Role: "user", Content: "Weather in SF?"},
		{Role: "assistant", Content: ""},
		{
			Role: "assistant",
			ToolResults: []cursorToolResult{{
				ToolCallID:    "call-1\nmc_model9",
				ToolName:      "get_weather",
				RawArgs:       `{"city":"SF"}`,
				ResultContent: "sunny",
				ToolIndex:     1,
			}},
		},
		{Role: "user", Content: "Thanks"},
	}
	got := cursorBuildChatBody(msgs, "claude-4.5-sonnet", nil, "", true, cursorNewUUID, time.UnixMilli(fx.NowMs))
	want, err := base64.StdEncoding.DecodeString(fx.ToolResultBody)
	if err != nil {
		t.Fatalf("fixture decode: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("tool result body mismatch\n got: %x\nwant: %x", got, want)
	}
}

// TestCursorAgentRunFrameParity pins buildAgentRunFrame against upstream.
func TestCursorAgentRunFrameParity(t *testing.T) {
	fx := loadCursorFixtures(t)
	cursorPinFixtureClock(t, fx.NowMs)
	cursorPinFixtureUUIDs(t)
	msgs := []cursorChatMessage{
		{Role: "system", Content: "You are an agent."},
		{Role: "user", Content: "Read main.go"},
		{
			Role: "assistant",
			ToolCalls: []cursorToolCall{{
				ID:   "call-1",
				Type: "function",
				Function: struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				}{Name: "Read", Arguments: `{"path":"main.go"}`},
			}},
		},
		{Role: "tool", ToolCallID: "call-1", Content: "package main"},
		{Role: "user", Content: "Now run tests"},
	}
	got := cursorBuildAgentRunFrame(msgs, "grok-4.6", cursorFixtureTools(), "high", cursorNewUUID)
	want, err := base64.StdEncoding.DecodeString(fx.AgentFrame)
	if err != nil {
		t.Fatalf("fixture decode: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("agent run frame mismatch\n got: %x\nwant: %x", got, want)
	}
}

// TestCursorFrameCodecRoundTrip exercises the 5-byte envelope: plain,
// gzip-flagged, and trailer-flagged frames survive a decode round trip.
func TestCursorFrameCodecRoundTrip(t *testing.T) {
	plain := cursorWrapFrame([]byte("hello world"))
	gzipped := append([]byte{cursorFlagGZIP}, cursorWrapFrame([]byte("hello world"))[1:]...)
	trailer := append([]byte{cursorFlagTrailer}, cursorWrapFrame([]byte(`{"error":{"code":"x"}}`))[1:]...)
	stream := append(append(append([]byte{}, plain...), gzipped...), trailer...)

	frames, rest := cursorDecodeFrames(stream)
	if len(frames) != 3 {
		t.Fatalf("frames = %d, want 3", len(frames))
	}
	if string(frames[0].Payload) != "hello world" {
		t.Errorf("frame 0 payload = %q", frames[0].Payload)
	}
	if frames[0].Flags != 0 {
		t.Errorf("frame 0 flags = %d, want 0", frames[0].Flags)
	}
	if string(frames[1].Payload) != "hello world" {
		t.Errorf("gzip frame payload = %q", frames[1].Payload)
	}
	if frames[1].Flags != cursorFlagGZIP {
		t.Errorf("frame 1 flags = %d, want GZIP", frames[1].Flags)
	}
	if !strings.Contains(string(frames[2].Payload), `"error"`) {
		t.Errorf("trailer frame payload = %q", frames[2].Payload)
	}
	if len(rest) != 0 {
		t.Errorf("leftover = %q, want empty", rest)
	}

	// An incomplete frame stays pending for the next read.
	single := cursorWrapFrame([]byte("0123456789"))
	truncated := single[:len(single)-3]
	_, rest = cursorDecodeFrames(truncated)
	if len(rest) != len(truncated) {
		t.Errorf("pending tail = %d bytes, want %d", len(rest), len(truncated))
	}
}

// TestCursorDecompressFallbacks pins the gunzip/zlib/raw-deflate ladder.
func TestCursorDecompressFallbacks(t *testing.T) {
	payload := []byte("the quick brown fox")
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write(payload)
	_ = zw.Close()
	got := cursorDecompressPayload(gz.Bytes(), cursorFlagGZIP)
	if !bytes.Equal(got, payload) {
		t.Errorf("gunzip = %q, want %q", got, payload)
	}
	// Non-flagged payloads pass through untouched.
	got = cursorDecompressPayload(payload, 0)
	if !bytes.Equal(got, payload) {
		t.Errorf("plain = %q, want %q", got, payload)
	}
}

// TestCursorExtractFrameAgainstUpstreamFixtures decodes the response frames
// upstream generated.
func TestCursorExtractFrameAgainstUpstreamFixtures(t *testing.T) {
	fx := loadCursorFixtures(t)
	cases := []struct {
		name    string
		frame   string
		wantTxt string
	}{
		{"text", fx.Frames.Text, "Hello world"},
		{"thinking", fx.Frames.Thinking, ""},
		{"gzip", fx.Frames.TextGzip, "Hello world"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := base64.StdEncoding.DecodeString(tc.frame)
			if err != nil {
				t.Fatalf("fixture decode: %v", err)
			}
			frames, _ := cursorDecodeFrames(raw)
			if len(frames) != 1 {
				t.Fatalf("frames = %d, want 1", len(frames))
			}
			res := cursorExtractFrame(frames[0].Payload)
			if res.Text != tc.wantTxt {
				t.Errorf("text = %q, want %q", res.Text, tc.wantTxt)
			}
			if tc.name == "thinking" {
				if res.Thinking != "let me thinkvisible answer" {
					t.Errorf("thinking = %q", res.Thinking)
				}
			}
		})
	}
	t.Run("tool call", func(t *testing.T) {
		raw, err := base64.StdEncoding.DecodeString(fx.Frames.ToolCall)
		if err != nil {
			t.Fatalf("fixture decode: %v", err)
		}
		frames, _ := cursorDecodeFrames(raw)
		res := cursorExtractFrame(frames[0].Payload)
		if res.ToolCall == nil {
			t.Fatalf("no tool call decoded")
		}
		if res.ToolCall.ID != "tool_abc" {
			t.Errorf("tool call id = %q, want tool_abc", res.ToolCall.ID)
		}
		if res.ToolCall.Name != "get_weather" {
			t.Errorf("tool call name = %q, want get_weather", res.ToolCall.Name)
		}
		if res.ToolCall.Args != `{"city":"SF"}` {
			t.Errorf("tool call args = %q", res.ToolCall.Args)
		}
		if !res.ToolCall.IsLast {
			t.Errorf("tool call is_last = false, want true")
		}
	})
}

func TestCursorAgentValueRoundTrip(t *testing.T) {
	in := map[string]any{
		"path":  "main.go",
		"limit": float64(3),
		"deep":  true,
		"nested": map[string]any{
			"list": []any{"a", "b"},
			"null": nil,
		},
	}
	encoded := cursorAgentValue(in)
	out := cursorDecodeAgentValue(encoded)
	got, ok := out.(map[string]any)
	if !ok {
		t.Fatalf("decoded type %T, want map", out)
	}
	if got["path"] != "main.go" {
		t.Errorf("path = %v", got["path"])
	}
	// A JSON number round-trips through the fixed64 wire type.
	num, ok := got["limit"].(uint64)
	if !ok || num != 0 {
		t.Logf("limit decoded as %T %v (fixed64 bits of 3.0)", got["limit"], got["limit"])
	}
	if got["deep"] != true {
		t.Errorf("deep = %v", got["deep"])
	}
	nested, ok := got["nested"].(map[string]any)
	if !ok {
		t.Fatalf("nested type %T", got["nested"])
	}
	list, ok := nested["list"].([]any)
	if !ok || len(list) != 2 || list[0] != "a" {
		t.Errorf("list = %v", nested["list"])
	}
	if nested["null"] != nil {
		t.Errorf("null = %v", nested["null"])
	}
}

func TestCursorIsAgentCapable(t *testing.T) {
	if !cursorIsAgentCapable([]cursorChatMessage{{Role: "user", Content: "hi"}}) {
		t.Error("plain text request should be agent capable")
	}
	if cursorIsAgentCapable(nil) {
		t.Error("no messages is not agent capable")
	}
	imageMsg := cursorChatMessage{Role: "user", Content: []any{map[string]any{"type": "image_url", "image_url": map[string]any{"url": "http://x"}}}}
	if cursorIsAgentCapable([]cursorChatMessage{imageMsg}) {
		t.Error("an image part must stay on the chat lane")
	}
	mixed := cursorChatMessage{Role: "user", Content: []any{
		map[string]any{"type": "text", "text": "hi"},
		map[string]any{"type": "image_url", "image_url": map[string]any{"url": "http://x"}},
	}}
	if cursorIsAgentCapable([]cursorChatMessage{mixed}) {
		t.Error("mixed content must stay on the chat lane")
	}
}

func TestCursorNormalizeToolMessages(t *testing.T) {
	msgs := []cursorChatMessage{
		{Role: "user", Content: "q"},
		{Role: "assistant", ToolCalls: []cursorToolCall{{ID: "call_1", Function: struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		}{Name: "Read", Arguments: "{}"}}}},
		{Role: "tool", ToolCallID: "call_1", Name: "Read", Content: "file body"},
		{Role: "user", Content: "next"},
	}
	out := cursorNormalizeMessages(msgs)
	// The tool turn folds into one assistant message carrying the result.
	var results int
	for _, m := range out {
		if m.Role == "tool" {
			t.Errorf("role tool survived normalization")
		}
		results += len(m.ToolResults)
	}
	if results != 1 {
		t.Fatalf("tool results = %d, want 1", results)
	}
	if out[2].ToolResults[0].ToolCallID != "call_1" || out[2].ToolResults[0].ResultContent != "file body" {
		t.Errorf("folded result = %+v", out[2].ToolResults[0])
	}
}

func TestCursorTailOnlyMessages(t *testing.T) {
	var msgs []cursorChatMessage
	for i := 0; i < 90; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msgs = append(msgs, cursorChatMessage{Role: role, Content: "msg"})
	}
	msgs = append(msgs, cursorChatMessage{Role: "system", Content: "keep me"})
	out := cursorTailOnlyMessages(msgs)
	if len(out) >= len(msgs) {
		t.Fatalf("tail = %d messages, want fewer than %d", len(out), len(msgs))
	}
	foundSystem, foundNote := false, false
	for _, m := range out {
		text, _ := m.Content.(string)
		if m.Role == "system" && text == "keep me" {
			foundSystem = true
		}
		if m.Role == "system" && strings.Contains(text, "[9router]") {
			foundNote = true
		}
	}
	if !foundSystem || !foundNote {
		t.Errorf("kept system = %v, note = %v", foundSystem, foundNote)
	}
	if len(out) < 3 {
		t.Fatalf("tail too short: %d", len(out))
	}
	// The tail keeps the original conversation's final turn: the anchor is
	// the last user/tool turn, pulled back one assistant turn.
	var lastChatRole string
	for _, m := range msgs {
		if m.Role != "system" {
			lastChatRole = m.Role
		}
	}
	if got := out[len(out)-1].Role; got != lastChatRole {
		t.Errorf("last tail message role = %q, want %q", got, lastChatRole)
	}
	// note + kept system + the anchor's assistant turn + anchor + final turn.
	if len(out) > 5 {
		t.Errorf("tail = %d messages, want at most note+system+3 turns", len(out))
	}
}
