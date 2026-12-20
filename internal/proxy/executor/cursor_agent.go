package executor

// Cursor AgentService lane: agent.v1.AgentService/Run over an HTTP/2
// duplex stream (port of open-sse/executors/cursor.js at upstream
// decolua/9router 0518d09cb91816afb82149ea0deecdc464f8203a). The endpoint
// is h2-only and fully duplex: the run frame opens the turn, and the
// server's key-value and exec-server messages are acked mid-stream, so the
// lane reads and writes the same HTTP/2 request body.

import (
	"errors"

	"bytes"
	"context"
	"encoding/binary"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/proxy/cursorsession"
	"9router/proxy/internal/translator"
)

// AgentService field numbers (upstream executor.js + cursorProtobuf.js).
const (
	cursorAgentRunRequest = 1

	cursorRunConversationState = 1
	cursorRunConversationAct   = 2
	cursorRunModelDetails      = 3
	cursorRunMCPTools          = 4
	cursorRunRequestedModel    = 9

	cursorActionUserMessage  = 1
	cursorActionHistory      = 7
	cursorUserMessageText    = 1
	cursorUserMessageID      = 2
	cursorUserMessageContext = 3
	cursorUserMessageMode    = 4

	cursorHistoryUser       = 1
	cursorHistoryAssistant  = 2
	cursorHistoryContent    = 1
	cursorHistoryContentTxt = 1

	cursorRequestedModelName      = 1
	cursorRequestedModelExplicit  = 7
	cursorRequestedModelParameter = 3
	cursorParamKey                = 1
	cursorParamValue              = 2

	cursorModelDetailsName      = 1
	cursorModelDetailsDisplayID = 3
	cursorModelDetailsDisplayNm = 4

	cursorAgentToolName     = 1
	cursorAgentMCPToolEntry = 1
	cursorAgentToolDesc     = 2
	cursorAgentToolSchema   = 3
	cursorAgentToolProvider = 4
	cursorAgentToolToolName = 5

	cursorServerInteraction = 1
	cursorServerExec        = 2
	cursorServerKV          = 4

	cursorInteractionTextDelta     = 1
	cursorInteractionThinkingDelta = 4
	cursorInteractionFinish        = 14
	cursorDeltaText                = 1

	cursorExecID      = 1
	cursorExecExecID  = 15
	cursorExecContext = 10
	cursorExecMCPCall = 11

	cursorKVId       = 1
	cursorKVGet      = 2
	cursorKVSet      = 3
	cursorKVMetadata = 4

	cursorMCPArgsName     = 1
	cursorMCPArgsEntry    = 2
	cursorMCPArgsCallID   = 3
	cursorMCPArgsToolName = 5

	cursorValueNull   = 1
	cursorValueNumber = 2
	cursorValueString = 3
	cursorValueBool   = 4
	cursorValueStruct = 5
	cursorValueList   = 6
	cursorStructField = 1
	cursorStructKey   = 1
	cursorStructValue = 2
	cursorListItem    = 1

	cursorAgentToolResultUnsupported = "Tool not available in this environment. Use the MCP tools provided instead."
)

// cursorAgentEvent is one decoded AgentService stream event.
type cursorAgentEvent struct {
	Text     string
	Thinking string
	ToolCall *cursorToolCallEvent
}

// Agent wire helpers (upstream agentString/agentMessage/agentBool).

func cursorAgentString(field int, value string) []byte {
	return pbStrField(field, value)
}

func cursorAgentMessage(field int, value []byte) []byte {
	return pbLenField(field, value)
}

func cursorAgentBool(field int, v bool) []byte {
	if v {
		return pbVarintField(field, 1)
	}
	return pbVarintField(field, 0)
}

// cursorAgentValue encodes a Go value as google.protobuf.Value (upstream
// encodeAgentValue).
func cursorAgentValue(v any) []byte {
	switch val := v.(type) {
	case nil:
		return pbVarintField(cursorValueNull, 0)
	case bool:
		if val {
			return pbVarintField(cursorValueBool, 1)
		}
		return pbVarintField(cursorValueBool, 0)
	case float64:
		return pbFixed64Field(cursorValueNumber, math.Float64bits(val))
	case int:
		return pbFixed64Field(cursorValueNumber, math.Float64bits(float64(val)))
	case string:
		return pbStrField(cursorValueString, val)
	case []any:
		var items []byte
		for _, item := range val {
			items = append(items, pbLenField(cursorListItem, cursorAgentValue(item))...)
		}
		return pbLenField(cursorValueList, items)
	case map[string]any:
		var entries []byte
		for k, item := range val {
			entry := pbStrField(cursorStructKey, k)
			entry = append(entry, pbLenField(cursorStructValue, cursorAgentValue(item))...)
			entries = append(entries, pbLenField(cursorStructField, entry)...)
		}
		return pbLenField(cursorValueStruct, entries)
	default:
		return pbStrField(cursorValueString, "")
	}
}

// cursorAgentToolParameters renders a tool schema as the wire text the
// schema field carries (JSON, byte-preserving).
func cursorAgentToolParameters(raw []byte) string {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return ""
	}
	return s
}

// cursorAgentValueJSON encodes a JSON document as google.protobuf.Value,
// preserving key order (the wire shape upstream produces from
// JSON.stringify; a Go map would randomize it).
func cursorAgentValueJSON(raw []byte) []byte {
	dec := jsontext.NewDecoder(bytes.NewReader(raw))
	v, err := cursorReadAgentValue(dec)
	if err != nil {
		return pbVarintField(cursorValueNull, 0)
	}
	return v
}

func cursorReadAgentValue(dec *jsontext.Decoder) ([]byte, error) {
	tok, err := dec.ReadToken()
	if err != nil {
		return nil, err
	}
	switch tok.Kind() {
	case '"':
		return pbStrField(cursorValueString, tok.String()), nil
	case '0':
		f, ferr := strconv.ParseFloat(tok.String(), 64)
		if ferr != nil {
			return pbFixed64Field(cursorValueNumber, 0), nil
		}
		return pbFixed64Field(cursorValueNumber, math.Float64bits(f)), nil
	case 't', 'f':
		if tok.Bool() {
			return pbVarintField(cursorValueBool, 1), nil
		}
		return pbVarintField(cursorValueBool, 0), nil
	case 'n':
		return pbVarintField(cursorValueNull, 0), nil
	case '{':
		var entries []byte
		for dec.PeekKind() != '}' {
			keyTok, kerr := dec.ReadToken()
			if kerr != nil {
				return nil, kerr
			}
			key := keyTok.String()
			val, verr := cursorReadAgentValue(dec)
			if verr != nil {
				return nil, verr
			}
			entry := pbStrField(cursorStructKey, key)
			entry = append(entry, pbLenField(cursorStructValue, val)...)
			entries = append(entries, pbLenField(cursorStructField, entry)...)
		}
		if _, eerr := dec.ReadToken(); eerr != nil { // closing brace
			return nil, eerr
		}
		return pbLenField(cursorValueStruct, entries), nil
	case '[':
		var items []byte
		for dec.PeekKind() != ']' {
			val, verr := cursorReadAgentValue(dec)
			if verr != nil {
				return nil, verr
			}
			items = append(items, pbLenField(cursorListItem, val)...)
		}
		if _, eerr := dec.ReadToken(); eerr != nil { // closing bracket
			return nil, eerr
		}
		return pbLenField(cursorValueList, items), nil
	}
	return pbVarintField(cursorValueNull, 0), nil
}

// cursorEncodeAgentMCPTool encodes agent.v1.McpToolDefinition.
func cursorEncodeAgentMCPTool(t cursorTool) []byte {
	out := pbStrField(cursorAgentToolName, t.Function.Name)
	if t.Function.Description != "" {
		out = append(out, pbStrField(cursorAgentToolDesc, t.Function.Description)...)
	}
	if params := cursorAgentToolParameters(t.Function.Parameters); params != "" {
		out = append(out, pbLenField(cursorAgentToolSchema, cursorAgentValueJSON(t.Function.Parameters))...)
	}
	out = append(out, pbStrField(cursorAgentToolProvider, "9router")...)
	return append(out, pbStrField(cursorAgentToolToolName, t.Function.Name)...)
}

// cursorEncodeAgentMCPTools encodes AgentRunRequest.mcp_tools.
func cursorEncodeAgentMCPTools(tools []cursorTool) []byte {
	if len(tools) == 0 {
		return nil
	}
	var out []byte
	for _, t := range tools {
		// RunRequest.mcp_tools (field 4) holds one field-1 entry per tool.
		out = append(out, pbLenField(cursorRunMCPTools, pbLenField(cursorAgentMCPToolEntry, cursorEncodeAgentMCPTool(t)))...)
	}
	return out
}

// cursorAgentHistoryText renders one history turn's text, folding tool
// calls and tool results into the text the way upstream encodeHistoryMessage
// does (AgentService speaks a flattened text history).
func cursorAgentHistoryText(m cursorChatMessage) string {
	content := cursorContentText(m.Content)
	var extras []string
	if m.Role == "assistant" {
		for _, tc := range m.ToolCalls {
			args := tc.Function.Arguments
			if args == "" {
				args = "{}"
			}
			extras = append(extras, "[tool_call id="+tc.ID+" name="+tc.Function.Name+" args="+args+"]")
		}
	}
	if m.Role == "tool" {
		extras = append(extras, "[tool_result id="+m.ToolCallID+"]")
	}
	parts := append([]string{content}, extras...)
	var kept []string
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, "\n")
}

func cursorEncodeAgentHistoryMessage(m cursorChatMessage) []byte {
	text := cursorAgentString(cursorHistoryContentTxt, cursorAgentHistoryText(m))
	inner := cursorAgentMessage(cursorHistoryContent, text)
	inner = cursorAgentMessage(cursorHistoryContent, inner)
	if m.Role == "assistant" {
		return cursorAgentMessage(cursorHistoryAssistant, inner)
	}
	return cursorAgentMessage(cursorHistoryUser, inner)
}

// cursorBuildAgentRunFrame encodes the AgentClientMessage.run_request frame
// (upstream buildAgentRunFrame). custom_system_prompt (field 8) makes
// AgentService answer an empty turn, so system text folds into the current
// user message instead.
func cursorBuildAgentRunFrame(msgs []cursorChatMessage, model string, tools []cursorTool, reasoningEffort string, uuidFn func() string) []byte {
	var system []string
	var chatMessages []cursorChatMessage
	for _, m := range msgs {
		if m.Role == "system" {
			if t := cursorContentText(m.Content); t != "" {
				system = append(system, t)
			}
			continue
		}
		chatMessages = append(chatMessages, m)
	}
	systemText := strings.Join(system, "\n\n")

	currentIndex := -1
	for i, m := range chatMessages {
		if m.Role == "user" {
			currentIndex = i
		}
	}
	var current cursorChatMessage
	if currentIndex >= 0 {
		current = chatMessages[currentIndex]
	} else if len(chatMessages) > 0 {
		current = chatMessages[len(chatMessages)-1]
	}
	var history []cursorChatMessage
	if currentIndex >= 0 {
		history = chatMessages[:currentIndex]
	}

	rawUser := cursorContentText(current.Content)
	if rawUser == "" {
		rawUser = "Continue."
	}
	userText := rawUser
	if systemText != "" {
		userText = systemText + "\n\n" + rawUser
	}

	userMessage := cursorAgentString(cursorUserMessageText, userText)
	userMessage = append(userMessage, cursorAgentString(cursorUserMessageID, uuidFn())...)
	userMessage = append(userMessage, cursorAgentMessage(cursorUserMessageContext, nil)...)
	userMessage = append(userMessage, pbVarintField(cursorUserMessageMode, 1)...)
	userAction := cursorAgentMessage(cursorActionUserMessage, userMessage)

	if len(history) > 0 {
		var hist []byte
		for _, m := range history {
			// Each entry rides field 1 of the history list regardless of
			// role; the entry itself carries user(1)/assistant(2).
			hist = append(hist, pbLenField(cursorHistoryUser, cursorEncodeAgentHistoryMessage(m))...)
		}
		// The whole history is ONE message under field 7.
		userAction = append(userAction, pbLenField(cursorActionHistory, hist)...)
	}
	conversationAction := cursorAgentMessage(cursorActionUserMessage, userAction)

	requestedModel := cursorAgentString(cursorRequestedModelName, model)
	requestedModel = append(requestedModel, cursorAgentBool(cursorRequestedModelExplicit, true)...)
	effort := strings.ToLower(strings.TrimSpace(reasoningEffort))
	switch effort {
	case "ultra":
		effort = "max"
	case "minimal":
		effort = "low"
	}
	if effort != "" && effort != "none" {
		key := "effort"
		if strings.Contains(strings.ToLower(model), "gpt-") {
			key = "reasoning"
		}
		param := cursorAgentString(cursorParamKey, key)
		param = append(param, cursorAgentString(cursorParamValue, effort)...)
		requestedModel = append(requestedModel, cursorAgentMessage(cursorRequestedModelParameter, param)...)
	}
	modelDetails := cursorAgentString(cursorModelDetailsName, model)
	modelDetails = append(modelDetails, cursorAgentString(cursorModelDetailsDisplayID, model)...)
	modelDetails = append(modelDetails, cursorAgentString(cursorModelDetailsDisplayNm, model)...)

	runRequest := cursorAgentMessage(cursorRunConversationState, nil)
	runRequest = append(runRequest, cursorAgentMessage(cursorRunConversationAct, conversationAction)...)
	runRequest = append(runRequest, cursorAgentMessage(cursorRunModelDetails, modelDetails)...)
	if mcp := cursorEncodeAgentMCPTools(tools); len(mcp) > 0 {
		runRequest = append(runRequest, mcp...)
	}
	runRequest = append(runRequest, cursorAgentMessage(cursorRunRequestedModel, requestedModel)...)
	return cursorWrapFrame(cursorAgentMessage(cursorAgentRunRequest, runRequest))
}

// cursorTailOnlyMessages drops a wedged long session to its tail, keeping
// the system messages that are not the gateway's own note (upstream
// tailOnlyCursorMessages).
func cursorTailOnlyMessages(msgs []cursorChatMessage) []cursorChatMessage {
	if len(msgs) == 0 {
		return msgs
	}
	var system, chat []cursorChatMessage
	for _, m := range msgs {
		if m.Role == "system" && !strings.Contains(cursorContentText(m.Content), "[9router]") {
			system = append(system, m)
			continue
		}
		if m.Role != "system" {
			chat = append(chat, m)
		}
	}
	anchor := len(chat) - 1
	for i := len(chat) - 1; i >= 0; i-- {
		if chat[i].Role == "user" || chat[i].Role == "tool" {
			anchor = i
			break
		}
	}
	tailStart := anchor
	if anchor > 0 && chat[anchor-1].Role == "assistant" {
		tailStart = anchor - 1
	}
	note := "[9router] Long session: " + cursorItoa(len(msgs)) + " messages trimmed to the latest turn. Answer the current request; re-read files if needed."
	out := append([]cursorChatMessage{{Role: "system", Content: note}}, system...)
	if tailStart < 0 {
		tailStart = 0
	}
	return append(out, chat[tailStart:]...)
}

func cursorItoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// ─── Duplex session ─────────────────────────────────────────────────────────

// cursorAgentSession is one open AgentService stream.
type cursorAgentSession struct {
	resp   *http.Response
	pw     *io.PipeWriter
	writes chan []byte
	done   chan struct{}
}

// openCursorAgentSession opens the stream and writes the run frame.
func openCursorAgentSession(ctx context.Context, client *http.Client, headers http.Header, frame []byte) (*cursorAgentSession, error) {
	pr, pw := io.Pipe()
	hreq, err := cursorNewRequest(ctx, cursorAgentTargetURL, headers, nil)
	if err != nil {
		_ = pw.Close()
		return nil, err
	}
	hreq.Body = pr
	hreq.ContentLength = -1
	// The run frame must flow before Do returns: the server's first read
	// waits on the request body while Do waits on the response headers,
	// so writing the frame after Do would deadlock the pair.
	go func() { _, _ = pw.Write(frame) }()
	resp, err := client.Do(hreq) //nolint:bodyclose // the duplex session owns the body; cursorAgentSession.close releases it
	if err != nil {
		_ = pw.CloseWithError(err)
		return nil, err
	}
	sess := &cursorAgentSession{
		resp:   resp,
		pw:     pw,
		writes: make(chan []byte, 32),
		done:   make(chan struct{}),
	}
	go sess.writeLoop()
	return sess, nil
}

func (s *cursorAgentSession) writeLoop() {
	for {
		select {
		case frame := <-s.writes:
			if _, err := s.pw.Write(frame); err != nil {
				return
			}
		case <-s.done:
			return
		}
	}
}

// write enqueues a frame for the server; it never blocks the read loop.
func (s *cursorAgentSession) write(frame []byte) {
	select {
	case s.writes <- frame:
	case <-s.done:
	case <-time.After(10 * time.Second):
	}
}

func (s *cursorAgentSession) close() error {
	select {
	case <-s.done:
	default:
		close(s.done)
	}
	_ = s.pw.Close()
	return s.resp.Body.Close()
}

// ─── Exec / KV acks ─────────────────────────────────────────────────────────

// cursorExecIDs reads an ExecServerMessage's id and exec id.
func cursorExecIDs(msg []pbField) (uint64, string) {
	id := pbFirstVarint(msg, cursorExecID)
	execID := pbFirstStr(msg, cursorExecExecID)
	return id, execID
}

func cursorWrapExecClientMessage(execMsgID uint64, execID string, resultField int, resultPayload []byte) []byte {
	var parts []byte
	if execMsgID != 0 {
		parts = pbVarintField(cursorExecID, execMsgID)
	}
	parts = append(parts, pbStrField(cursorExecExecID, execID)...)
	parts = append(parts, pbLenField(resultField, resultPayload)...)
	return cursorWrapFrame(cursorAgentMessage(cursorServerExec, parts))
}

// cursorRequestContextAck answers AgentService's IDE-context request with
// an empty success (upstream createRequestContextResponse).
func cursorRequestContextAck(msg []pbField) []byte {
	id, execID := cursorExecIDs(msg)
	success := cursorAgentMessage(cursorExecContext, nil)
	return cursorWrapExecClientMessage(id, execID, cursorExecContext, success)
}

// cursorExecResultField maps an ExecServerMessage variant onto the client
// result field (upstream EXEC_RESULT_FIELD).
func cursorExecResultField(variant int) int {
	switch variant {
	case 2, 3, 4, 5, 7, 8, 9, 16, 20, 23:
		return variant
	}
	return 0
}

// cursorRejectExecRequest refuses an IDE builtin exec request so the model
// can continue with MCP tools instead of stalling the stream (upstream
// rejectExecRequest).
func cursorRejectExecRequest(msg []pbField) []byte {
	id, execID := cursorExecIDs(msg)
	variant := 0
	for _, f := range msg {
		if f.Num != cursorExecID && f.Num != cursorExecExecID {
			variant = f.Num
			break
		}
	}
	resultField := cursorExecResultField(variant)
	if resultField == 0 {
		return nil
	}
	if variant == 9 {
		// Diagnostics has no rejected variant; empty success unblocks it.
		return cursorWrapExecClientMessage(id, execID, 9, nil)
	}
	rejected := cursorAgentMessage(2, cursorAgentString(2, cursorAgentToolResultUnsupported))
	return cursorWrapExecClientMessage(id, execID, resultField, rejected)
}

// cursorEncodeKVClientMessage acks a KvServerMessage get/set.
func cursorEncodeKVClientMessage(kvID uint64, resultField int, resultPayload, metadata []byte) []byte {
	var parts []byte
	if kvID != 0 {
		parts = pbVarintField(cursorKVId, kvID)
	}
	parts = append(parts, pbLenField(resultField, resultPayload)...)
	if len(metadata) > 0 {
		parts = append(parts, pbLenField(cursorKVMetadata, metadata)...)
	}
	return cursorWrapFrame(cursorAgentMessage(cursorServerKV, parts))
}

// cursorDecodeMCPArgs decodes an MCP tool call's args map (upstream
// decodeMcpArgs).
func cursorDecodeMCPArgs(b []byte) (name, callID, toolName string, args map[string]any) {
	msg := pbDecode(b)
	args = map[string]any{}
	for _, f := range msg {
		if f.Num != cursorMCPArgsEntry {
			continue
		}
		pair := pbDecode(f.Val)
		key := pbFirstStr(pair, cursorStructKey)
		if key == "" {
			continue
		}
		args[key] = cursorDecodeAgentValue(pbFirstRaw(pair, cursorStructValue))
	}
	name = pbFirstStr(msg, cursorMCPArgsName)
	callID = pbFirstStr(msg, cursorMCPArgsCallID)
	toolName = pbFirstStr(msg, cursorMCPArgsToolName)
	return name, callID, toolName, args
}

func pbFirstRaw(fields []pbField, num int) []byte {
	if f, ok := pbFirst(fields, num); ok {
		return f.Val
	}
	return nil
}

// cursorDecodeAgentValue decodes google.protobuf.Value bytes back to a Go
// value (upstream decodeAgentValue).
func cursorDecodeAgentValue(b []byte) any {
	fields := pbDecode(b)
	if _, ok := pbFirst(fields, cursorValueNull); ok {
		return nil
	}
	if _, ok := pbFirst(fields, cursorValueBool); ok {
		return pbFirstVarint(fields, cursorValueBool) != 0
	}
	if f, ok := pbFirst(fields, cursorValueNumber); ok && len(f.Val) == 8 {
		return binary.LittleEndian.Uint64(f.Val)
	}
	if s := pbFirstStr(fields, cursorValueString); s != "" {
		return s
	}
	if f, ok := pbFirst(fields, cursorValueStruct); ok {
		out := map[string]any{}
		for _, entry := range pbDecode(f.Val) {
			if entry.Num != cursorStructField {
				continue
			}
			pair := pbDecode(entry.Val)
			key := pbFirstStr(pair, cursorStructKey)
			if key != "" {
				out[key] = cursorDecodeAgentValue(pbFirstRaw(pair, cursorStructValue))
			}
		}
		return out
	}
	if f, ok := pbFirst(fields, cursorValueList); ok {
		var list []any
		for _, item := range pbDecode(f.Val) {
			if item.Num == cursorListItem {
				list = append(list, cursorDecodeAgentValue(item.Val))
			}
		}
		return list
	}
	return nil
}

// cursorDecodeAgentFrame decodes one AgentServerMessage payload into the
// events the lane acts on, writing the acks the stream needs onto the
// session.
func cursorDecodeAgentFrame(payload []byte, sess *cursorAgentSession) (cursorAgentEvent, bool) {
	var ev cursorAgentEvent
	fields := pbDecode(payload)
	if f, ok := pbFirst(fields, cursorServerInteraction); ok {
		update := pbDecode(f.Val)
		if tf, ok := pbFirst(update, cursorInteractionTextDelta); ok {
			ev.Text = pbFirstStr(pbDecode(tf.Val), cursorDeltaText)
		}
		if tf, ok := pbFirst(update, cursorInteractionThinkingDelta); ok {
			ev.Thinking = pbFirstStr(pbDecode(tf.Val), cursorDeltaText)
		}
		if _, ok := pbFirst(update, cursorInteractionFinish); ok {
			// Unsigned reasoning, upstream-only for Anthropic clients:
			// end the turn.
			return ev, true
		}
		return ev, false
	}
	if f, ok := pbFirst(fields, cursorServerKV); ok {
		kv := pbDecode(f.Val)
		id := pbFirstVarint(kv, cursorKVId)
		metadata := pbFirstRaw(kv, cursorKVMetadata)
		if _, ok := pbFirst(kv, cursorKVGet); ok {
			sess.write(cursorEncodeKVClientMessage(id, cursorKVGet, cursorAgentMessage(1, nil), metadata))
		} else if _, ok := pbFirst(kv, cursorKVSet); ok {
			sess.write(cursorEncodeKVClientMessage(id, cursorKVSet, nil, metadata))
		}
		return ev, false
	}
	if f, ok := pbFirst(fields, cursorServerExec); ok {
		execReq := pbDecode(f.Val)
		if _, ok := pbFirst(execReq, cursorExecContext); ok {
			sess.write(cursorRequestContextAck(execReq))
			return ev, false
		}
		if mf, ok := pbFirst(execReq, cursorExecMCPCall); ok {
			name, callID, toolName, args := cursorDecodeMCPArgs(mf.Val)
			if name != "" {
				arguments, err := jsonv2.Marshal(args)
				if err != nil {
					arguments = []byte("{}")
				}
				id := callID
				if id == "" {
					id = "call_" + cursorNewUUID()
				}
				if toolName != "" {
					// The MCP tool name rides the nested field; prefer it.
					name = toolName
				}
				ev.ToolCall = &cursorToolCallEvent{ID: id, Name: name, Args: string(arguments), IsLast: true}
				return ev, true
			}
		}
		if ack := cursorRejectExecRequest(execReq); ack != nil {
			sess.write(ack)
			return ev, false
		}
		// An unsupported exec request with no rejectable variant ends the
		// turn with a readable error rather than hanging the stream.
		return cursorAgentEvent{}, true
	}
	return ev, false
}

// ─── Lane driver ────────────────────────────────────────────────────────────

// cursorForwardAgent runs the AgentService stream (upstream executeAgent).
func cursorForwardAgent(w http.ResponseWriter, req *Request, body *cursorChatRequest, client *http.Client, headers http.Header) error {
	ctx := req.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	model := body.Model
	if model == "default" || model == "auto" {
		// "Auto (Server Picks)" is a picker alias, not an AgentService model
		// id; resolve it from the live catalog like the IDE does.
		if resolved, rerr := cursorResolveAutoModel(ctx, client, headers); rerr == nil && resolved != "" {
			model = resolved
		}
	}
	originalMessages := body.Messages
	workingMessages := originalMessages

	openSession := func(msgs []cursorChatMessage) (*cursorAgentSession, error) {
		frame := cursorBuildAgentRunFrame(msgs, model, body.Tools, body.ReasoningEffort, cursorNewUUID)
		return openCursorAgentSession(ctx, client, headers, frame)
	}

	sess, err := openSession(workingMessages)
	if err != nil {
		return &proxy.UpstreamError{StatusCode: http.StatusBadGateway, Body: jsonError("Cursor AgentService request failed: " + err.Error())}
	}
	if sess.resp.StatusCode != http.StatusOK {
		bodyErr, _ := io.ReadAll(io.LimitReader(sess.resp.Body, constants.MaxUpstreamBodyBytes))
		status := sess.resp.StatusCode
		_ = sess.close()
		return &proxy.UpstreamError{StatusCode: status, Body: bodyErr, Header: sess.resp.Header}
	}

	responseID := "chatcmpl-cursor-" + cursorNewUUID()
	created := cursorLaneTime().Unix()

	state := &cursorAgentTurn{
		req:        req,
		responseID: responseID,
		created:    created,
		model:      model,
		bodyLen:    len(req.Body),
		originalN:  len(originalMessages),
		aborted:    ctx.Done(),
	}

	err = state.run(w, sess, openSession, workingMessages, &workingMessages)
	if err != nil {
		var ue *proxy.UpstreamError
		// std errors.As: a direct *UpstreamError carries no As method, so a
		// custom As-interface probe would miss it and wrap the typed 401/429
		// into a 500 (the trailer-auth contract).
		if errors.As(err, &ue) && ue != nil {
			return ue
		}
		return &proxy.UpstreamError{StatusCode: http.StatusInternalServerError, Body: jsonError("Cursor AgentService request failed: " + err.Error())}
	}
	return nil
}

// cursorAgentTurn carries one turn's mapping state across attempts.
type cursorAgentTurn struct {
	req        *Request
	responseID string
	created    int64
	model      string
	bodyLen    int
	originalN  int
	aborted    <-chan struct{}
}

// run drives one turn (with the empty-turn tail-only retry) and writes the
// client-facing answer.
func (t *cursorAgentTurn) run(w http.ResponseWriter, sess *cursorAgentSession, openSession func([]cursorChatMessage) (*cursorAgentSession, error), workingMessages []cursorChatMessage, workingPtr *[]cursorChatMessage) error {
	if !t.req.IsStream {
		return t.runNonStream(w, sess, openSession, workingMessages, workingPtr)
	}
	return t.runStream(w, sess, openSession, workingMessages, workingPtr)
}

// consume drains one AgentService session into events. It returns the
// accumulated text, thinking, tool calls, and the turn's terminal error.
func (t *cursorAgentTurn) consume(sess *cursorAgentSession, onEvent func(cursorAgentEvent)) (content, thinking string, toolCalls []cursorToolCallEvent, turnErr string, turnAuth bool) {
	acc := &cursorAgentAccumulator{}
	reader := proxy.NewStallReaderWithContext(t.req.Ctx, sess.resp.Body,
		t.req.Config.ResolveStallTimeout(proxy.ResolveDefaultStallTimeout()), "cursor-agent")
	defer func() { _ = reader.Close() }()
	var pending []byte
	buf := make([]byte, 32<<10)
	finished := false
	for !finished {
		if t.req.Ctx != nil {
			if err := t.req.Ctx.Err(); err != nil {
				turnErr = err.Error()
				return
			}
		}
		n, rerr := reader.Read(buf)
		if n > 0 {
			pending = append(pending, buf[:n]...)
			var frames []cursorFrame
			frames, pending = cursorDecodeFrames(pending)
			for _, f := range frames {
				if finished {
					break
				}
				payload := cursorDecompressPayload(f.Payload, f.Flags)
				if f.Flags&cursorFlagTrailer != 0 {
					if msg, auth, ok := cursorsession.TrailerError(payload); ok {
						turnErr = msg
						turnAuth = auth
						finished = true
					}
					continue
				}
				if cursorLooksLikeErrorFrame(payload) {
					if msg, _, ok := cursorFrameErrorMessage(payload); ok {
						turnErr = msg
						finished = true
					}
					continue
				}
				ev, done := cursorDecodeAgentFrame(payload, sess)
				if ev.ToolCall != nil {
					toolCalls = append(toolCalls, *ev.ToolCall)
					acc.sawContent = true
					onEvent(ev)
				}
				if ev.Text != "" {
					content += ev.Text
					acc.sawContent = true
					onEvent(ev)
				}
				if ev.Thinking != "" {
					thinking += ev.Thinking
					onEvent(ev)
				}
				if done {
					finished = true
				}
			}
		}
		if rerr != nil {
			if rerr != io.EOF {
				if turnErr == "" {
					turnErr = rerr.Error()
				}
			}
			break
		}
	}
	return content, thinking, toolCalls, turnErr, turnAuth
}

// cursorAgentAccumulator tracks whether real output reached the client, so
// the retry policy can tell a wedged long replay from a protocol empty.
type cursorAgentAccumulator struct {
	sawContent bool
}

// runStream streams one AgentService turn to the client as SSE.
func (t *cursorAgentTurn) runStream(w http.ResponseWriter, sess *cursorAgentSession, openSession func([]cursorChatMessage) (*cursorAgentSession, error), workingMessages []cursorChatMessage, workingPtr *[]cursorChatMessage) error {
	flusher := proxy.WriteSSEHeaders(w)
	emit := &cursorSSEEmitter{w: w, flusher: flusher, req: t.req}
	composerVisible := &strings.Builder{}
	state := &cursorStreamState{
		turn:            t,
		emitter:         emit,
		responseID:      t.responseID,
		created:         t.created,
		model:           t.model,
		composerVisible: composerVisible,
	}
	attempt := 0
	for {
		turnErr, turnAuth, sawContent := "", false, false
		var content, thinking string
		var toolCalls []cursorToolCallEvent
		if sess == nil {
			var oerr error
			sess, oerr = openSession(*workingPtr)
			if oerr != nil {
				return &proxy.UpstreamError{StatusCode: http.StatusBadGateway, Body: jsonError("Cursor AgentService request failed: " + oerr.Error())}
			}
			if sess.resp.StatusCode != http.StatusOK {
				bodyErr, _ := io.ReadAll(io.LimitReader(sess.resp.Body, constants.MaxUpstreamBodyBytes))
				status := sess.resp.StatusCode
				_ = sess.close()
				return &proxy.UpstreamError{StatusCode: status, Body: bodyErr, Header: sess.resp.Header}
			}
		}
		content, thinking, toolCalls, turnErr, turnAuth = t.consume(sess, func(ev cursorAgentEvent) {
			if ev.Text != "" || ev.ToolCall != nil {
				sawContent = true
			}
			state.onEvent(ev)
		})
		_ = sess.close()
		sess = nil
		if turnErr != "" {
			if turnAuth {
				return &proxy.UpstreamError{StatusCode: http.StatusUnauthorized, Body: jsonError(turnErr)}
			}
			return &proxy.UpstreamError{StatusCode: http.StatusBadRequest, Body: jsonError(turnErr)}
		}
		if !sawContent {
			// Long-session empty-turn recovery: one retry with a tail-only
			// frame. A first-message empty turn is a protocol condition and
			// surfaces instead.
			if t.originalN >= cursorTailOnlyThreshold && !state.outputStarted && attempt < cursorEmptyTurnMaxRetries && (t.aborted == nil || !closedChan(t.aborted)) {
				attempt++
				*workingPtr = cursorTailOnlyMessages(workingMessages)
				continue
			}
			// Thinking-only turn: upstream flushes the accumulated thinking
			// as the visible answer (composer: the part after the closing
			// tag) instead of failing the turn.
			fallback := content
			if fallback == "" {
				if isComposerModel(t.model) {
					fallback = visibleComposerContentFromThinking(thinking)
				} else {
					fallback = strings.TrimSpace(thinking)
				}
			}
			if fallback == "" {
				return &proxy.UpstreamError{StatusCode: http.StatusBadRequest, Body: jsonError("Cursor AgentService returned an empty turn")}
			}
			state.flushText(fallback)
		}
		return state.finish(toolCalls)
	}
}

// runNonStream folds one AgentService turn into a single completion.
func (t *cursorAgentTurn) runNonStream(w http.ResponseWriter, sess *cursorAgentSession, openSession func([]cursorChatMessage) (*cursorAgentSession, error), workingMessages []cursorChatMessage, workingPtr *[]cursorChatMessage) error {
	attempt := 0
	for {
		var content, thinking string
		var toolCalls []cursorToolCallEvent
		var turnErr string
		var turnAuth bool
		if sess == nil {
			var oerr error
			sess, oerr = openSession(*workingPtr)
			if oerr != nil {
				return &proxy.UpstreamError{StatusCode: http.StatusBadGateway, Body: jsonError("Cursor AgentService request failed: " + oerr.Error())}
			}
			if sess.resp.StatusCode != http.StatusOK {
				bodyErr, _ := io.ReadAll(io.LimitReader(sess.resp.Body, constants.MaxUpstreamBodyBytes))
				status := sess.resp.StatusCode
				_ = sess.close()
				return &proxy.UpstreamError{StatusCode: status, Body: bodyErr, Header: sess.resp.Header}
			}
		}
		sawContent := false
		content, thinking, toolCalls, turnErr, turnAuth = t.consume(sess, func(cursorAgentEvent) { sawContent = true })
		_ = sess.close()
		sess = nil
		if turnErr != "" {
			if turnAuth {
				return &proxy.UpstreamError{StatusCode: http.StatusUnauthorized, Body: jsonError(turnErr)}
			}
			return &proxy.UpstreamError{StatusCode: http.StatusBadRequest, Body: jsonError(turnErr)}
		}
		if !sawContent {
			if attempt < cursorEmptyTurnMaxRetries && t.originalN >= cursorTailOnlyThreshold && (t.aborted == nil || !closedChan(t.aborted)) {
				attempt++
				*workingPtr = cursorTailOnlyMessages(workingMessages)
				continue
			}
			if content == "" && thinking == "" {
				return &proxy.UpstreamError{StatusCode: http.StatusBadRequest, Body: jsonError("Cursor AgentService returned an empty turn")}
			}
		}
		return t.writeCompletion(w, content, thinking, toolCalls)
	}
}

func (t *cursorAgentTurn) writeCompletion(w http.ResponseWriter, content, thinking string, toolCalls []cursorToolCallEvent) error {
	visible := content
	if visible == "" && isComposerModel(t.model) {
		visible = visibleComposerContentFromThinking(thinking)
	}
	finish := "stop"
	message := map[string]any{"role": "assistant"}
	if visible != "" {
		message["content"] = visible
	} else {
		message["content"] = nil
	}
	if strings.TrimSpace(thinking) != "" {
		message["reasoning_content"] = thinking
	}
	if len(toolCalls) > 0 {
		finish = "tool_calls"
		calls := make([]map[string]any, 0, len(toolCalls))
		for _, tc := range toolCalls {
			calls = append(calls, map[string]any{
				"id":   tc.ID,
				"type": "function",
				"function": map[string]any{
					"name":      tc.Name,
					"arguments": tc.Args,
				},
			})
		}
		message["tool_calls"] = calls
	}
	out := map[string]any{
		"id":      t.responseID,
		"object":  "chat.completion",
		"created": t.created,
		"model":   t.model,
		"choices": []map[string]any{{"index": 0, "message": message, "finish_reason": finish}},
		"usage":   cursorEstimateUsage(t.bodyLen, len(visible)),
	}
	b, err := jsonv2.Marshal(out, jsonv2.Deterministic(true))
	if err != nil {
		return err
	}
	if usage := translator.ParseResponseUsage(b); usage != nil {
		translator.SetUsage(t.req.Ctx, usage)
	}
	w.Header().Set("Content-Type", "application/json")
	_, werr := w.Write(b)
	return werr
}

// cursorStreamState maps agent events onto SSE chunks for one stream.
type cursorStreamState struct {
	turn            *cursorAgentTurn
	emitter         *cursorSSEEmitter
	responseID      string
	created         int64
	model           string
	roleEmitted     bool
	outputStarted   bool
	content         strings.Builder
	composerVisible *strings.Builder
	emittedVisible  int
}

func (s *cursorStreamState) onEvent(ev cursorAgentEvent) {
	if ev.ToolCall != nil {
		tc := *ev.ToolCall
		if !s.roleEmitted {
			s.emit(map[string]any{"role": "assistant", "content": ""})
			s.roleEmitted = true
		}
		s.emit(map[string]any{"tool_calls": []map[string]any{{
			"index": 0,
			"id":    tc.ID,
			"type":  "function",
			"function": map[string]any{
				"name":      tc.Name,
				"arguments": tc.Args,
			},
		}}})
		s.outputStarted = true
		return
	}
	if ev.Text != "" {
		s.content.WriteString(ev.Text)
		delta := map[string]any{"content": ev.Text}
		if !s.roleEmitted {
			delta["role"] = "assistant"
			s.roleEmitted = true
		}
		s.emit(delta)
		s.outputStarted = true
	}
	if ev.Thinking != "" && isComposerModel(s.model) {
		visible := visibleComposerContentFromThinking(s.composerVisible.String() + ev.Thinking)
		if len(visible) > s.emittedVisible {
			delta := map[string]any{"content": visible[s.emittedVisible:]}
			if !s.roleEmitted {
				delta["role"] = "assistant"
				s.roleEmitted = true
			}
			s.emit(delta)
			s.emittedVisible = len(visible)
			s.outputStarted = true
		}
	}
}

func (s *cursorStreamState) flushText(text string) {
	if text == "" {
		return
	}
	delta := map[string]any{"content": text}
	if !s.roleEmitted {
		delta["role"] = "assistant"
		s.roleEmitted = true
	}
	s.emit(delta)
}

func (s *cursorStreamState) emit(delta map[string]any) {
	_ = s.emitter.emit(cursorChunkSkeleton(s.responseID, s.created, s.model, delta, nil, nil))
}

func (s *cursorStreamState) finish(toolCalls []cursorToolCallEvent) error {
	if !s.roleEmitted {
		s.emit(map[string]any{"role": "assistant", "content": ""})
	}
	finish := "stop"
	if len(toolCalls) > 0 {
		finish = "tool_calls"
	}
	usage := cursorEstimateUsage(s.turn.bodyLen, s.content.Len())
	_ = s.emitter.emit(cursorChunkSkeleton(s.responseID, s.created, s.model, map[string]any{}, &finish, usage))
	return cursorWriteDone(s.emitter.w)
}

func closedChan(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// Empty-turn retry policy (upstream CURSOR_EMPTY_TURN_MAX_RETRIES,
// CURSOR_TAIL_ONLY_THRESHOLD).
const (
	cursorEmptyTurnMaxRetries = 1
	cursorTailOnlyThreshold   = 80
)

// ─── Live model catalog (agent.v1.GetUsableModels) ──────────────────────────

var (
	cursorModelsCacheMu sync.Mutex
	cursorModelsCache   = map[string]cursorModelsCacheEntry{}
)

type cursorModelsCacheEntry struct {
	expiresAt time.Time
	models    []cursorModelEntry
}

// cursorModelEntry is one usable model plus the picker flags the auto
// selection needs.
type cursorModelEntry struct {
	ID            string
	Name          string
	DefaultOn     bool
	IsChatOnly    bool
	SupportsAgent bool
	IsHidden      bool
}

// cursorResolveAutoModel resolves "default"/"auto" to the account's
// default agent-capable model (upstream resolveCursorModels +
// resolveAutoModelSelection). Returns "" when the catalog cannot be read,
// so the requested id rides the frame unchanged.
func cursorResolveAutoModel(ctx context.Context, client *http.Client, headers http.Header) (string, error) {
	catalog, err := cursorFetchUsableModels(ctx, client, headers)
	if err != nil {
		return "", err
	}
	var firstUsable string
	for _, m := range catalog {
		if !m.SupportsAgent || m.IsChatOnly || m.IsHidden {
			continue
		}
		if m.DefaultOn {
			return m.ID, nil
		}
		if firstUsable == "" {
			firstUsable = m.ID
		}
	}
	return firstUsable, nil
}

func cursorFetchUsableModels(ctx context.Context, client *http.Client, headers http.Header) ([]cursorModelEntry, error) {
	cacheKey := headers.Get("x-session-id")
	cursorModelsCacheMu.Lock()
	if entry, ok := cursorModelsCache[cacheKey]; ok && entry.expiresAt.After(cursorLaneTime()) {
		cursorModelsCacheMu.Unlock()
		return entry.models, nil
	}
	cursorModelsCacheMu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, cursorModelsTimeout)
	defer cancel()
	hreq, err := cursorNewRequest(ctx, cursorModelsTargetURL, headers, nil)
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("Accept", "application/proto")
	hreq.Header.Set("Content-Type", "application/proto")
	resp, err := client.Do(hreq)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, constants.MaxUpstreamBodyBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cursor GetUsableModels returned %d", resp.StatusCode)
	}
	models := cursorParseUsableModels(raw)
	if len(models) == 0 {
		return nil, nil
	}
	cursorModelsCacheMu.Lock()
	// Sweep expired session keys on insert: the key is the per-session
	// x-session-id header, which rotates per client session, so without the
	// sweep every session leaks one parsed catalog for the life of the
	// process (issue #2822, mirrors freePiPruneCooldownsLocked).
	now := cursorLaneTime()
	for key, entry := range cursorModelsCache {
		if !entry.expiresAt.After(now) {
			delete(cursorModelsCache, key)
		}
	}
	cursorModelsCache[cacheKey] = cursorModelsCacheEntry{expiresAt: now.Add(cursorModelsCacheTTL), models: models}
	cursorModelsCacheMu.Unlock()
	return models, nil
}

// cursorParseUsableModels decodes GetUsableModelsResponse: repeated
// ModelDetails in field 1, AvailableModels picker flags in field 2
// (upstream parseCursorUsableModels + mergeCursorModelFlags).
func cursorParseUsableModels(payload []byte) []cursorModelEntry {
	response := pbDecode(payload)
	available := map[string]cursorModelEntry{}
	for _, f := range response {
		if f.Num != 2 {
			continue
		}
		fields := pbDecode(f.Val)
		id := strings.TrimSpace(pbFirstStr(fields, 1))
		if id == "" {
			continue
		}
		available[id] = cursorModelEntry{
			ID:            id,
			DefaultOn:     pbFirstVarint(fields, 2) != 0,
			IsChatOnly:    pbFirstVarint(fields, 4) != 0,
			SupportsAgent: pbFirstVarint(fields, 5) != 0,
			IsHidden:      pbFirstVarint(fields, 35) != 0,
		}
	}
	var out []cursorModelEntry
	seen := map[string]bool{}
	for _, f := range response {
		if f.Num != 1 {
			continue
		}
		detail := pbDecode(f.Val)
		id := strings.TrimSpace(pbFirstStr(detail, 1))
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		name := strings.TrimSpace(pbFirstStr(detail, 4))
		if name == "" {
			name = strings.TrimSpace(pbFirstStr(detail, 5))
		}
		if name == "" {
			name = strings.TrimSpace(pbFirstStr(detail, 3))
		}
		if name == "" {
			name = id
		}
		entry := cursorModelEntry{ID: id, Name: name}
		if flags, ok := available[id]; ok {
			entry.DefaultOn = flags.DefaultOn
			entry.IsChatOnly = flags.IsChatOnly
			entry.SupportsAgent = flags.SupportsAgent
			entry.IsHidden = flags.IsHidden
		} else {
			// No picker row: treat the catalog entry as usable so auto
			// still resolves.
			entry.SupportsAgent = true
		}
		out = append(out, entry)
	}
	return out
}
