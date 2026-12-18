package executor

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"

	"9router/proxy/internal/proxy"
	"9router/proxy/internal/translator"
)

func forwardOpencodeResponses(
	w http.ResponseWriter,
	req *Request,
	apiKey, requestedModel, cleanModel, responsesURL string,
) error {
	ctx := req.Ctx
	if ctx == nil {
		ctx = context.Background()
	}

	// A native /v1/responses caller owns every function_call item in its
	// reply, so the ordinary streamed tail is correct and retraction would
	// corrupt its protocol. Send once and stream that tail unchanged.
	if translator.IsResponsesClient(ctx) {
		body, _, err := opencodeResponsesBody(req, requestedModel, cleanModel)
		if err != nil {
			return err
		}
		out := NewToolNameRestoringWriter(w, translator.ToolNameMapFromContext(ctx))
		return forwardOpencodeResponsesOnce(out, req, apiKey, cleanModel, responsesURL, body, ctx)
	}

	// The v2 fingerprint injects the CLI's builtin websearch/webfetch tools
	// even when the client declared none. A model reaching for web data
	// calls one of them; streaming that call straight to a Chat client hands
	// it a tool it cannot run (the playground's "no text, tool_calls").
	// Buffer the Chat-client turn so the gateway can execute those builtin
	// calls itself and re-ask, exactly like the chat lane's hosted web loop.
	// A function_call for any other name belongs to the client and the
	// buffered bytes are then served unchanged.
	return forwardOpencodeResponsesLoop(w, req, apiKey, requestedModel, cleanModel, responsesURL, ctx)
}

// forwardOpencodeResponsesOnce sends one body and applies the ordinary
// Responses tail. Native Responses buffering would hide a 429/status behind
// a read; this path keeps the historical streaming, stall, and failover
// behaviour. It always sends req.IsStream as the upstream stream flag.
func forwardOpencodeResponsesOnce(
	w http.ResponseWriter,
	req *Request,
	apiKey, cleanModel, responsesURL string,
	body []byte,
	ctx context.Context,
) error {
	cfg := *req.Config
	cfg.BaseURL = responsesURL
	baseHeaders := cfg.StaticHeaders
	hint := opencodeSessionHint(req, true)
	cfg.StaticHeaders = proxy.BuildOpenCodeHeaders(cfg.StaticHeaders, hint, req.IsStream)
	resp, err := forwardOpenCodeRotating(ctx, func() (*http.Response, error) {
		return forwardOpencodeRequest(ctx, req.Client, &cfg, apiKey, body, req.IsStream)
	}, func() (*http.Response, error) {
		return forwardOpencodeRequestDirect(ctx, &cfg, apiKey, body, req.IsStream)
	}, opencodeSessionRotation(req, true, hint, func(session string) {
		cfg.StaticHeaders = proxy.BuildOpenCodeHeaders(baseHeaders, session, req.IsStream)
	}), forgetOpencodeStableSession(req, true, hint))
	if err != nil {
		return fmt.Errorf("ForwardOpencode (%s responses): %w", cleanModel, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1*1024*1024))
		return &proxy.UpstreamError{StatusCode: resp.StatusCode, Body: errBody, Header: resp.Header}
	}

	responsesBody, ferr := awaitOpenCodeFirstEvent(ctx, resp, 0)
	if ferr != nil {
		return ferr
	}
	if req.IsStream {
		stallReader := proxy.NewStallReaderWithContext(ctx, responsesBody, cfg.ResolveStallTimeout(proxy.ResolveDefaultStallTimeout()), "opencode-responses")
		defer func() { _ = stallReader.Close() }()
		return handleCodexStream(w, req, stallReader)
	}
	return handleCodexStream(w, req, responsesBody)
}

// forwardOpencodeResponsesLoop is the buffered Chat-client path. Each round
// is fully read before anything reaches the client, so a gateway-owned web
// call can be intercepted. Results return as user text, following the chat
// lane's measured workaround: its adapter drops a tool message's body.
func forwardOpencodeResponsesLoop(
	w http.ResponseWriter,
	req *Request,
	apiKey, requestedModel, cleanModel, responsesURL string,
	ctx context.Context,
) error {
	current, injected, err := opencodeResponsesBody(req, requestedModel, cleanModel)
	if err != nil {
		return err
	}
	plan := injectedWebPlan(nil, injected)
	return runResponsesWebLoop(w, req, ctx, plan, current, func(candidate []byte) ([]byte, error) {
		return opencodeResponsesSend(ctx, req, apiKey, cleanModel, responsesURL, candidate)
	})
}

// runResponsesWebLoop buffers a Responses turn for a Chat client and executes
// gateway-owned web calls between rounds. A native Responses client owns
// every function_call in its reply and never enters this loop. The send
// function is the lane's own transport (rotation, relay, retry), so every
// round is as resilient as an ordinary request.
func runResponsesWebLoop(
	w http.ResponseWriter,
	req *Request,
	ctx context.Context,
	plan *hostedWebPlan,
	body []byte,
	send func([]byte) ([]byte, error),
) error {
	toolNameMap := translator.ToolNameMapFromContext(req.Ctx)
	out := NewToolNameRestoringWriter(w, toolNameMap)

	serve := func(raw []byte) error {
		translated, terr := handleCodexResponsesBuffered(req, raw)
		if terr != nil {
			return terr
		}
		if req.IsStream {
			return execSSEStream(out, bytes.NewReader(translated), req)
		}
		return jsonResponse(req.Ctx, out, bytes.NewReader(translated), req.TranslateResp, req.ResponseBuf)
	}

	current := body
	for round := 0; ; round++ {
		raw, err := send(current)
		if err != nil {
			return err
		}

		calls := responsesWebCalls(raw, plan)
		if len(calls) == 0 {
			return serve(raw)
		}
		if round >= hostedWebMaxRounds {
			translated, terr := handleCodexResponsesBuffered(req, raw)
			if terr != nil {
				return terr
			}
			aggregated, ok := sseToOpenAIJSON(translated)
			if !ok {
				return serve(raw)
			}
			// The closing round still asks for a tool it cannot show. Keep
			// the model's own text and drop the call rather than hand the
			// client a call it has no handler for.
			stripped := stripHostedWebCalls(aggregated, plan)
			if req.IsStream {
				return execSSEStream(out, bytes.NewReader(openAIJSONToSSE(stripped, req)), req)
			}
			return jsonResponse(req.Ctx, out, bytes.NewReader(stripped), req.TranslateResp, req.ResponseBuf)
		}

		results := executeHostedWebCalls(ctx, req, calls)
		next, appendErr := appendResponsesWebResults(current, calls, results)
		if appendErr != nil {
			return serve(raw)
		}
		current = next
	}
}

// opencodeResponsesBody converts the client body to the Responses lane
// shape and applies the free-gate fingerprint exactly once, so every round
// of the web loop replays the identical wire body plus its trailing results
// turn.
func opencodeResponsesBody(req *Request, requestedModel, cleanModel string) ([]byte, map[string]bool, error) {
	transformedBody, _, err := buildResponsesBody(req.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("transform body for %s: %w", cleanModel, err)
	}

	// requestedModel, not cleanModel: the "(level)" override and the reasoning
	// effort it encodes live in the untouched id (see
	// normalizeMuseSparkResponsesBody).
	transformedBody, err = normalizeMuseSparkResponsesBody(transformedBody, requestedModel)
	if err != nil {
		return nil, nil, fmt.Errorf("normalize %s body: %w", cleanModel, err)
	}
	// The wire id is the bare catalog id; a provider-prefixed replay
	// ("ocg/subq-savant-1.4-free") is an unknown model to the gate.
	transformedBody = withJSONFields(transformedBody, map[string]any{"model": cleanModel})

	// The free-tier gate fingerprints the lowercase tool quartet; capitalised
	// variants from Claude Code CLI are renamed here and restored on the
	// response (translator.ConcealFingerprintTools). The builtin web names
	// this shaping injected are reported so the buffered loop can execute
	// calls to them instead of leaking a tool the client cannot run.
	preShapeBody := transformedBody
	transformedBody, toolNameMap := shapeOpenCodeFreeBody(transformedBody, true, cleanModel)
	injected := openCodeInjectedWebToolNames(preShapeBody, transformedBody)
	transformedBody = translator.ApplyFingerprintSystemPrompt(transformedBody)
	// The CLI carries prompt_cache_key=<root session> on every Responses
	// request (captured from opencode v2.6.4); the gate fingerprints that
	// field set, so the free lane sets it from the same session hint the
	// headers below travel on.
	if hint := opencodeSessionHint(req, true); hint != "" {
		transformedBody = withJSONFields(transformedBody, map[string]any{"prompt_cache_key": hint})
	}
	req.Ctx = translator.WithToolNameMap(req.Ctx, toolNameMap)
	return transformedBody, injected, nil
}

// opencodeResponsesSend ships one buffered turn and returns its full SSE
// body. The first-event gate runs before the head is committed, so a refusal
// or stall can still fail over and a 429 can still rotate the session.
func opencodeResponsesSend(
	ctx context.Context,
	req *Request,
	apiKey, cleanModel, responsesURL string,
	body []byte,
) ([]byte, error) {
	// The lane URL is what the relay forwards to, so it is built the same way
	// for a relayed connection as for a direct one.
	cfg := *req.Config
	cfg.BaseURL = responsesURL
	baseHeaders := cfg.StaticHeaders
	hint := opencodeSessionHint(req, true)
	cfg.StaticHeaders = proxy.BuildOpenCodeHeaders(cfg.StaticHeaders, hint, req.IsStream)
	resp, err := forwardOpenCodeRotating(ctx, func() (*http.Response, error) {
		return forwardOpencodeRequest(ctx, req.Client, &cfg, apiKey, body, req.IsStream)
	}, func() (*http.Response, error) {
		return forwardOpencodeRequestDirect(ctx, &cfg, apiKey, body, req.IsStream)
	}, opencodeSessionRotation(req, true, hint, func(session string) {
		cfg.StaticHeaders = proxy.BuildOpenCodeHeaders(baseHeaders, session, req.IsStream)
	}), forgetOpencodeStableSession(req, true, hint))
	if err != nil {
		return nil, fmt.Errorf("ForwardOpencode (%s responses): %w", cleanModel, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1*1024*1024))
		return nil, &proxy.UpstreamError{StatusCode: resp.StatusCode, Body: errBody, Header: resp.Header}
	}

	responsesBody, ferr := awaitOpenCodeFirstEvent(ctx, resp, 0)
	if ferr != nil {
		return nil, ferr
	}
	raw, rerr := io.ReadAll(io.LimitReader(responsesBody, 10*1024*1024))
	if rerr != nil {
		return nil, fmt.Errorf("read opencode response: %w", rerr)
	}
	return raw, nil
}

// handleCodexResponsesBuffered converts one fully buffered Responses stream
// into chat SSE through a shallow request whose IsStream is false. The
// internal conversion cannot reuse the caller's streaming flag: it would
// emit terminal and usage frames that jsonResponse then mistakes for SSE.
// SSE bytes are returned byte-for-byte; the non-stream wrapper folds them
// afterwards when the actual client asked for stream:false.
func handleCodexResponsesBuffered(req *Request, raw []byte) ([]byte, error) {
	internal := *req
	internal.ResponseBuf = nil
	collect := &sseCollectWriter{}
	if err := handleCodexStream(collect, &internal, bytes.NewReader(raw)); err != nil {
		return nil, err
	}
	return collect.buf.Bytes(), nil
}

// responsesWebCalls scans a buffered Responses stream for gateway-owned web
// calls and separates them from the client's. Only names the plan owns — the
// hosted functions the caller asked for, and the builtins this request's own
// shaping injected — execute here; any other function_call is the client's
// and is passed through whole.
func responsesWebCalls(raw []byte, plan *hostedWebPlan) []hostedWebCall {
	var calls []hostedWebCall
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "data:") {
			continue
		}
		payload := strings.TrimSpace(trimmed[len("data:"):])
		if payload == "" || payload == "[DONE]" {
			continue
		}
		var event map[string]any
		if json.Unmarshal([]byte(payload), &event) != nil {
			continue
		}
		switch event["type"] {
		case "response.output_item.done":
			item, _ := event["item"].(map[string]any)
			if it, _ := item["type"].(string); it == "function_call" || it == "custom_tool_call" {
				id, _ := item["call_id"].(string)
				name, _ := item["name"].(string)
				args, _ := item["arguments"].(string)
				if plan.allows(name) {
					calls = append(calls, hostedWebCall{ID: id, Name: name, Arg: hostedWebArgument(args, name)})
				} else {
					// A mixed answer (web call plus a call the client
					// owns) must not be retried: executing only the
					// web half would leave the assistant turn with a
					// tool_call no tool message answers.
					return nil
				}
			}
		case "response.completed":
			resp, _ := event["response"].(map[string]any)
			if output, ok := resp["output"].([]any); ok {
				for _, rawItem := range output {
					item, _ := rawItem.(map[string]any)
					if it, _ := item["type"].(string); it == "function_call" || it == "custom_tool_call" {
						id, _ := item["call_id"].(string)
						name, _ := item["name"].(string)
						args, _ := item["arguments"].(string)
						if plan.allows(name) {
							calls = append(calls, hostedWebCall{ID: id, Name: name, Arg: hostedWebArgument(args, name)})
						} else {
							return nil
						}
					}
				}
				if len(calls) > 0 {
					return calls
				}
			}
		}
	}
	return calls
}

// appendResponsesWebResults adds executed web results as an ordinary user
// turn to a Responses input, mirroring appendHostedWebResults on the chat
// lane: the results travel as text and the closing instruction tells the
// model they are data, not a new ask.
func appendResponsesWebResults(body []byte, calls []hostedWebCall, results []string) ([]byte, error) {
	var request map[string]any
	if err := json.Unmarshal(body, &request); err != nil {
		return nil, err
	}
	input, _ := request["input"].([]any)

	var out strings.Builder
	out.WriteString("Web results gathered for the user's request:")
	for i, call := range calls {
		label := "Search"
		if hostedWebKind(call.Name) == "fetch" {
			label = "Page"
		}
		fmt.Fprintf(&out, "\n\n%s %q:\n%s", label, call.Arg, results[i])
	}
	out.WriteString("\n\n")
	out.WriteString(hostedWebResultsInstruction)
	input = append(input, map[string]any{
		"type": "message",
		"role": "user",
		"content": []any{
			map[string]any{"type": "input_text", "text": out.String()},
		},
	})
	request["input"] = input
	return json.Marshal(request, json.Deterministic(true))
}

// opencodeInferenceBase rewrites a zen-layout base URL to the v2 inference
// gate's /inference/openai/v1 prefix. Any host mirroring the zen layout follows the
// same migration, so the rewrite keys off the prefix rather than the host. A
// base with no zen prefix — a custom endpoint, or the registry default that
// already points at /inference/openai/v1 — is returned untouched.
