package executor

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/translator"
)

// forwardZenChat serves the /chat/completions lane (Gemini, DeepSeek, GLM,
// MiniMax, Kimi, Big Pickle, free tier).
func forwardZenChat(w http.ResponseWriter, req *Request, cleanModel, sourceFormat string) error {
	body := req.Body
	if sourceFormat == providers.FormatOpenAIResponses {
		// A /v1/responses client asking for a chat-lane model: the Chat
		// endpoints reject the Responses "input" key.
		converted, err := zenChatLaneBody(req.Body)
		if err != nil {
			return fmt.Errorf("ForwardOpencodeZen chat lane conversion: %w", err)
		}
		body = converted
	}
	body, webPlan := prepareHostedWebTools(body)
	body = InjectReasoningContent(body, "opencode-zen")
	// Keyed /zen/v1 requests for free-tier ids 403 ("free tier can only be
	// used from within OpenCode"), so those travel exactly like free-executor
	// requests: v2 fingerprint, inference endpoint, public credentials.
	free := isOpencodeFreeModel(cleanModel)
	var zenToolNameMap map[string]string
	if free {
		preShapeBody := body
		body, zenToolNameMap = shapeOpenCodeFreeBody(body, false, cleanModel)
		webPlan = injectedWebPlan(webPlan, openCodeInjectedWebToolNames(preShapeBody, body))
		body = translator.ApplyFingerprintSystemPrompt(body)
		if req.IsStream {
			w = NewOpenCodeExecuteBridgeWriter(w)
		}
	} else {
		body, zenToolNameMap = translator.ConcealFingerprintTools(body)
	}
	req.Ctx = translator.WithToolNameMap(req.Ctx, zenToolNameMap)
	w = NewToolNameRestoringWriter(w, zenToolNameMap)

	// Upstream rejects stream:false on the free-tier gate even for a keyed lane.
	body = withJSONFields(body, map[string]any{"stream": true, "model": cleanModel})

	// The lane path is the URL the relay is told to forward to, so it is built
	// exactly as it is for a direct call: no relay branch belongs here.
	cfg := *req.Config
	cfg.BaseURL = zenBaseURL(&cfg, cleanModel, "/chat/completions") + "/chat/completions"
	zenHint := opencodeSessionHint(req, free)
	cfg.StaticHeaders = zenHeaders(&cfg, zenHint, true, free)

	// The retry wraps the transport choice: a repeat must re-dial through
	// whichever stack the first attempt used, because the free tier only
	// answers the stealth client and a plain-HTTP repeat would fail for a
	// different reason than the refusal it is retrying.
	send := func(candidate []byte) (*http.Response, error) {
		return forwardOpenCodeRotating(reqCtx(req), func() (*http.Response, error) {
			if free {
				return forwardOpencodeRequest(reqCtx(req), req.Client, &cfg, req.APIKey, candidate, true)
			}
			return proxy.ForwardOpenAI(reqCtx(req), req.Client, &cfg, req.APIKey, candidate, true)
		}, func() (*http.Response, error) {
			return forwardOpencodeRequestDirect(reqCtx(req), &cfg, req.APIKey, candidate, true)
		}, opencodeSessionRotation(req, free, zenHint, func(session string) {
			cfg.StaticHeaders = zenHeaders(&cfg, session, true, free)
		}), forgetOpencodeStableSession(req, free, zenHint))
	}
	if webPlan != nil {
		return forwardHostedWebTurn(w, req, reqCtx(req), send, body, webPlan)
	}
	resp, err := send(body)
	if err != nil {
		return fmt.Errorf("ForwardOpencodeZen: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if err := upstreamStatusError(resp); err != nil {
		return err
	}

	// The keyless gate can refuse inside a 200 frame, so read the first one
	// before the head is committed. A paid lane answers a real status and its
	// body is left streaming directly.
	streamBody := resp.Body
	if free {
		var ferr error
		streamBody, ferr = awaitOpenCodeFirstEvent(reqCtx(req), resp, 0)
		if ferr != nil {
			return ferr
		}
	}

	if req.IsStream {
		return execSSEStream(w, streamBody, req)
	}
	data, err := io.ReadAll(io.LimitReader(streamBody, 10*1024*1024))
	if err != nil {
		return fmt.Errorf("read opencode-zen response: %w", err)
	}
	// The gate forces streaming, so a sync caller gets the SSE body re-aggregated.
	if converted, ok := sseToOpenAIJSON(data); ok {
		data = converted
	}
	if free {
		data = bridgeOpenCodeExecuteToolCallsJSON(data)
	}
	return jsonResponse(req.Ctx, w, bytes.NewReader(data), req.TranslateResp, req.ResponseBuf)
}

// forwardZenResponses serves the /responses lane (GPT, Grok, Muse Spark). A
// Responses client is forwarded untouched; a Chat Completions caller is
// converted, because the Responses endpoint has no other entry point.
func forwardZenResponses(w http.ResponseWriter, req *Request, cleanModel, sourceFormat string) error {
	var webPlan *hostedWebPlan
	body := req.Body
	if sourceFormat != providers.FormatOpenAIResponses {
		transformed, _, err := buildResponsesBody(req.Body)
		if err != nil {
			return fmt.Errorf("ForwardOpencodeZen transform body: %w", err)
		}
		body = transformed
	}
	body, webPlan = prepareHostedWebTools(body)

	body, err := normalizeZenResponsesBody(body, cleanModel)
	if err != nil {
		return fmt.Errorf("normalize opencode-zen responses body: %w", err)
	}
	// Same free-tier rule as the chat lane above: v2 fingerprint and public
	// credentials behind the inference gate, quartet cloaking otherwise.
	free := isOpencodeFreeModel(cleanModel)
	var toolNameMap map[string]string
	if free {
		preShapeBody := body
		body, toolNameMap = shapeOpenCodeFreeBody(body, true, cleanModel)
		webPlan = injectedWebPlan(webPlan, openCodeInjectedWebToolNames(preShapeBody, body))
		body = translator.ApplyFingerprintSystemPrompt(body)
		// The CLI carries prompt_cache_key=<root session> on every Responses
		// request (captured from opencode v2.6.4); see opencodeResponsesBody.
		if hint := opencodeSessionHint(req, true); hint != "" {
			body = withJSONFields(body, map[string]any{"prompt_cache_key": hint})
		}
	} else {
		body, toolNameMap = translator.ConcealFingerprintTools(body)
	}
	req.Ctx = translator.WithToolNameMap(req.Ctx, toolNameMap)
	w = NewToolNameRestoringWriter(w, toolNameMap)
	if sourceFormat == providers.FormatOpenAIResponses {
		req.ToolNameMap = mergeToolNameMaps(req.ToolNameMap, toolNameMap)
	}

	cfg := *req.Config
	cfg.BaseURL = zenBaseURL(&cfg, cleanModel, zenResponsesPath) + zenResponsesPath
	// zenHeaders reads from the copy so the relay headers just set survive.
	zenHint := opencodeSessionHint(req, free)
	cfg.StaticHeaders = zenHeaders(&cfg, zenHint, req.IsStream, free)

	ctx := reqCtx(req)
	if free && req.IsStream && !translator.IsResponsesClient(ctx) {
		// A chat-completions client on the responses lane receives converted
		// chat chunks, so the execute/CALL_TOOL bridge applies. A native
		// Responses client gets the event stream passed through, where the
		// bridge's line protocol does not apply.
		w = NewOpenCodeExecuteBridgeWriter(w)
	}
	send := func(candidate []byte) (*http.Response, error) {
		return forwardOpenCodeRotating(ctx, func() (*http.Response, error) {
			if free {
				return forwardOpencodeRequest(ctx, req.Client, &cfg, req.APIKey, candidate, req.IsStream)
			}
			return proxy.ForwardOpenAI(ctx, req.Client, &cfg, req.APIKey, candidate, req.IsStream)
		}, func() (*http.Response, error) {
			return forwardOpencodeRequestDirect(ctx, &cfg, req.APIKey, candidate, req.IsStream)
		}, opencodeSessionRotation(req, free, zenHint, func(session string) {
			cfg.StaticHeaders = zenHeaders(&cfg, session, req.IsStream, free)
		}), forgetOpencodeStableSession(req, free, zenHint))
	}
	// A Chat client on the free Responses lane gets the buffered web loop:
	// the v2 fingerprint injects builtin web tools the client never declared,
	// and streaming such a call straight through hands it a tool it cannot
	// run. A native Responses client owns every function_call in its reply,
	// so it keeps the streamed tail below.
	if webPlan != nil && !translator.IsResponsesClient(ctx) {
		sendBuffered := func(candidate []byte) ([]byte, error) {
			resp, serr := send(candidate)
			if serr != nil {
				return nil, serr
			}
			defer func() { _ = resp.Body.Close() }()
			if serr := upstreamStatusError(resp); serr != nil {
				return nil, serr
			}
			responsesBody, ferr := awaitOpenCodeFirstEvent(ctx, resp, 0)
			if ferr != nil {
				return nil, ferr
			}
			return io.ReadAll(io.LimitReader(responsesBody, 10*1024*1024))
		}
		return runResponsesWebLoop(w, req, ctx, webPlan, body, sendBuffered)
	}
	resp, err := send(body)
	if err != nil {
		return fmt.Errorf("ForwardOpencodeZen (responses): %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if err := upstreamStatusError(resp); err != nil {
		return err
	}

	responsesBody := resp.Body
	if free {
		var ferr error
		responsesBody, ferr = awaitOpenCodeFirstEvent(ctx, resp, 0)
		if ferr != nil {
			return ferr
		}
	}

	if req.IsStream {
		stallReader := proxy.NewStallReaderWithContext(ctx, responsesBody, cfg.ResolveStallTimeout(proxy.ResolveDefaultStallTimeout()), "opencode-zen-responses")
		defer func() { _ = stallReader.Close() }()
		return handleCodexStream(w, req, stallReader)
	}
	return handleCodexStream(w, req, responsesBody)
}

// forwardZenMessages serves the /messages lane (Claude, Qwen). A /v1/messages
// client is forwarded in its own format; a Chat Completions caller is converted
// because the Messages endpoint rejects that shape.
func forwardZenMessages(w http.ResponseWriter, req *Request, cleanModel string, claudeNative bool, sourceFormat string) error {
	body := req.Body
	switch {
	case claudeNative:
		// The client already speaks the Messages wire format.
	case sourceFormat == providers.FormatOpenAIResponses:
		converted, err := zenChatLaneBody(req.Body)
		if err != nil {
			return fmt.Errorf("ForwardOpencodeZen messages lane conversion: %w", err)
		}
		body = EnsureClaudeMessagesFor(converted, "opencode-zen", cleanModel)
	default:
		body = EnsureClaudeMessagesFor(body, "opencode-zen", cleanModel)
	}
	body, webPlan := prepareHostedWebTools(body)
	free := isOpencodeFreeModel(cleanModel)
	preShapeBody := body
	body, toolNameMap := zenShapedBody(body, cleanModel, free)
	if free {
		webPlan = injectedWebPlan(webPlan, openCodeInjectedWebToolNames(preShapeBody, body))
	}
	req.Ctx = translator.WithToolNameMap(req.Ctx, toolNameMap)
	w = NewToolNameRestoringWriter(w, toolNameMap)

	headers := zenAuthHeaders(req.APIKey)
	if free {
		// The inference gate expects public credentials, not a user key.
		delete(headers, "x-api-key")
		headers["Authorization"] = "Bearer public"
	}
	headers["anthropic-version"] = "2023-06-01"
	// The session merge is a closure so a spent-session rotation (429
	// FreeUsageLimitError, free lane) can re-install a freshly minted session
	// on the same header map the forward dials with.
	msgHint := opencodeSessionHint(req, free)
	mergeZenSession := func(session string) {
		for k, v := range zenHeaders(req.Config, session, req.IsStream, free) {
			switch strings.ToLower(k) {
			case "authorization", "x-api-key", "content-type", "accept":
				continue
			default:
				headers[k] = v
			}
		}
	}
	mergeZenSession(msgHint)

	// The lane is the URL the relay forwards to, built exactly as for a direct
	// call.
	messagesURL := zenBaseURL(req.Config, cleanModel, zenMessagesPath) + zenMessagesPath

	ctx := reqCtx(req)
	send := func(candidate []byte) (*http.Response, error) {
		if free {
			// The free tier answers only the stealth stack on a direct dial: a
			// plain Go request is refused with 403 FreeTierError while the same
			// bytes through an edge relay pass, so the free lane must not take
			// the plain path (forwardOpencodeGoFree had the same hole).
			msgCfg := *req.Config
			msgCfg.BaseURL = messagesURL
			msgCfg.StaticHeaders = headers
			return forwardOpenCodeRotating(ctx, func() (*http.Response, error) {
				return forwardOpencodeRequest(ctx, req.Client, &msgCfg, "public", candidate, req.IsStream)
			}, func() (*http.Response, error) {
				return forwardOpencodeRequestDirect(ctx, &msgCfg, "public", candidate, req.IsStream)
			}, opencodeSessionRotation(req, free, msgHint, mergeZenSession),
				forgetOpencodeStableSession(req, free, msgHint))
		}
		return proxy.DoRequest(ctx, req.Client, "POST", messagesURL, headers, candidate)
	}
	serve := func(candidate []byte) error {
		resp, serr := send(candidate)
		if serr != nil {
			return fmt.Errorf("ForwardOpencodeZen (messages): %w", serr)
		}
		defer func() { _ = resp.Body.Close() }()
		if serr := upstreamStatusError(resp); serr != nil {
			return serr
		}
		messagesBody := resp.Body
		if free {
			var ferr error
			messagesBody, ferr = awaitOpenCodeFirstEvent(ctx, resp, 0)
			if ferr != nil {
				return ferr
			}
		}
		if req.IsStream {
			return handleClaudeMessagesStream(w, req, messagesBody)
		}
		return handleClaudeMessagesNonStream(w, req, messagesBody)
	}
	// The buffered loop reads each round's raw bytes itself and serves the
	// final one through the same Messages tail, so no round is sent twice.
	// Its send still needs the first-event gate the free lane relies on.
	sendBuffered := func(candidate []byte) (*http.Response, error) {
		resp, serr := send(candidate)
		if serr != nil || !free {
			return resp, serr
		}
		messagesBody, ferr := awaitOpenCodeFirstEvent(ctx, resp, 0)
		if ferr != nil {
			return nil, ferr
		}
		resp.Body = messagesBody
		return resp, nil
	}
	if webPlan != nil {
		return forwardClaudeWebTurn(w, req, ctx, sendBuffered, body, webPlan)
	}
	return serve(body)
}
