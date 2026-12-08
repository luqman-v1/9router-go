package executor

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/translator"
)

func ForwardOpencode(w http.ResponseWriter, req *Request) error {
	apiKey := req.APIKey
	if apiKey == "" {
		apiKey = "public"
	}

	var reqObj struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal(req.Body, &reqObj)
	cleanModel := strings.TrimPrefix(reqObj.Model, "oc/")
	cleanModel = strings.TrimPrefix(cleanModel, "opencode/")
	if parenIdx := strings.IndexByte(cleanModel, '('); parenIdx != -1 {
		cleanModel = cleanModel[:parenIdx]
	}

	if isOpencodeResponsesModel(cleanModel) {
		// Models whose only live API is the Responses lane (muse-spark,
		// subq-savant). A Chat client is translated, because the gate's chat
		// adapter mints a function_call_output with no valid output for a tool
		// result and answers 400 validation_error.
		return forwardOpencodeResponses(w, req, apiKey, reqObj.Model, cleanModel,
			opencodeInferenceBase(req.Config.BaseURL)+"/responses")
	}

	// A hosted web declaration cannot travel this lane: the provider runs the
	// tool itself and its Chat adapter cannot carry the result. Replace it with
	// gateway-executed functions before shaping, and remember the plan so the
	// calls are executed after the model asks for them.
	body, webPlan := prepareHostedWebTools(req.Body)
	body = InjectReasoningContent(body, "opencode")
	// The free lane's MiMo route streams thinking as reasoning +
	// reasoning_details[] instead of reasoning_content; the passthrough lifts
	// the alias so OpenAI-shaped clients see the thinking. Every other model
	// on the lane already emits reasoning_content, so the lift is a no-op
	// there (upstream quirks.reasoningAliasFields).
	req.LiftReasoningAliases = true
	// opencode Chat Completions path: same conceal + restore of tool names.
	// The v2 shaper also injects the CLI's builtin websearch/webfetch even
	// when the client declared none; a call to one of those is the gateway's
	// to execute (the client has no handler for a tool it never declared),
	// while a builtin the caller declared itself stays the caller's.
	preShapeBody := body
	body, toolNameMap := shapeOpenCodeFreeBody(body, false, cleanModel)
	webPlan = injectedWebPlan(webPlan, openCodeInjectedWebToolNames(preShapeBody, body))
	body = translator.ApplyFingerprintSystemPrompt(body)
	req.Ctx = translator.WithToolNameMap(req.Ctx, toolNameMap)
	w = NewToolNameRestoringWriter(w, toolNameMap)
	// Strict models wrap caller tool calls as execute/CALL_TOOL; hand the
	// client back its own spelling. The bridge buffers whole SSE lines, so it
	// may only wrap a streaming response — the non-streaming lane rewrites
	// the re-aggregated JSON instead (bridgeOpenCodeExecuteToolCallsJSON).
	if req.IsStream {
		w = NewOpenCodeExecuteBridgeWriter(w)
	}

	// Upstream OpenCode free tier strictly requires stream=true.
	// Non-streaming calls are blocked with 403 FreeTierError.
	var reqMap map[string]any
	if err := json.Unmarshal(body, &reqMap); err == nil {
		reqMap["stream"] = true
		if cleanModel != "" {
			reqMap["model"] = cleanModel
		}
		// A reasoning model spends the same output ceiling on its thinking as on
		// the answer, so a small client budget returns empty content with
		// finish_reason "length" — see output_budget.go for the measurements.
		clampOpenCodeOutputBudget(reqMap, "opencode", cleanModel)
		includeStreamUsage(reqMap)
		// The free backend validates reasoning_effort against the plain
		// OpenAI enum and answers 400 "Invalid option" for "auto", which
		// adaptive thinking (Claude Code's thinking:{type:"adaptive"})
		// arrives as. Omitting it lets the upstream pick its own default,
		// which is what adaptive means.
		if v, ok := reqMap["reasoning_effort"].(string); ok && v == "auto" {
			delete(reqMap, "reasoning_effort")
		}
		// Deterministic marshaling keeps the serialized request prefix
		// stable across turns, which DeepSeek's prefix prompt cache
		// requires; json/v2 randomizes map member order by default.
		if b, err := marshalOpenCodeFreeChatBody(reqMap); err == nil {
			body = b
		}
	}

	// One lane URL for both egress paths: a relay forwards to whatever this names.
	cfg := *req.Config
	cfg.BaseURL = opencodeChatURL(cfg.BaseURL)
	baseHeaders := cfg.StaticHeaders
	hint := opencodeSessionHint(req, true)
	cfg.StaticHeaders = proxy.BuildOpenCodeHeaders(cfg.StaticHeaders, hint, true)

	ctx := req.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	send := func(candidate []byte) (*http.Response, error) {
		return forwardOpenCodeRotating(ctx, func() (*http.Response, error) {
			return forwardOpencodeRequest(ctx, req.Client, &cfg, apiKey, candidate, true)
		}, func() (*http.Response, error) {
			return forwardOpencodeRequestDirect(ctx, &cfg, apiKey, candidate, true)
		}, opencodeSessionRotation(req, true, hint, func(session string) {
			cfg.StaticHeaders = proxy.BuildOpenCodeHeaders(baseHeaders, session, true)
		}), forgetOpencodeStableSession(req, true, hint))
	}
	// The hosted-web loop buffers the turn until the model either answers or
	// calls a web tool; ordinary turns take the single-shot path below.
	if webPlan != nil {
		return forwardHostedWebTurn(w, req, ctx, send, body, webPlan)
	}
	resp, err := send(body)
	if err != nil {
		return fmt.Errorf("ForwardOpencode: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1*1024*1024))
		return &proxy.UpstreamError{StatusCode: resp.StatusCode, Body: errBody, Header: resp.Header}
	}

	// Read the first SSE frame before committing 200 OK. The free-tier gate can
	// answer a refusal inside a 200 frame, or stall before its first one, and
	// once the response head is on the wire no failover is possible — so this
	// has to happen here rather than inside the stream writer.
	streamBody, ferr := awaitOpenCodeFirstEvent(ctx, resp, 0)
	if ferr != nil {
		return ferr
	}

	if req.IsStream {
		return execSSEStream(w, streamBody, req)
	}
	data, err := io.ReadAll(io.LimitReader(streamBody, 10*1024*1024))
	if err != nil {
		return fmt.Errorf("read opencode response: %w", err)
	}
	if converted, ok := sseToOpenAIJSON(data); ok {
		data = converted
	}
	data = bridgeOpenCodeExecuteToolCallsJSON(data)
	return jsonResponse(req.Ctx, w, bytes.NewReader(data), req.TranslateResp, req.ResponseBuf)
}

// forwardOpencodeResponses serves a model whose only live API is the
// inference gate's /responses endpoint. A Chat Completions body is converted
// here rather than forwarded: the gate's chat adapter turns a `tool` message
// into a function_call_output it cannot fill, so every tool round-trip fails
// `input/N/output: must be string; must be array` while the Responses body
// carries the result in output[] and validates.
//
// responsesURL is the lane URL derived from the provider's own base
// (opencodeInferenceBase for the free lane, opencodeGoInferenceBase for free
// ids reached through the go provider).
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
func opencodeInferenceBase(base string) string {
	base = strings.TrimRight(base, "/")
	base = strings.TrimSuffix(base, "/chat/completions")
	base = strings.TrimSuffix(base, "/messages")
	base = strings.TrimSuffix(base, "/responses")
	switch {
	case strings.HasSuffix(base, "/zen/v1"):
		return strings.TrimSuffix(base, "/zen/v1") + "/inference/openai/v1"
	case strings.HasSuffix(base, "/inference/openai/v1"):
		return base
	case strings.HasSuffix(base, "/inference/v1"):
		return strings.TrimSuffix(base, "/inference/v1") + "/inference/openai/v1"
	default:
		return base
	}
}

// opencodeMessagesInferenceBase keeps a zen-layout base URL on the legacy
// /inference/v1 prefix: the v2 gate's /inference/openai/v1 surface has no
// /messages route (404), while the legacy prefix still serves Claude
// Messages. Mirrors opencodeInferenceBase, keyed off the prefix rather than
// the host.
func opencodeMessagesInferenceBase(base string) string {
	base = strings.TrimRight(base, "/")
	base = strings.TrimSuffix(base, "/chat/completions")
	base = strings.TrimSuffix(base, "/messages")
	base = strings.TrimSuffix(base, "/responses")
	switch {
	case strings.HasSuffix(base, "/zen/v1"):
		return strings.TrimSuffix(base, "/zen/v1") + "/inference/v1"
	case strings.HasSuffix(base, "/inference/openai/v1"):
		return strings.TrimSuffix(base, "/inference/openai/v1") + "/inference/v1"
	case strings.HasSuffix(base, "/inference/v1"):
		return base
	default:
		return base
	}
}

func opencodeChatURL(base string) string {
	base = strings.TrimRight(base, "/")
	if !strings.HasSuffix(base, "/chat/completions") {
		return base
	}
	trimmed := strings.TrimSuffix(base, "/chat/completions")
	if strings.HasSuffix(trimmed, "/zen/v1") {
		return strings.TrimSuffix(trimmed, "/zen/v1") + "/inference/openai/v1/chat/completions"
	}
	if strings.HasSuffix(trimmed, "/inference/v1") {
		return strings.TrimSuffix(trimmed, "/inference/v1") + "/inference/openai/v1/chat/completions"
	}
	return base
}

// isOpencodeFreeModel reports whether a bare model id belongs to the OpenCode
// free tier. Keyed zen requests for these ids answer 403 ("free tier can only
// be used from within OpenCode"), so the zen lane forwards them to the
// keyless /inference/v1 gate with public credentials. The source of truth is
// the curated registry and -free suffix matching (providers.IsOpencodeFreeTierModel).
func isOpencodeFreeModel(cleanModel string) bool {
	base := cleanModel
	if parenIdx := strings.IndexByte(base, '('); parenIdx != -1 {
		base = base[:parenIdx]
	}
	// IsOpencodeFreeTierModel handles catalog membership and -free suffix rules,
	// keeping resolution consistent across all three lanes (free, zen, go).
	for _, provider := range []string{"opencode", "opencode-zen", "opencode-go"} {
		if providers.IsOpencodeFreeTierModel(provider, base) {
			return true
		}
	}
	return false
}

var opencodeGoMessagesModels = map[string]bool{
	"claude-haiku-5-5": true,
	"minimax-m3":       true,
	"minimax-m2.7":     true,
	"minimax-m2.5":     true,
	"qwen3.8-max":      true,
	"qwen3.8-flash":    true,
	"qwen3.7-max":      true,
	"qwen3.7-plus":     true,
	"qwen3.6-plus":     true,
}

// EnsureClaudeMessages exposes the OpenAI→Claude Messages request conversion
// (see ensureMessagesMaxTokens) for the fallback path, which forwards raw
// OpenAI-format bodies to Anthropic-native upstreams.
