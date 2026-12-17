package executor

// Cursor Connect RPC protobuf codec and request/response mapping
// (port of open-sse/utils/cursorProtobuf.js at upstream decolua/9router
// 0518d09cb91816afb82149ea0deecdc464f8203a). The wire is a 5-byte frame
// prefix (1 flag byte + 4-byte big-endian length) carrying protobuf
// messages; only wire types 0 (varint), 1 (fixed64) and 2 (length-delimited)
// appear on the lanes this file serves.

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"encoding/binary"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"io"
	"runtime"
	"strings"
	"time"
)

const (
	pbWireVarint  = 0
	pbWireFixed64 = 1
	pbWireLen     = 2
)

// pbAppendVarint appends a base-128 varint.
func pbAppendVarint(dst []byte, v uint64) []byte {
	for v >= 0x80 {
		dst = append(dst, byte(v)|0x80)
		v >>= 7
	}
	return append(dst, byte(v))
}

// pbLenField encodes a length-delimited field.
func pbLenField(field int, payload []byte) []byte {
	out := pbAppendVarint(nil, uint64(field)<<3|pbWireLen)
	out = pbAppendVarint(out, uint64(len(payload)))
	return append(out, payload...)
}

// pbVarintField encodes a varint field.
func pbVarintField(field int, v uint64) []byte {
	out := pbAppendVarint(nil, uint64(field)<<3|pbWireVarint)
	return pbAppendVarint(out, v)
}

// pbFixed64Field encodes a fixed64 field (little-endian bits, as protobuf
// writes double values).
func pbFixed64Field(field int, bits uint64) []byte {
	out := pbAppendVarint(nil, uint64(field)<<3|pbWireFixed64)
	var buf [8]byte
	binary.LittleEndian.PutUint64(buf[:], bits)
	return append(out, buf[:]...)
}

// pbStrField encodes a string field.
func pbStrField(field int, s string) []byte {
	return pbLenField(field, []byte(s))
}

// pbField is one decoded protobuf field. Val holds the raw bytes for LEN
// fields and the encoded varint for varint fields.
type pbField struct {
	Num  int
	Wire int
	Val  []byte
}

// Str renders a LEN field's bytes as UTF-8 text.
func (f pbField) Str() string { return string(f.Val) }

// pbFirst returns the first field with the given number.
func pbFirst(fields []pbField, num int) (pbField, bool) {
	for _, f := range fields {
		if f.Num == num {
			return f, true
		}
	}
	return pbField{}, false
}

// pbFirstStr renders the first field with the given number as text.
func pbFirstStr(fields []pbField, num int) string {
	if f, ok := pbFirst(fields, num); ok && f.Wire == pbWireLen {
		return string(f.Val)
	}
	return ""
}

// pbFirstVarint reads the first varint field with the given number.
func pbFirstVarint(fields []pbField, num int) uint64 {
	if f, ok := pbFirst(fields, num); ok && f.Wire == pbWireVarint {
		v, _ := pbReadVarint(f.Val)
		return v
	}
	return 0
}

func pbReadVarint(b []byte) (uint64, int) {
	var v uint64
	var shift uint
	for i, c := range b {
		v |= uint64(c&0x7f) << shift
		if c&0x80 == 0 {
			return v, i + 1
		}
		shift += 7
		if shift > 63 {
			return v, i + 1
		}
	}
	return v, len(b)
}

// pbDecode splits a protobuf message into fields, stopping at the first
// truncated or unknown-wire field (upstream decodeField returns null and
// the loop breaks).
func pbDecode(data []byte) []pbField {
	var fields []pbField
	pos := 0
	for pos < len(data) {
		tag, n := pbReadVarint(data[pos:])
		if n == 0 {
			break
		}
		pos += n
		num := int(tag >> 3)
		wire := int(tag & 0x07)
		switch wire {
		case pbWireVarint:
			_, adv := pbReadVarint(data[pos:])
			if adv == 0 {
				return fields
			}
			fields = append(fields, pbField{Num: num, Wire: wire, Val: data[pos : pos+adv]})
			pos += adv
		case pbWireLen:
			ln, m := pbReadVarint(data[pos:])
			if m == 0 || pos+int(ln) > len(data) {
				return fields
			}
			pos += m
			fields = append(fields, pbField{Num: num, Wire: wire, Val: data[pos : pos+int(ln)]})
			pos += int(ln)
		case pbWireFixed64:
			if pos+8 > len(data) {
				return fields
			}
			fields = append(fields, pbField{Num: num, Wire: wire, Val: data[pos : pos+8]})
			pos += 8
		default:
			return fields
		}
	}
	return fields
}

// ─── Connect RPC framing ────────────────────────────────────────────────────

// Frame flags (upstream COMPRESS_FLAG).
const (
	cursorFlagGZIP    = 0x01
	cursorFlagTrailer = 0x02
)

// cursorWrapFrame prefixes a payload with the Connect envelope: one flag
// byte plus the big-endian payload length. Cursor requests ride
// uncompressed (upstream generateCursorBody passes compress=false).
func cursorWrapFrame(payload []byte) []byte {
	out := make([]byte, 5+len(payload))
	out[0] = 0
	binary.BigEndian.PutUint32(out[1:5], uint32(len(payload)))
	copy(out[5:], payload)
	return out
}

// cursorFrame is one decoded envelope frame.
type cursorFrame struct {
	Flags   byte
	Payload []byte
}

// cursorDecodeFrames drains every complete frame from buf and returns the
// incomplete tail (upstream decodeAgentFrames keeps the pending buffer
// across reads).
func cursorDecodeFrames(buf []byte) (frames []cursorFrame, rest []byte) {
	for len(buf) >= 5 {
		flags := buf[0]
		length := binary.BigEndian.Uint32(buf[1:5])
		if uint64(len(buf)) < 5+uint64(length) {
			break
		}
		payload := buf[5 : 5+length]
		buf = buf[5+length:]
		if flags&cursorFlagGZIP != 0 {
			if dec, ok := cursorGunzip(payload); ok {
				payload = dec
			}
		}
		frames = append(frames, cursorFrame{Flags: flags, Payload: payload})
	}
	return frames, buf
}

// cursorGunzip inflates a gzip member, returning ok=false on a non-gzip
// payload (a decode guard, mirroring the JS try/catch).
func cursorGunzip(b []byte) ([]byte, bool) {
	r, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, false
	}
	defer func() { _ = r.Close() }()
	out, err := io.ReadAll(r)
	if err != nil {
		return nil, false
	}
	return out, true
}

// cursorDecompressPayload mirrors upstream decompressPayload: a GZIP-flagged
// payload is gunzipped; a TRAILER-flagged one may be raw zlib or deflate.
func cursorDecompressPayload(payload []byte, flags byte) []byte {
	if flags == cursorFlagGZIP || flags == cursorFlagTrailer || flags == cursorFlagGZIP|cursorFlagTrailer {
		if out, ok := cursorGunzip(payload); ok {
			return out
		}
		if out, ok := cursorZlibInflate(payload); ok {
			return out
		}
		if out, ok := cursorRawInflate(payload); ok {
			return out
		}
		return payload
	}
	return payload
}

func cursorZlibInflate(b []byte) ([]byte, bool) {
	r, err := zlib.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, false
	}
	defer func() { _ = r.Close() }()
	out, err := io.ReadAll(r)
	if err != nil {
		return nil, false
	}
	return out, true
}

func cursorRawInflate(b []byte) ([]byte, bool) {
	out, err := io.ReadAll(flate.NewReader(bytes.NewReader(b)))
	if err != nil {
		return nil, false
	}
	return out, true
}

// ─── Chat lane (aiserver.v1.ChatService/StreamUnifiedChatWithTools) ─────────

// Field numbers, upstream FIELD map in cursorProtobuf.js.
const (
	cursorReqRequest       = 1
	cursorReqMessages      = 1
	cursorReqUnknown2      = 2
	cursorReqInstruction   = 3
	cursorReqUnknown4      = 4
	cursorReqModel         = 5
	cursorReqWebTool       = 8
	cursorReqUnknown13     = 13
	cursorReqSetting       = 15
	cursorReqUnknown19     = 19
	cursorReqConversation  = 23
	cursorReqMetadata      = 26
	cursorReqIsAgentic     = 27
	cursorReqSupportedToo  = 29
	cursorReqMessageIDs    = 30
	cursorReqMCPTools      = 34
	cursorReqLargeContext  = 35
	cursorReqUnknown38     = 38
	cursorReqUnifiedMode   = 46
	cursorReqUnknown47     = 47
	cursorReqDisableTools  = 48
	cursorReqThinkingLevel = 49
	cursorReqUnknown51     = 51
	cursorReqUnknown53     = 53
	cursorReqModeName      = 54

	cursorMsgContent       = 1
	cursorMsgRole          = 2
	cursorMsgID            = 13
	cursorMsgToolResults   = 18
	cursorMsgIsAgentic     = 29
	cursorMsgBubbleID      = 32
	cursorMsgUnifiedMode   = 47
	cursorMsgSupportedTool = 51

	cursorToolResultCallID      = 1
	cursorToolResultName        = 2
	cursorToolResultIndex       = 3
	cursorToolResultRawArgs     = 5
	cursorToolResultResult      = 8
	cursorToolResultToolCall    = 11
	cursorToolResultModelCallID = 12

	cursorClientResultTool      = 1
	cursorClientResultMCPResult = 28
	cursorClientResultCallID    = 35
	cursorClientResultModelCall = 48
	cursorClientResultToolIndex = 49
	cursorMCPResultSelectedTool = 1
	cursorMCPResultResult       = 2
	cursorClientCallTool        = 1
	cursorClientCallMCPParams   = 27
	cursorClientCallCallID      = 3
	cursorClientCallName        = 9
	cursorClientCallRawArgs     = 10
	cursorClientCallToolIndex   = 48
	cursorClientCallModelCallID = 49
	cursorMCPToolsList          = 1
	cursorMCPToolName           = 1
	cursorMCPToolDesc           = 2
	cursorMCPToolParams         = 3
	cursorMCPToolServer         = 4
	cursorMCPNestedName         = 1
	cursorMCPNestedParams       = 3

	cursorModelName  = 1
	cursorModelEmpty = 4

	cursorInstructionText = 1

	cursorSettingPath     = 1
	cursorSettingUnknown  = 3
	cursorSettingUnknown6 = 6
	cursorSettingUnknown8 = 8
	cursorSettingUnknown9 = 9
	cursorSetting6Field1  = 1
	cursorSetting6Field2  = 2

	cursorMetaPlatform  = 1
	cursorMetaArch      = 2
	cursorMetaVersion   = 3
	cursorMetaCWD       = 4
	cursorMetaTimestamp = 5

	cursorMsgIDID   = 1
	cursorMsgIDSum  = 2
	cursorMsgIDRole = 3

	// StreamUnifiedChatResponseWithTools
	cursorRespToolCall = 1
	cursorRespResponse = 2
	// ClientSideToolV2Call (response side)
	cursorToolID       = 3
	cursorToolName     = 9
	cursorToolRawArgs  = 10
	cursorToolIsLast   = 11
	cursorToolMCPParam = 27
	// StreamUnifiedChatResponse
	cursorRespText     = 1
	cursorRespThinking = 25
	cursorThinkText    = 1
)

// Cursor enums, upstream ROLE / UNIFIED_MODE / THINKING_LEVEL.
const (
	cursorRoleUser      = 1
	cursorRoleAssistant = 2

	cursorModeChat  = 1
	cursorModeAgent = 2

	cursorThinkingUnspecified = 0
	cursorThinkingMedium      = 1
	cursorThinkingHigh        = 2

	cursorClientToolMCP = 19
)

// cursorTool is one OpenAI-shaped tool definition.
type cursorTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string         `json:"name"`
		Description string         `json:"description"`
		Parameters  jsontext.Value `json:"parameters"`
	} `json:"function"`
}

// cursorToolResult is one tool result in upstream's internal message shape
// (a role:"tool" turn is normalized into it before encoding).
type cursorToolResult struct {
	ToolCallID    string `json:"tool_call_id"`
	ToolName      string `json:"tool_name"`
	Name          string `json:"name"`
	RawArgs       string `json:"raw_args"`
	ResultContent string `json:"result_content"`
	Result        string `json:"result"`
	ToolIndex     int    `json:"tool_index"`
	Index         int    `json:"index"`
}

// cursorToolCall is one assistant tool call echo.
type cursorToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// cursorChatMessage is one conversation turn as it arrives in the request
// body (OpenAI Chat shape, plus upstream's tool_results internal shape).
type cursorChatMessage struct {
	Role        string             `json:"role"`
	Content     any                `json:"content"`
	ToolCalls   []cursorToolCall   `json:"tool_calls"`
	ToolResults []cursorToolResult `json:"tool_results"`
	ToolCallID  string             `json:"tool_call_id"`
	Name        string             `json:"name"`
}

// cursorChatRequest is the OpenAI-shaped request body the lane serves.
type cursorChatRequest struct {
	Model           string              `json:"model"`
	Messages        []cursorChatMessage `json:"messages"`
	Tools           []cursorTool        `json:"tools"`
	ReasoningEffort string              `json:"reasoning_effort"`
}

// cursorContentText joins the text parts of a message content, mirroring
// upstream textFromContent: a plain string passes through, an array keeps
// its text blocks joined by newlines.
func cursorContentText(content any) string {
	switch c := content.(type) {
	case nil:
		return ""
	case string:
		return c
	case []any:
		var texts []string
		for _, part := range c {
			m, ok := part.(map[string]any)
			if !ok {
				if s, ok := part.(string); ok && s != "" {
					texts = append(texts, s)
				}
				continue
			}
			t, _ := m["type"].(string)
			if t != "" && t != "text" {
				continue
			}
			if s, ok := m["text"].(string); ok && s != "" {
				texts = append(texts, s)
			}
		}
		return strings.Join(texts, "\n")
	default:
		return ""
	}
}

func cursorIsTextPart(part any) bool {
	switch p := part.(type) {
	case string:
		return true
	case map[string]any:
		t, _ := p["type"].(string)
		return t == "text" || t == ""
	default:
		return true
	}
}

// cursorIsAgentCapable reports whether a request can run on AgentService.
// ChatService rejects auto/composer and most thinking variants, and image
// parts still need the legacy protobuf path, so any non-text content part
// keeps the request on the chat lane (upstream isAgentCapableRequest).
func cursorIsAgentCapable(msgs []cursorChatMessage) bool {
	if len(msgs) == 0 {
		return false
	}
	for _, m := range msgs {
		parts, ok := m.Content.([]any)
		if !ok {
			continue
		}
		for _, p := range parts {
			if !cursorIsTextPart(p) {
				return false
			}
		}
	}
	return true
}

// cursorFormatToolName maps an OpenAI tool name onto Cursor's mcp_ spelling
// (upstream formatToolName).
func cursorFormatToolName(name string) string {
	base := name
	if base == "" {
		base = "tool"
	}
	if strings.HasPrefix(base, "mcp__") {
		rest := base[len("mcp__"):]
		if i := strings.Index(rest, "__"); i >= 0 {
			server := rest[:i]
			if server == "" {
				server = "custom"
			}
			tool := rest[i+2:]
			if tool == "" {
				tool = "tool"
			}
			return "mcp_" + server + "_" + tool
		}
		return "mcp_custom_" + rest
	}
	if strings.HasPrefix(base, "mcp_") {
		return base
	}
	return "mcp_custom_" + base
}

// cursorParseToolName splits a formatted name back into server and tool
// (upstream parseToolName).
func cursorParseToolName(formatted string) (server, tool string) {
	if !strings.HasPrefix(formatted, "mcp_") {
		return "custom", formatted
	}
	tail := formatted[len("mcp_"):]
	if i := strings.Index(tail, "_"); i >= 0 {
		s := tail[:i]
		if s == "" {
			s = "custom"
		}
		t := tail[i+1:]
		if t == "" {
			t = "tool"
		}
		return s, t
	}
	return "custom", tail
}

// cursorParseToolID splits a Cursor tool call id into its call and model
// halves on the "\nmc_" delimiter (upstream parseToolId).
func cursorParseToolID(id string) (callID, modelCallID string) {
	const delim = "\nmc_"
	if i := strings.Index(id, delim); i >= 0 {
		return id[:i], id[i+len(delim):]
	}
	return id, ""
}

func cursorEncodeMCPResult(selectedTool, resultContent string) []byte {
	return append(pbStrField(cursorMCPResultSelectedTool, selectedTool),
		pbStrField(cursorMCPResultResult, resultContent)...)
}

func cursorEncodeClientSideToolV2Result(toolCallID, modelCallID, selectedTool, resultContent string, toolIndex uint64) []byte {
	out := pbVarintField(cursorClientResultTool, cursorClientToolMCP)
	out = append(out, pbLenField(cursorClientResultMCPResult, cursorEncodeMCPResult(selectedTool, resultContent))...)
	out = append(out, pbStrField(cursorClientResultCallID, toolCallID)...)
	if modelCallID != "" {
		out = append(out, pbStrField(cursorClientResultModelCall, modelCallID)...)
	}
	if toolIndex == 0 {
		toolIndex = 1
	}
	return append(out, pbVarintField(cursorClientResultToolIndex, toolIndex)...)
}

func cursorEncodeMCPParamsForCall(toolName, rawArgs, serverName string) []byte {
	tool := pbStrField(cursorMCPToolName, toolName)
	tool = append(tool, pbStrField(cursorMCPToolParams, rawArgs)...)
	tool = append(tool, pbStrField(cursorMCPToolServer, serverName)...)
	return pbLenField(cursorMCPToolsList, tool)
}

func cursorEncodeClientSideToolV2Call(toolCallID, toolName, selectedTool, serverName, rawArgs, modelCallID string, toolIndex uint64) []byte {
	out := pbVarintField(cursorClientCallTool, cursorClientToolMCP)
	out = append(out, pbLenField(cursorClientCallMCPParams, cursorEncodeMCPParamsForCall(selectedTool, rawArgs, serverName))...)
	out = append(out, pbStrField(cursorClientCallCallID, toolCallID)...)
	out = append(out, pbStrField(cursorClientCallName, toolName)...)
	out = append(out, pbStrField(cursorClientCallRawArgs, rawArgs)...)
	if toolIndex == 0 {
		toolIndex = 1
	}
	out = append(out, pbVarintField(cursorClientCallToolIndex, toolIndex)...)
	if modelCallID != "" {
		out = append(out, pbStrField(cursorClientCallModelCallID, modelCallID)...)
	}
	return out
}

// cursorEncodeToolResult encodes ConversationMessage.ToolResult with the
// full nested result/call structure (upstream encodeToolResult).
func cursorEncodeToolResult(tr cursorToolResult) []byte {
	rawName := tr.ToolName
	if rawName == "" {
		rawName = tr.Name
	}
	toolName := cursorFormatToolName(rawName)
	rawArgs := tr.RawArgs
	if rawArgs == "" {
		rawArgs = "{}"
	}
	resultContent := tr.ResultContent
	if resultContent == "" {
		resultContent = tr.Result
	}
	toolCallID, modelCallID := cursorParseToolID(tr.ToolCallID)
	toolIndex := uint64(tr.ToolIndex)
	if toolIndex == 0 {
		toolIndex = uint64(tr.Index)
	}
	serverName, selectedTool := cursorParseToolName(toolName)

	out := pbStrField(cursorToolResultCallID, toolCallID)
	out = append(out, pbStrField(cursorToolResultName, toolName)...)
	if toolIndex == 0 {
		toolIndex = 1
	}
	out = append(out, pbVarintField(cursorToolResultIndex, toolIndex)...)
	if modelCallID != "" {
		out = append(out, pbStrField(cursorToolResultModelCallID, modelCallID)...)
	}
	out = append(out, pbStrField(cursorToolResultRawArgs, rawArgs)...)
	out = append(out, pbLenField(cursorToolResultResult,
		cursorEncodeClientSideToolV2Result(toolCallID, modelCallID, selectedTool, resultContent, toolIndex))...)
	out = append(out, pbLenField(cursorToolResultToolCall,
		cursorEncodeClientSideToolV2Call(toolCallID, toolName, selectedTool, serverName, rawArgs, modelCallID, toolIndex))...)
	return out
}

func cursorEncodeMessage(content, messageID string, role int, isLast, hasTools bool, toolResults []cursorToolResult) []byte {
	out := pbStrField(cursorMsgContent, content)
	out = append(out, pbVarintField(cursorMsgRole, uint64(role))...)
	out = append(out, pbStrField(cursorMsgID, messageID)...)
	for _, tr := range toolResults {
		out = append(out, pbLenField(cursorMsgToolResults, cursorEncodeToolResult(tr))...)
	}
	agentic := uint64(0)
	mode := uint64(cursorModeChat)
	if hasTools {
		agentic = 1
		mode = cursorModeAgent
	}
	out = append(out, pbVarintField(cursorMsgIsAgentic, agentic)...)
	out = append(out, pbVarintField(cursorMsgUnifiedMode, mode)...)
	if isLast && hasTools {
		out = append(out, pbLenField(cursorMsgSupportedTool, pbAppendVarint(nil, 1))...)
	}
	return out
}

func cursorEncodeInstruction(text string) []byte {
	if text == "" {
		return nil
	}
	return pbStrField(cursorInstructionText, text)
}

func cursorEncodeModel(modelName string) []byte {
	out := pbStrField(cursorModelName, modelName)
	return append(out, pbLenField(cursorModelEmpty, nil)...)
}

func cursorEncodeSetting() []byte {
	unknown6 := pbLenField(cursorSetting6Field1, nil)
	unknown6 = append(unknown6, pbLenField(cursorSetting6Field2, nil)...)
	out := pbStrField(cursorSettingPath, "cursor\\aisettings")
	out = append(out, pbLenField(cursorSettingUnknown, nil)...)
	out = append(out, pbLenField(cursorSettingUnknown6, unknown6)...)
	out = append(out, pbVarintField(cursorSettingUnknown8, 1)...)
	return append(out, pbVarintField(cursorSettingUnknown9, 1)...)
}

// cursorGOOS maps runtime.GOOS onto Cursor's client-os spelling.
func cursorGOOS() string {
	switch runtime.GOOS {
	case "windows":
		return "windows"
	case "darwin":
		return "macos"
	default:
		return runtime.GOOS
	}
}

// cursorGOARCH maps runtime.GOARCH onto Cursor's client-arch spelling
// (upstream reads process.arch).
func cursorGOARCH() string {
	switch runtime.GOARCH {
	case "amd64":
		return "x64"
	case "arm64":
		return "aarch64"
	default:
		return runtime.GOARCH
	}
}

func cursorEncodeMetadata(now time.Time) []byte {
	out := pbStrField(cursorMetaPlatform, cursorGOOS())
	out = append(out, pbStrField(cursorMetaArch, cursorGOARCH())...)
	out = append(out, pbStrField(cursorMetaVersion, "v20.0.0")...)
	out = append(out, pbStrField(cursorMetaCWD, "/")...)
	return append(out, pbStrField(cursorMetaTimestamp, now.UTC().Format("2006-01-02T15:04:05.000Z07:00"))...)
}

func cursorEncodeMessageID(messageID string, role int) []byte {
	out := pbStrField(cursorMsgIDID, messageID)
	return append(out, pbVarintField(cursorMsgIDRole, uint64(role))...)
}

func cursorEncodeMCPTool(t cursorTool) []byte {
	var out []byte
	if t.Function.Name != "" {
		out = append(out, pbStrField(cursorMCPToolName, t.Function.Name)...)
	}
	if t.Function.Description != "" {
		out = append(out, pbStrField(cursorMCPToolDesc, t.Function.Description)...)
	}
	if len(bytes.TrimSpace(t.Function.Parameters)) > 0 && !bytes.Equal(bytes.TrimSpace(t.Function.Parameters), []byte("null")) {
		out = append(out, pbStrField(cursorMCPToolParams, string(t.Function.Parameters))...)
	}
	return append(out, pbStrField(cursorMCPToolServer, "custom")...)
}

// cursorNormalizeMessages converts an OpenAI-shaped turn list into
// upstream's internal shape: role:"tool" turns become one assistant
// message carrying the merged tool results, and an assistant message that
// carries both tool_calls and tool_results is split in two (upstream
// encodeRequest's guardrail).
func cursorNormalizeMessages(msgs []cursorChatMessage) []cursorChatMessage {
	var out []cursorChatMessage
	for i := 0; i < len(msgs); i++ {
		m := msgs[i]
		if m.Role == "tool" {
			results := append([]cursorToolResult(nil), m.ToolResults...)
			results = append(results, cursorToolResult{
				ToolCallID:    m.ToolCallID,
				ToolName:      m.Name,
				ResultContent: cursorContentText(m.Content),
			})
			// Merge consecutive tool turns into one results message.
			if n := len(out); n > 0 && out[n-1].Role == "assistant" && len(out[n-1].ToolResults) > 0 && out[n-1].Content == nil {
				out[n-1].ToolResults = append(out[n-1].ToolResults, results...)
				continue
			}
			out = append(out, cursorChatMessage{Role: "assistant", ToolResults: results})
			continue
		}
		if m.Role == "assistant" && len(m.ToolCalls) > 0 && len(m.ToolResults) > 0 {
			callsOnly := m
			callsOnly.ToolResults = nil
			out = append(out, callsOnly)
			out = append(out, cursorChatMessage{Role: "assistant", ToolResults: m.ToolResults})
			continue
		}
		out = append(out, m)
	}
	return out
}

// cursorBuildChatRequest encodes StreamUnifiedChatRequestWithTools.request
// (upstream encodeRequest).
func cursorBuildChatRequest(msgs []cursorChatMessage, model string, tools []cursorTool, reasoningEffort string, forceAgentMode bool, uuidFn func() string, now time.Time) []byte {
	hasTools := len(tools) > 0
	isAgentic := hasTools || forceAgentMode
	normalized := cursorNormalizeMessages(msgs)

	var messages [][]byte
	type msgIDEntry struct {
		id   string
		role int
	}
	var messageIDs []msgIDEntry
	for i, m := range normalized {
		role := cursorRoleAssistant
		if m.Role == "user" {
			role = cursorRoleUser
		}
		id := uuidFn()
		isLast := i == len(normalized)-1
		messages = append(messages, cursorEncodeMessage(
			cursorContentText(m.Content), id, role, isLast, hasTools, m.ToolResults))
		messageIDs = append(messageIDs, msgIDEntry{id: id, role: role})
	}

	thinking := cursorThinkingUnspecified
	switch reasoningEffort {
	case "medium":
		thinking = cursorThinkingMedium
	case "high":
		thinking = cursorThinkingHigh
	}

	var out []byte
	for _, mb := range messages {
		out = append(out, pbLenField(cursorReqMessages, mb)...)
	}
	out = append(out, pbVarintField(cursorReqUnknown2, 1)...)
	out = append(out, pbLenField(cursorReqInstruction, cursorEncodeInstruction(""))...)
	out = append(out, pbVarintField(cursorReqUnknown4, 1)...)
	out = append(out, pbLenField(cursorReqModel, cursorEncodeModel(model))...)
	out = append(out, pbLenField(cursorReqWebTool, nil)...)
	out = append(out, pbVarintField(cursorReqUnknown13, 1)...)
	out = append(out, pbLenField(cursorReqSetting, cursorEncodeSetting())...)
	out = append(out, pbVarintField(cursorReqUnknown19, 1)...)
	out = append(out, pbStrField(cursorReqConversation, uuidFn())...)
	out = append(out, pbLenField(cursorReqMetadata, cursorEncodeMetadata(now))...)
	agentic := uint64(0)
	mode := uint64(cursorModeChat)
	disableTools := uint64(1)
	modeName := "Ask"
	if isAgentic {
		agentic = 1
		mode = cursorModeAgent
		disableTools = 0
		modeName = "Agent"
	}
	out = append(out, pbVarintField(cursorReqIsAgentic, agentic)...)
	if isAgentic {
		out = append(out, pbLenField(cursorReqSupportedToo, pbAppendVarint(nil, 1))...)
	}
	for _, mid := range messageIDs {
		out = append(out, pbLenField(cursorReqMessageIDs, cursorEncodeMessageID(mid.id, mid.role))...)
	}
	for _, t := range tools {
		out = append(out, pbLenField(cursorReqMCPTools, cursorEncodeMCPTool(t))...)
	}
	out = append(out, pbVarintField(cursorReqLargeContext, 0)...)
	out = append(out, pbVarintField(cursorReqUnknown38, 0)...)
	out = append(out, pbVarintField(cursorReqUnifiedMode, mode)...)
	out = append(out, pbLenField(cursorReqUnknown47, nil)...)
	out = append(out, pbVarintField(cursorReqDisableTools, disableTools)...)
	out = append(out, pbVarintField(cursorReqThinkingLevel, uint64(thinking))...)
	out = append(out, pbVarintField(cursorReqUnknown51, 0)...)
	out = append(out, pbVarintField(cursorReqUnknown53, 1)...)
	return append(out, pbStrField(cursorReqModeName, modeName)...)
}

// cursorBuildChatBody frames the chat request for the Connect endpoint.
func cursorBuildChatBody(msgs []cursorChatMessage, model string, tools []cursorTool, reasoningEffort string, forceAgentMode bool, uuidFn func() string, now time.Time) []byte {
	req := cursorBuildChatRequest(msgs, model, tools, reasoningEffort, forceAgentMode, uuidFn, now)
	return cursorWrapFrame(pbLenField(cursorReqRequest, req))
}

// ─── Response decoding (upstream extractTextFromResponse) ───────────────────

// cursorToolCallEvent is one decoded ClientSideToolV2Call.
type cursorToolCallEvent struct {
	ID     string
	Name   string
	Args   string
	IsLast bool
}

// cursorFrameResult is one decoded response frame.
type cursorFrameResult struct {
	Text     string
	Thinking string
	ToolCall *cursorToolCallEvent
}

func cursorExtractToolCall(data []byte) *cursorToolCallEvent {
	msg := pbDecode(data)
	var id, name, rawArgs string
	var isLast bool
	if f, ok := pbFirst(msg, cursorToolID); ok {
		id = strings.SplitN(f.Str(), "\n", 2)[0]
	}
	name = pbFirstStr(msg, cursorToolName)
	if v := pbFirstVarint(msg, cursorToolIsLast); v != 0 {
		isLast = true
	}
	if f, ok := pbFirst(msg, cursorToolMCPParam); ok {
		mcp := pbDecode(f.Val)
		if tf, ok := pbFirst(mcp, cursorMCPToolsList); ok {
			tool := pbDecode(tf.Val)
			if n := pbFirstStr(tool, cursorMCPNestedName); n != "" {
				name = n
			}
			if p := pbFirstStr(tool, cursorMCPNestedParams); p != "" {
				rawArgs = p
			}
		}
	}
	if rawArgs == "" {
		rawArgs = pbFirstStr(msg, cursorToolRawArgs)
	}
	if id == "" || name == "" {
		return nil
	}
	if rawArgs == "" {
		rawArgs = "{}"
	}
	return &cursorToolCallEvent{ID: id, Name: name, Args: rawArgs, IsLast: isLast}
}

// cursorExtractFrame decodes one response payload into text/thinking/tool
// call (upstream extractTextFromResponse; the JSON-error frame guard runs
// before this, in the lane).
func cursorExtractFrame(payload []byte) cursorFrameResult {
	fields := pbDecode(payload)
	if f, ok := pbFirst(fields, cursorRespToolCall); ok {
		if tc := cursorExtractToolCall(f.Val); tc != nil {
			return cursorFrameResult{ToolCall: tc}
		}
	}
	if f, ok := pbFirst(fields, cursorRespResponse); ok {
		nested := pbDecode(f.Val)
		text := pbFirstStr(nested, cursorRespText)
		var thinking string
		if tf, ok := pbFirst(nested, cursorRespThinking); ok {
			thinking = pbFirstStr(pbDecode(tf.Val), cursorThinkText)
		}
		if text != "" || thinking != "" {
			return cursorFrameResult{Text: text, Thinking: thinking}
		}
	}
	return cursorFrameResult{}
}

// cursorFrameError is the JSON error document a non-protobuf frame can
// carry (upstream createErrorResponse).
type cursorFrameError struct {
	Error struct {
		Message string `json:"message"`
		Code    string `json:"code"`
		Details []struct {
			Debug struct {
				Error   string `json:"error"`
				Details struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				} `json:"details"`
			} `json:"debug"`
		} `json:"details"`
	} `json:"error"`
}

// cursorFrameErrorMessage extracts the message and rate-limit flag from an
// error frame payload.
func cursorFrameErrorMessage(payload []byte) (string, bool, bool) {
	var doc cursorFrameError
	if err := jsonv2.Unmarshal(payload, &doc); err != nil || doc.Error.Message == "" && len(doc.Error.Details) == 0 {
		return "", false, false
	}
	msg := ""
	if len(doc.Error.Details) > 0 {
		d := doc.Error.Details[0].Debug
		msg = d.Details.Title
		if msg == "" {
			msg = d.Details.Detail
		}
	}
	if msg == "" {
		msg = doc.Error.Message
	}
	if msg == "" {
		msg = "API Error"
	}
	return msg, doc.Error.Code == "resource_exhausted", true
}

// cursorLooksLikeErrorFrame reports whether a payload is a JSON error
// document (the byte guard upstream applies before protobuf decode).
func cursorLooksLikeErrorFrame(payload []byte) bool {
	if len(payload) == 0 || payload[0] != '{' {
		return false
	}
	return bytes.Contains(payload, []byte(`"error"`))
}

// ─── Usage estimate (upstream estimateUsage for OPENAI) ─────────────────────

// cursorEstimateUsage renders the estimated usage block the final chunk and
// the non-stream completion carry: ~4 chars per token over the request body
// for the prompt and over the answer for the completion, plus the 2000-token
// buffer upstream applies.
func cursorEstimateUsage(bodyLen, contentLen int) map[string]any {
	prompt := 0
	if bodyLen > 0 {
		prompt = (bodyLen + 3) / 4
	}
	completion := 0
	if contentLen > 0 {
		completion = contentLen / 4
		if completion == 0 {
			completion = 1
		}
	}
	return map[string]any{
		"prompt_tokens":     prompt + 2000,
		"completion_tokens": completion + 2000,
		"total_tokens":      prompt + completion + 4000,
		"estimated":         true,
	}
}
