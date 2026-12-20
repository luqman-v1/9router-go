package executor

// Cursor chat lane: aiserver.v1.ChatService/StreamUnifiedChatWithTools over
// Connect RPC (port of open-sse/executors/cursor.js at upstream decolua/9router
// 0518d09cb91816afb82149ea0deecdc464f8203a). The endpoint is HTTP/2-only, so
// the lane drives its own h2 client instead of the request's HTTP/1 client;
// a resolved HTTP egress proxy is tunneled with CONNECT and TLS ALPN h2
// (upstream connectTlsThroughHttpProxy).

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/proxy/cursorsession"
	"9router/proxy/internal/translator"
)

const (
	// cursorChatURL is the chat lane endpoint (registry transport chatPath
	// over the api2 base URL).
	cursorChatURL = "https://api2.cursor.sh/aiserver.v1.ChatService/StreamUnifiedChatWithTools"
	// cursorAgentURL is the AgentService Run endpoint (h2-only host).
	cursorAgentURL = "https://agent.api5.cursor.sh/agent.v1.AgentService/Run"
	// cursorModelsURL is the unary live-catalog endpoint.
	cursorModelsURL = "https://agent.api5.cursor.sh/agent.v1.AgentService/GetUsableModels"

	cursorProxyCONNECTTimeout   = 15 * time.Second
	cursorProxyHandshakeTimeout = 15 * time.Second
	cursorModelsTimeout         = 10 * time.Second
	cursorModelsCacheTTL        = 5 * time.Minute
)

// cursorLaneTime is the lane's clock (checksum timestamp, metadata, DPoP
// iat). A var so tests pin it.
var cursorLaneTime = time.Now

// ForwardCursor serves a Cursor model request on the AgentService or
// ChatService Connect lane. A request the lane cannot establish a session
// for keeps the bearer stub path this repo served before the lane existed
// (the OpenAI-shaped forward at api2.cursor.sh).
func ForwardCursor(w http.ResponseWriter, req *Request) error {
	var body cursorChatRequest
	if err := jsonv2.Unmarshal(req.Body, &body); err != nil {
		return &proxy.UpstreamError{
			StatusCode: http.StatusBadRequest,
			Body:       jsonError("cursor: invalid request body: " + err.Error()),
		}
	}
	token := req.APIKey
	machineID, _ := req.ConnData["machineId"].(string)
	if token == "" || machineID == "" {
		// No session the lane can speak (no bearer, or an import without
		// the machine id the checksum binds): keep the stub path so those
		// connections behave exactly as before.
		return ForwardOpenAI(w, req)
	}
	if cursorsession.IsEncryptedSecret(token) {
		return &proxy.UpstreamError{
			StatusCode: http.StatusBadRequest,
			Body:       jsonError(cursorsession.ErrEncryptedToken.Error()),
		}
	}
	// A session_rt_ login inside the refresh lead window is only served
	// after a refresh; the request-time refresher already ran for expired
	// rows, so this means the refresh could not produce a usable token.
	if refreshToken, _ := req.ConnData["refreshToken"].(string); refreshToken != "" {
		if cursorsession.NeedsRefresh(token, refreshToken, req.ConnData["dpopJwk"], cursorLaneTime()) {
			return &proxy.UpstreamError{
				StatusCode: http.StatusUnauthorized,
				Body:       jsonError("Cursor session expired"),
			}
		}
	}
	headers, err := cursorBuildHeaders(token, machineID, cursorGhostMode(req.ConnData), cursorLaneTime())
	if err != nil {
		return &proxy.UpstreamError{
			StatusCode: http.StatusBadRequest,
			Body:       jsonError(err.Error()),
		}
	}
	client, err := cursorH2ClientFactory(req)
	if err != nil {
		return &proxy.UpstreamError{
			StatusCode: http.StatusBadGateway,
			Body:       jsonError("cursor: " + err.Error()),
		}
	}
	if cursorIsAgentCapable(body.Messages) {
		return cursorForwardAgent(w, req, &body, client, headers)
	}
	return cursorForwardChat(w, req, &body, client, headers)
}

// cursorH2ClientFactory builds the lane's HTTP/2 client. A var so tests can
// point the lane at a local HTTP/2 server.
var cursorH2ClientFactory = cursorH2Client

// Lane endpoints, as vars so tests can point them at a local HTTP/2 server
// (the hosts are Cursor's own; there is no staging host).
var (
	cursorChatTargetURL   = cursorChatURL
	cursorAgentTargetURL  = cursorAgentURL
	cursorModelsTargetURL = cursorModelsURL
)

// cursorH2Client builds the lane's HTTP/2 client. A resolved HTTP proxy is
// tunneled with CONNECT and TLS ALPN h2, the way upstream tunnels the
// AgentService stream; with no proxy the lane dials TLS directly.
func cursorH2Client(req *Request) (*http.Client, error) {
	proxyURL := cursorProxyURLFor(req, cursorChatURL)
	if err := cursorValidateProxyURL(proxyURL); err != nil {
		return nil, err
	}
	dialTLS := func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			host = addr
		}
		if proxyURL != "" {
			return cursorConnectThroughProxy(ctx, proxyURL, host)
		}
		dialer := &tls.Dialer{Config: &tls.Config{
			MinVersion: tls.VersionTLS12,
			NextProtos: []string{"h2"},
		}}
		return dialer.DialContext(ctx, network, addr)
	}
	// ForceAttemptHTTP2 keeps HTTP/2 available despite the custom TLS
	// dialer; the lane's endpoints are h2-only.
	tr := &http.Transport{
		ForceAttemptHTTP2: true,
		DialTLSContext:    dialTLS,
		HTTP2:             &http.HTTP2Config{SendPingTimeout: 15 * time.Second},
	}
	return &http.Client{Transport: tr}, nil
}

// cursorProxyURLFor reports the egress proxy this attempt must dial: the
// connection's resolved URL first (relay-free by construction), then the
// URL the request's own client would dial for the target.
func cursorProxyURLFor(req *Request, target string) string {
	if req.ProxyURL != "" {
		return req.ProxyURL
	}
	u, err := url.Parse(target)
	if err != nil {
		return ""
	}
	return proxy.ProxyURLForTarget(req.Client, u)
}

// cursorValidateProxyURL fails loudly on a proxy the CONNECT tunnel cannot
// speak: upstream refuses a non-HTTP proxy URL rather than dialing direct,
// because a strict proxy that cannot be honored is an IP leak.
func cursorValidateProxyURL(proxyURL string) error {
	if proxyURL == "" {
		return nil
	}
	u, err := url.Parse(proxyURL)
	if err != nil {
		return fmt.Errorf("cursor proxy URL %q is not usable: %w", proxyURL, err)
	}
	if u.Scheme != "http" {
		return fmt.Errorf("cursor proxy must be an HTTP proxy, got %q", u.Scheme)
	}
	if u.Host == "" {
		return errors.New("cursor proxy URL has no host")
	}
	return nil
}

// cursorConnectThroughProxy opens a CONNECT tunnel to targetHost:443
// through proxyURL and completes a TLS handshake negotiating h2, returning
// the encrypted socket (upstream connectTlsThroughHttpProxy).
func cursorConnectThroughProxy(ctx context.Context, proxyURL, targetHost string) (net.Conn, error) {
	u, err := url.Parse(proxyURL)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "http" {
		return nil, fmt.Errorf("cursor AgentService proxy must be an HTTP proxy, got %q", u.Scheme)
	}
	proxyAddr := u.Host
	if u.Port() == "" {
		proxyAddr = net.JoinHostPort(u.Hostname(), "80")
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		return nil, err
	}
	// The CONNECT and handshake phases share the caller's context so a
	// cancelled request cannot leave the half-open socket behind.
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(cursorProxyCONNECTTimeout))
	}
	connectReq := &bytes.Buffer{}
	fmt.Fprintf(connectReq, "CONNECT %s:443 HTTP/1.1\r\nHost: %s:443\r\n", targetHost, targetHost)
	if u.User != nil {
		pass, _ := u.User.Password()
		cred := base64.StdEncoding.EncodeToString([]byte(u.User.Username() + ":" + pass))
		fmt.Fprintf(connectReq, "Proxy-Authorization: Basic %s\r\n", cred)
	}
	connectReq.WriteString("\r\n")
	if _, err := conn.Write(connectReq.Bytes()); err != nil {
		_ = conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if !strings.Contains(statusLine, " 200 ") {
		_ = conn.Close()
		return nil, fmt.Errorf("proxy CONNECT failed: %s", strings.TrimSpace(statusLine))
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
		if strings.TrimSpace(line) == "" {
			break
		}
	}
	if br.Buffered() > 0 {
		// Early server bytes after the CONNECT response belong to the TLS
		// session; a plain net.Conn cannot carry them, so refuse.
		_ = conn.Close()
		return nil, errors.New("proxy tunnel answered before the TLS handshake")
	}
	_ = conn.SetDeadline(time.Now().Add(cursorProxyHandshakeTimeout))
	tlsConn := tls.Client(conn, &tls.Config{
		MinVersion: tls.VersionTLS12,
		ServerName: targetHost,
		NextProtos: []string{"h2"},
	})
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if tlsConn.ConnectionState().NegotiatedProtocol != "h2" {
		_ = tlsConn.Close()
		return nil, errors.New("proxy tunnel did not negotiate HTTP/2")
	}
	_ = conn.SetDeadline(time.Time{})
	return tlsConn, nil
}

// ─── SSE plumbing shared by both lanes ──────────────────────────────────────

// cursorNewRequest builds the Connect POST for a lane URL.
func cursorNewRequest(ctx context.Context, laneURL string, headers http.Header, frame []byte) (*http.Request, error) {
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, laneURL, bytes.NewReader(frame))
	if err != nil {
		return nil, err
	}
	for k, vs := range headers {
		if k == "Content-Type" || k == "Content-Length" {
			continue
		}
		for _, v := range vs {
			hreq.Header.Add(k, v)
		}
	}
	if hreq.Header.Get("Content-Type") == "" {
		hreq.Header.Set("Content-Type", "application/connect+proto")
	}
	return hreq, nil
}

// cursorSSEEmitter writes OpenAI-shaped SSE frames with a flush per frame,
// mirrors them into the response buffer, accumulates usage for the
// recorder, and stamps TTFT on the first client-visible frame.
type cursorSSEEmitter struct {
	w       http.ResponseWriter
	flusher http.Flusher
	req     *Request
	usage   *translator.OpenAIUsage
}

func (e *cursorSSEEmitter) emit(chunk map[string]any) error {
	markTTFT(e.req.TTFT, e.req.StartTime)
	b, err := jsonv2.Marshal(chunk, jsonv2.Deterministic(true))
	if err != nil {
		return err
	}
	frame := append([]byte("data: "), b...)
	frame = append(frame, '\n', '\n')
	if e.req.ResponseBuf != nil {
		_, _ = e.req.ResponseBuf.Write(frame)
	}
	if e.req.Ctx != nil {
		e.usage = captureUsageFromSSEChunk(e.req.Ctx, e.usage, frame)
	}
	if _, err := e.w.Write(frame); err != nil {
		return err
	}
	if e.flusher != nil {
		e.flusher.Flush()
	}
	return nil
}

// cursorChunkSkeleton renders one chat.completion.chunk frame.
func cursorChunkSkeleton(id string, created int64, model string, delta map[string]any, finish *string, usage map[string]any) map[string]any {
	choice := map[string]any{"index": 0, "delta": delta}
	if finish != nil {
		choice["finish_reason"] = *finish
	} else {
		choice["finish_reason"] = nil
	}
	chunk := map[string]any{
		"id":      id,
		"object":  "chat.completion.chunk",
		"created": created,
		"model":   model,
		"choices": []map[string]any{choice},
	}
	if usage != nil {
		chunk["usage"] = usage
	}
	return chunk
}

// cursorWriteDone terminates an SSE stream.
func cursorWriteDone(w http.ResponseWriter) error {
	_, err := io.WriteString(w, "data: [DONE]\n\n")
	return err
}

// cursorFramePump drains Connect frames off a response body. The callback
// returns false to stop early (a terminal error frame was handled).
func cursorFramePump(ctx context.Context, body io.Reader, onFrame func(payload []byte) bool) error {
	var pending []byte
	buf := make([]byte, 32<<10)
	for {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		n, err := body.Read(buf)
		if n > 0 {
			pending = append(pending, buf[:n]...)
			var frames []cursorFrame
			frames, pending = cursorDecodeFrames(pending)
			for _, f := range frames {
				payload := cursorDecompressPayload(f.Payload, f.Flags)
				if !onFrame(payload) {
					return nil
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// ─── Chat lane ──────────────────────────────────────────────────────────────

// cursorForwardChat runs the ChatService stream and maps it to an
// OpenAI-shaped SSE stream (or one completion for stream:false).
func cursorForwardChat(w http.ResponseWriter, req *Request, body *cursorChatRequest, client *http.Client, headers http.Header) error {
	ctx := req.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	frame := cursorBuildChatBody(body.Messages, body.Model, body.Tools, body.ReasoningEffort, false, cursorNewUUID, cursorLaneTime())
	hreq, err := cursorNewRequest(ctx, cursorChatTargetURL, headers, frame)
	if err != nil {
		return &proxy.UpstreamError{StatusCode: http.StatusBadGateway, Body: jsonError("cursor: " + err.Error())}
	}
	resp, err := client.Do(hreq)
	if err != nil {
		return &proxy.UpstreamError{StatusCode: http.StatusBadGateway, Body: jsonError("cursor: ChatService request failed: " + err.Error())}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, constants.MaxUpstreamBodyBytes))
		return &proxy.UpstreamError{StatusCode: resp.StatusCode, Body: errBody, Header: resp.Header}
	}

	responseID := "chatcmpl-cursor-" + cursorNewUUID()
	created := cursorLaneTime().Unix()
	model := body.Model

	if !req.IsStream {
		return cursorChatNonStream(w, req, resp, responseID, created, model)
	}

	flusher := proxy.WriteSSEHeaders(w)
	acc := &cursorChatAccumulator{
		emitter:    &cursorSSEEmitter{w: w, flusher: flusher, req: req},
		responseID: responseID,
		created:    created,
		model:      model,
	}
	reader := proxy.NewStallReaderWithContext(ctx, resp.Body,
		req.Config.ResolveStallTimeout(proxy.ResolveDefaultStallTimeout()), "cursor")
	defer func() { _ = reader.Close() }()
	if err := cursorFramePump(ctx, reader, acc.onFrame); err != nil {
		// The stream already started: surface the failure as an SSE error
		// frame so the client sees a closed turn instead of a hang.
		_ = acc.emitter.emit(map[string]any{"error": map[string]any{"message": "cursor: " + err.Error(), "type": "api_error"}})
		_ = cursorWriteDone(w)
		return nil
	}
	if acc.protocolErr != "" {
		_ = acc.emitter.emit(map[string]any{"error": map[string]any{"message": acc.protocolErr, "type": "api_error"}})
		_ = cursorWriteDone(w)
		return nil
	}
	return acc.finish(req)
}

// cursorChatAccumulator maps ChatService frames onto SSE chunks.
type cursorChatAccumulator struct {
	emitter      *cursorSSEEmitter
	responseID   string
	created      int64
	model        string
	roleEmitted  bool
	content      strings.Builder
	thinking     strings.Builder
	toolIndexes  map[string]int
	protocolErr  string
	finishReason string
}

func (a *cursorChatAccumulator) onFrame(payload []byte) bool {
	if cursorLooksLikeErrorFrame(payload) {
		msg, _, ok := cursorFrameErrorMessage(payload)
		if ok && !a.roleEmitted && a.content.Len() == 0 {
			a.protocolErr = msg
		}
		// Either a terminal error before content, or an error after the
		// answer already flowed: stop cleanly at the end of the turn.
		return false
	}
	res := cursorExtractFrame(payload)
	if res.ToolCall != nil {
		tc := *res.ToolCall
		if !a.roleEmitted {
			a.emitChunk(map[string]any{"role": "assistant", "content": ""})
			a.roleEmitted = true
		}
		delta := map[string]any{
			"tool_calls": []map[string]any{{
				"index": a.toolCallIndex(tc.ID),
				"id":    tc.ID,
				"type":  "function",
				"function": map[string]any{
					"name":      tc.Name,
					"arguments": tc.Args,
				},
			}},
		}
		a.emitChunk(delta)
		if tc.IsLast {
			a.finishReason = "tool_calls"
		}
		return true
	}
	if res.Text != "" {
		a.content.WriteString(res.Text)
		delta := map[string]any{"content": res.Text}
		if !a.roleEmitted {
			delta["role"] = "assistant"
			a.roleEmitted = true
		}
		a.emitChunk(delta)
	}
	// Composer models put the visible answer after the closing thinking
	// tag inside the thinking delta (upstream chat lane), reusing the
	// package's composer thinking helper.
	if isComposerModel(a.model) && res.Thinking != "" {
		a.thinking.WriteString(res.Thinking)
		if visible := visibleComposerContentFromThinking(a.thinking.String()); visible != "" {
			delta := map[string]any{"content": visible}
			if !a.roleEmitted {
				delta["role"] = "assistant"
				a.roleEmitted = true
			}
			a.emitChunk(delta)
		}
	}
	return true
}

func (a *cursorChatAccumulator) toolCallIndex(id string) int {
	if a.toolIndexes == nil {
		a.toolIndexes = map[string]int{}
	}
	if idx, ok := a.toolIndexes[id]; ok {
		return idx
	}
	idx := len(a.toolIndexes)
	a.toolIndexes[id] = idx
	return idx
}

func (a *cursorChatAccumulator) emitChunk(delta map[string]any) {
	_ = a.emitter.emit(cursorChunkSkeleton(a.responseID, a.created, a.model, delta, nil, nil))
}

func (a *cursorChatAccumulator) finish(req *Request) error {
	if !a.roleEmitted {
		_ = a.emitter.emit(cursorChunkSkeleton(a.responseID, a.created, a.model,
			map[string]any{"role": "assistant", "content": ""}, nil, nil))
	}
	finish := a.finishReason
	if finish == "" {
		finish = "stop"
	}
	usage := cursorEstimateUsage(len(req.Body), a.content.Len())
	_ = a.emitter.emit(cursorChunkSkeleton(a.responseID, a.created, a.model, map[string]any{}, &finish, usage))
	return cursorWriteDone(a.emitter.w)
}

func cursorChatNonStream(w http.ResponseWriter, req *Request, resp *http.Response, responseID string, created int64, model string) error {
	ctx := req.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	reader := proxy.NewStallReaderWithContext(ctx, resp.Body,
		req.Config.ResolveStallTimeout(proxy.ResolveDefaultStallTimeout()), "cursor")
	defer func() { _ = reader.Close() }()

	var content, thinking strings.Builder
	var toolCalls []*cursorToolCallEvent
	toolArgs := map[string]*strings.Builder{}
	toolOrder := []string{}
	protocolErr := ""
	rateLimited := false
	err := cursorFramePump(ctx, reader, func(payload []byte) bool {
		if cursorLooksLikeErrorFrame(payload) {
			msg, rl, ok := cursorFrameErrorMessage(payload)
			if ok && content.Len() == 0 && len(toolCalls) == 0 {
				protocolErr = msg
				rateLimited = rl
			}
			return false
		}
		res := cursorExtractFrame(payload)
		if res.ToolCall != nil {
			tc := *res.ToolCall
			if buf, ok := toolArgs[tc.ID]; ok {
				buf.WriteString(tc.Args)
			} else {
				toolArgs[tc.ID] = &strings.Builder{}
				toolArgs[tc.ID].WriteString(tc.Args)
				toolOrder = append(toolOrder, tc.ID)
				toolCalls = append(toolCalls, &cursorToolCallEvent{ID: tc.ID, Name: tc.Name})
			}
		}
		if res.Text != "" {
			content.WriteString(res.Text)
		}
		if isComposerModel(model) && res.Thinking != "" {
			thinking.WriteString(res.Thinking)
		}
		return true
	})
	if err != nil {
		return &proxy.UpstreamError{StatusCode: http.StatusBadGateway, Body: jsonError("cursor: ChatService stream failed: " + err.Error())}
	}
	if protocolErr != "" {
		status := http.StatusBadRequest
		if rateLimited {
			status = http.StatusTooManyRequests
		}
		return &proxy.UpstreamError{StatusCode: status, Body: jsonError(protocolErr)}
	}
	visible := content.String()
	if visible == "" && isComposerModel(model) {
		visible = visibleComposerContentFromThinking(thinking.String())
	}
	finish := "stop"
	message := map[string]any{"role": "assistant"}
	if visible != "" {
		message["content"] = visible
	} else {
		message["content"] = nil
	}
	if len(toolCalls) > 0 {
		finish = "tool_calls"
		calls := make([]map[string]any, 0, len(toolCalls))
		for _, id := range toolOrder {
			tc := toolCalls[indexOfID(toolCalls, id)]
			args := ""
			if buf, ok := toolArgs[id]; ok {
				args = buf.String()
			}
			calls = append(calls, map[string]any{
				"id":   tc.ID,
				"type": "function",
				"function": map[string]any{
					"name":      tc.Name,
					"arguments": args,
				},
			})
		}
		message["tool_calls"] = calls
	}
	out := map[string]any{
		"id":      responseID,
		"object":  "chat.completion",
		"created": created,
		"model":   model,
		"choices": []map[string]any{{"index": 0, "message": message, "finish_reason": finish}},
		"usage":   cursorEstimateUsage(len(req.Body), len(visible)),
	}
	b, merr := jsonv2.Marshal(out, jsonv2.Deterministic(true))
	if merr != nil {
		return merr
	}
	if usage := translator.ParseResponseUsage(b); usage != nil {
		translator.SetUsage(req.Ctx, usage)
	}
	w.Header().Set("Content-Type", "application/json")
	_, werr := w.Write(b)
	return werr
}

func indexOfID(calls []*cursorToolCallEvent, id string) int {
	for i, c := range calls {
		if c.ID == id {
			return i
		}
	}
	return 0
}
