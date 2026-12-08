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

// Hosted web tools on the keyless OpenCode lanes.
//
// A client that declares a server-side tool — {"type":"web_search"} is the
// common one — cannot have it forwarded: the provider runs the search itself,
// and its Chat adapter then fails the turn mid-stream with "Unsupported
// Responses output item: web_search_call". Dropping the declaration (see
// dropHostedToolDeclarations) stops the crash but leaves the model with no
// web access at all.
//
// This file is the missing half: a declared hosted web tool is replaced by a
// function of the same purpose, and when the model calls it the gateway
// executes the call through its own /v1/search or /v1/web/fetch lane and
// feeds the result back as a tool message. From the model's point of view it
// is an ordinary function tool; from the client's, the hosted capability it
// asked for produced web-grounded text. The turn is buffered until the model
// either answers or calls the tool, because a tool call cannot be retracted
// once its preamble has been streamed.
const (
	hostedSearchName = "web_search"
	hostedFetchName  = "web_fetch"

	// hostedWebMaxRounds is how many tool executions one turn may run. A
	// second round lets the model search, then fetch a promising result; a
	// third only replays a loop the caller never asked to pay for.
	hostedWebMaxRounds = 2

	// hostedWebResultsInstruction closes the results message. The lane's chat
	// adapter drops the body of a tool message (the model sees `[]`), so the
	// results travel as ordinary user text and the model has to be told they
	// are data rather than a new turn.
	hostedWebResultsInstruction = "Answer the user's request using the results above, citing source URLs. Do not call any tool."

	hostedSearchResultLimit = 8000
	hostedFetchResultLimit  = 12000
)

// hostedWebPlan records which hosted tools the client asked for, so the
// synthesized functions and their executions stay scoped to that request.
type hostedWebPlan struct {
	Search bool
	Fetch  bool
	// BuiltinSearch / BuiltinFetch record that this request's own v2 shaping
	// injected the genuine websearch/webfetch declarations the caller never
	// declared. A call to a builtin the caller declared itself is never
	// intercepted: the shaper skips that name, so it stays client-owned.
	BuiltinSearch bool
	BuiltinFetch  bool
}

// hostedSearchTypes / hostedFetchTypes are the declaration kinds that mean
// server-side web access. Kept local: the Responses lane's hosted set also
// covers file_search and code_interpreter, which have no lane here.
var hostedSearchTypes = map[string]bool{
	"web_search": true, "web_search_preview": true,
	"web_search_2025_08_26": true, "web_search_preview_2025_03_11": true,
}

var hostedFetchTypes = map[string]bool{
	"web_fetch": true, "web_fetch_preview": true,
}

// prepareHostedWebTools rewrites the client's hosted web declarations into
// gateway-executed functions. A body with none is returned untouched, and the
// whole feature stays off the ordinary path.
func prepareHostedWebTools(body []byte) ([]byte, *hostedWebPlan) {
	var request map[string]any
	if len(body) == 0 || json.Unmarshal(body, &request) != nil {
		return body, nil
	}
	tools, ok := request["tools"].([]any)
	if !ok || len(tools) == 0 {
		return body, nil
	}
	plan := &hostedWebPlan{}
	out := make([]any, 0, len(tools))
	for _, tool := range tools {
		m, _ := tool.(map[string]any)
		typ, _ := m["type"].(string)
		typ = strings.TrimSpace(typ)
		switch {
		case hostedSearchTypes[typ]:
			plan.Search = true
			continue
		case hostedFetchTypes[typ]:
			plan.Fetch = true
			continue
		}
		out = append(out, tool)
	}
	if !plan.Search && !plan.Fetch {
		return body, nil
	}
	if plan.Search {
		out = append(out, hostedWebFunction(hostedSearchName,
			"Search the web. Call this with a short query whenever the answer needs current or external facts; it returns ranked results with titles, URLs and snippets.",
			"query", "Search query"))
	}
	if plan.Fetch {
		out = append(out, hostedWebFunction(hostedFetchName,
			"Fetch a web page and return its readable text. Use it on a URL from a search result when the snippet is not enough.",
			"url", "HTTP or HTTPS URL to fetch"))
	}
	request["tools"] = out
	rewritten, err := json.Marshal(request, json.Deterministic(true))
	if err != nil {
		return body, nil
	}
	return rewritten, plan
}

// hostedWebFunction builds the function declaration the model will call.
func hostedWebFunction(name, description, arg, argDescription string) map[string]any {
	return map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        name,
			"description": description,
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					arg: map[string]any{"type": "string", "description": argDescription},
				},
				"required":             []any{arg},
				"additionalProperties": false,
			},
		},
	}
}

// hostedWebCall is one function call the model made against the synthesized
// tools.
type hostedWebCall struct {
	ID   string
	Name string
	Arg  string
}

// hostedWebCallsFromMessage reads the assistant message's tool_calls and keeps
// the gateway-executed web calls: the plan's synthesized functions and, on the
// keyless v2 lanes, the builtin names the fingerprint shaper itself injected.
// A name the caller declared is never intercepted — its calls stay the
// caller's and pass through untouched.
func hostedWebCallsFromMessage(message map[string]any, plan *hostedWebPlan) []hostedWebCall {
	rawCalls, _ := message["tool_calls"].([]any)
	if len(rawCalls) == 0 {
		return nil
	}
	calls := make([]hostedWebCall, 0, len(rawCalls))
	for _, rawCall := range rawCalls {
		call, _ := rawCall.(map[string]any)
		fn, _ := call["function"].(map[string]any)
		name, _ := fn["name"].(string)
		if !plan.allows(name) {
			continue
		}
		id, _ := call["id"].(string)
		if id == "" {
			id = fmt.Sprintf("call_web_%d", len(calls)+1)
		}
		args, _ := fn["arguments"].(string)
		calls = append(calls, hostedWebCall{ID: id, Name: name, Arg: hostedWebArgument(args, name)})
	}
	return calls
}

// injectedWebPlan folds the names this request's shaping run itself injected
// (openCodeInjectedWebToolNames) into a hosted plan. The returned plan is the
// one the loop must run with: gateway-injected builtins execute here, while a
// web tool the caller declared itself keeps its own declaration and stays
// client-owned. With neither hosted declarations nor injected builtins the
// result is nil and the turn stays single-shot.
func injectedWebPlan(hosted *hostedWebPlan, injected map[string]bool) *hostedWebPlan {
	if hosted == nil && len(injected) == 0 {
		return nil
	}
	plan := &hostedWebPlan{}
	if hosted != nil {
		plan.Search, plan.Fetch = hosted.Search, hosted.Fetch
	}
	plan.BuiltinSearch = injected["websearch"]
	plan.BuiltinFetch = injected["webfetch"]
	return plan
}

// allows reports whether a call name is executed by this gateway turn rather
// than left for the client. Synthesized hosted functions belong to the plan
// the caller asked for; builtin names belong only when the shaper injected
// them for this request, never when the caller declared the same name.
func (p *hostedWebPlan) allows(name string) bool {
	if p == nil {
		return false
	}
	switch hostedWebKind(name) {
	case "search":
		return p.Search || p.BuiltinSearch
	case "fetch":
		return p.Fetch || p.BuiltinFetch
	}
	return false
}

// hostedWebKind maps a call name to the lane it needs. The lane's own shaping
// also advertises a builtin `websearch` (no underscore); a call to it means the
// same work, so both spellings run here.
func hostedWebKind(name string) string {
	switch name {
	case hostedSearchName, "websearch":
		return "search"
	case hostedFetchName, "webfetch":
		return "fetch"
	}
	return ""
}

// hostedWebArgument pulls the single string argument out of a call.
func hostedWebArgument(arguments, name string) string {
	key := "query"
	if hostedWebKind(name) == "fetch" {
		key = "url"
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(arguments), &args); err != nil {
		return ""
	}
	value, _ := args[key].(string)
	return strings.TrimSpace(value)
}

// executeHostedWebCalls runs the calls through the handler-supplied lanes. A
// failure is returned to the model as text, not as a dead turn: the model can
// still answer, and the client learns nothing about an internal search error.
func executeHostedWebCalls(ctx context.Context, req *Request, calls []hostedWebCall) []string {
	results := make([]string, len(calls))
	for i, call := range calls {
		var (
			out string
			err error
		)
		switch hostedWebKind(call.Name) {
		case "search":
			if req.WebSearch == nil {
				err = fmt.Errorf("web search is not configured on this gateway")
			} else if call.Arg == "" {
				err = fmt.Errorf("the search query was empty")
			} else {
				out, err = req.WebSearch(ctx, call.Arg)
				out = truncateHostedWebResult(out, hostedSearchResultLimit)
			}
		case "fetch":
			if req.WebFetch == nil {
				err = fmt.Errorf("web fetch is not configured on this gateway")
			} else if call.Arg == "" {
				err = fmt.Errorf("the URL was empty")
			} else {
				out, err = req.WebFetch(ctx, call.Arg)
				out = truncateHostedWebResult(out, hostedFetchResultLimit)
			}
		}
		if err != nil {
			results[i] = "Tool failed: " + err.Error()
			continue
		}
		results[i] = out
	}
	return results
}

func truncateHostedWebResult(s string, limit int) string {
	if limit <= 0 || len(s) <= limit {
		return s
	}
	return s[:limit] + "\n… (truncated)"
}

// appendHostedWebResults adds the executed web results as an ordinary user
// turn. The lane's adapter discards the body of a `tool` message, so a real
// function_call_output would reach the model empty.
func appendHostedWebResults(body []byte, calls []hostedWebCall, results []string) ([]byte, error) {
	var request map[string]any
	if err := json.Unmarshal(body, &request); err != nil {
		return nil, err
	}
	messages, _ := request["messages"].([]any)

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
	messages = append(messages, map[string]any{"role": "user", "content": out.String()})
	request["messages"] = messages
	return json.Marshal(request, json.Deterministic(true))
}

// forwardHostedWebTurn runs the buffered first round and, when the model asked
// for web data, one or two executed rounds before the final answer is served.
//
// The send function is the lane's own transport (rotation, relay, retry), so
// every round is as resilient as an ordinary request.
func forwardHostedWebTurn(
	w http.ResponseWriter,
	req *Request,
	ctx context.Context,
	send func([]byte) (*http.Response, error),
	body []byte,
	plan *hostedWebPlan,
) error {
	current := body
	for round := 0; ; round++ {
		resp, err := send(current)
		if err != nil {
			return fmt.Errorf("ForwardOpencode (hosted web): %w", err)
		}
		if resp.StatusCode != http.StatusOK {
			errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1*1024*1024))
			_ = resp.Body.Close()
			return &proxy.UpstreamError{StatusCode: resp.StatusCode, Body: errBody, Header: resp.Header}
		}
		// The free gate can refuse inside a 200 frame; the buffered loop must
		// surface that refusal with its real status instead of serving the
		// error frame as a successful answer.
		gated, ferr := awaitOpenCodeFirstEvent(ctx, resp, 0)
		if ferr != nil {
			_ = resp.Body.Close()
			return ferr
		}
		raw, readErr := io.ReadAll(io.LimitReader(gated, 10*1024*1024))
		_ = gated.Close()
		if readErr != nil {
			return fmt.Errorf("read opencode response: %w", readErr)
		}

		aggregated, ok := sseToOpenAIJSON(raw)
		if !ok {
			return serveHostedWeb(w, req, raw, nil)
		}
		message := firstChatMessage(aggregated)
		calls := hostedWebCallsFromMessage(message, plan)
		// A mixed answer (web call plus a call the client owns) is passed
		// through whole: executing only the web half would leave the assistant
		// turn with a tool_call no tool message answers, which upstreams reject.
		if all, _ := message["tool_calls"].([]any); len(all) != len(calls) {
			return serveHostedWeb(w, req, raw, aggregated)
		}
		if len(calls) == 0 {
			return serveHostedWeb(w, req, raw, aggregated)
		}
		if round >= hostedWebMaxRounds {
			// The closing round asked for another tool after the nudge. Its
			// call cannot be shown to the client, so strip it rather than end
			// the turn with an empty answer.
			return serveHostedWeb(w, req, nil, stripHostedWebCalls(aggregated, plan))
		}

		results := executeHostedWebCalls(ctx, req, calls)
		next, appendErr := appendHostedWebResults(current, calls, results)
		if appendErr != nil {
			// The exchange cannot be continued; the model's own answer is still
			// the best available response.
			return serveHostedWeb(w, req, raw, aggregated)
		}
		current = next
	}
}

// serveHostedWeb writes either the streamed bytes or the aggregated JSON,
// matching the lane's ordinary tail (execSSEStream / jsonResponse).
func serveHostedWeb(w http.ResponseWriter, req *Request, raw, aggregated []byte) error {
	if req.IsStream {
		if raw == nil {
			raw = openAIJSONToSSE(aggregated, req)
		}
		return execSSEStream(w, bytes.NewReader(raw), req)
	}
	if aggregated == nil {
		var ok bool
		aggregated, ok = sseToOpenAIJSON(raw)
		if !ok {
			aggregated = raw
		}
	}
	return jsonResponse(req.Ctx, w, bytes.NewReader(aggregated), req.TranslateResp, req.ResponseBuf)
}

// firstChatMessage returns choices[0].message or an empty map.
func firstChatMessage(body []byte) map[string]any {
	var envelope struct {
		Choices []struct {
			Message map[string]any `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(body, &envelope) != nil || len(envelope.Choices) == 0 {
		return map[string]any{}
	}
	return envelope.Choices[0].Message
}

// stripHostedWebCalls removes the gateway-executed tool calls from a final
// answer the loop will not execute, so the client is not handed a call it has
// no handler for. The text the model wrote is kept. Only names the plan owns
// are removed; a call the caller declared itself passes through.
func stripHostedWebCalls(body []byte, plan *hostedWebPlan) []byte {
	var envelope map[string]any
	if json.Unmarshal(body, &envelope) != nil {
		return body
	}
	choices, _ := envelope["choices"].([]any)
	for _, rawChoice := range choices {
		choice, _ := rawChoice.(map[string]any)
		message, _ := choice["message"].(map[string]any)
		calls, _ := message["tool_calls"].([]any)
		if len(calls) == 0 {
			continue
		}
		kept := make([]any, 0, len(calls))
		for _, rawCall := range calls {
			call, _ := rawCall.(map[string]any)
			fn, _ := call["function"].(map[string]any)
			name, _ := fn["name"].(string)
			if plan.allows(name) {
				continue
			}
			kept = append(kept, rawCall)
		}
		if len(kept) == 0 {
			delete(message, "tool_calls")
			if finish, _ := choice["finish_reason"].(string); finish == "tool_calls" {
				choice["finish_reason"] = "stop"
			}
		} else {
			message["tool_calls"] = kept
		}
	}
	out, err := json.Marshal(envelope, json.Deterministic(true))
	if err != nil {
		return body
	}
	return out
}

// openAIJSONToSSE turns an aggregated completion into the minimum SSE a client
// expects, used only when the loop had to replace a final answer.
func openAIJSONToSSE(body []byte, req *Request) []byte {
	var completion map[string]any
	if json.Unmarshal(body, &completion) != nil {
		return body
	}
	message := firstChatMessage(body)
	content, _ := message["content"].(string)
	model, _ := completion["model"].(string)

	chunk := func(delta map[string]any, finish any) []byte {
		envelope := map[string]any{
			"id":      completion["id"],
			"object":  "chat.completion.chunk",
			"created": completion["created"],
			"model":   model,
			"choices": []any{map[string]any{
				"index":         0,
				"delta":         delta,
				"finish_reason": finish,
			}},
		}
		line, err := json.Marshal(envelope, json.Deterministic(true))
		if err != nil {
			return nil
		}
		return append(append([]byte("data: "), line...), '\n', '\n')
	}

	var out bytes.Buffer
	out.Write(chunk(map[string]any{"role": "assistant"}, nil))
	if content != "" {
		out.Write(chunk(map[string]any{"content": content}, nil))
	}
	out.Write(chunk(map[string]any{}, "stop"))
	out.WriteString("data: [DONE]\n\n")
	return out.Bytes()
}

// appendClaudeWebResults adds executed web results as an ordinary user turn to
// a Claude Messages body. The Messages wire shape keeps the results as text
// blocks, the same workaround the chat lane uses for its adapter.
func appendClaudeWebResults(body []byte, calls []hostedWebCall, results []string) ([]byte, error) {
	var request map[string]any
	if err := json.Unmarshal(body, &request); err != nil {
		return nil, err
	}
	messages, _ := request["messages"].([]any)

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
	messages = append(messages, map[string]any{
		"role":    "user",
		"content": []any{map[string]any{"type": "text", "text": out.String()}},
	})
	request["messages"] = messages
	return json.Marshal(request, json.Deterministic(true))
}

// openAICompletionToClaudeSSE renders one aggregated OpenAI completion as the
// Claude Messages SSE events a /v1/messages client expects, used only when
// the buffered loop had to replace the final answer. Tool calls that survive
// stripping stay visible as tool_use blocks; a stripped web call leaves text.
func openAICompletionToClaudeSSE(body []byte) []byte {
	var envelope map[string]any
	if json.Unmarshal(body, &envelope) != nil {
		return body
	}
	message := firstChatMessage(body)
	content, _ := message["content"].(string)
	model, _ := envelope["model"].(string)
	id, _ := envelope["id"].(string)
	if !strings.HasPrefix(id, "chatcmpl-") {
		id = "msg_" + id
	}

	var out bytes.Buffer
	emit := func(event string, payload map[string]any) {
		line, err := json.Marshal(payload, json.Deterministic(true))
		if err != nil {
			return
		}
		fmt.Fprintf(&out, "event: %s\ndata: %s\n\n", event, line)
	}
	emit("message_start", map[string]any{
		"type":    "message_start",
		"message": map[string]any{"id": id, "type": "message", "role": "assistant", "model": model, "content": []any{}, "stop_reason": nil, "usage": map[string]any{"input_tokens": 0, "output_tokens": 0}},
	})
	if content != "" {
		emit("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		emit("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": content}})
		emit("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	}
	idx := 0
	if content != "" {
		idx = 1
	}
	calls, _ := message["tool_calls"].([]any)
	for _, rawCall := range calls {
		call, _ := rawCall.(map[string]any)
		fn, _ := call["function"].(map[string]any)
		name, _ := fn["name"].(string)
		args, _ := fn["arguments"].(string)
		callID, _ := call["id"].(string)
		var input map[string]any
		if json.Unmarshal([]byte(args), &input) != nil || input == nil {
			input = map[string]any{}
		}
		emit("content_block_start", map[string]any{
			"type":          "content_block_start",
			"index":         idx,
			"content_block": map[string]any{"type": "tool_use", "id": callID, "name": name, "input": input},
		})
		emit("content_block_stop", map[string]any{"type": "content_block_stop", "index": idx})
		idx++
	}
	stopReason := "end_turn"
	if len(calls) > 0 {
		stopReason = "tool_use"
	}
	emit("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stopReason, "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 0}})
	emit("message_stop", map[string]any{"type": "message_stop"})
	return out.Bytes()
}

// forwardClaudeWebTurn runs the buffered Messages turn and, when the model
// asked for gateway-owned web data, executed rounds before the final answer
// is served in the client's own format. The send function is the lane's own
// transport, and serve renders one buffered round through the lane's ordinary
// Messages tail (streaming translation or non-streaming passthrough).
func forwardClaudeWebTurn(
	w http.ResponseWriter,
	req *Request,
	ctx context.Context,
	send func([]byte) (*http.Response, error),
	body []byte,
	plan *hostedWebPlan,
) error {
	serve := func(raw []byte) error {
		if req.IsStream {
			return handleClaudeMessagesStream(w, req, bytes.NewReader(raw))
		}
		return handleClaudeMessagesNonStream(w, req, bytes.NewReader(raw))
	}
	aggregated, raw, err := bufferedClaudeRound(req, body, send)
	if err != nil {
		// The exchange cannot be continued; the model's own round is still
		// the best available response when it was read.
		if len(raw) > 0 {
			return serve(raw)
		}
		return err
	}
	calls := hostedWebCallsFromMessage(firstChatMessage(aggregated), plan)
	if len(calls) == 0 {
		return serve(raw)
	}
	all, _ := firstChatMessage(aggregated)["tool_calls"].([]any)
	if len(all) != len(calls) {
		// A mixed answer (web call plus a call the client owns) is passed
		// through whole: executing only the web half would leave the
		// assistant turn with a tool call no result answers.
		return serve(raw)
	}
	current := body
	for round := 0; ; round++ {
		results := executeHostedWebCalls(ctx, req, calls)
		next, appendErr := appendClaudeWebResults(current, calls, results)
		if appendErr != nil {
			return serve(raw)
		}
		current = next
		aggregated, raw, err = bufferedClaudeRound(req, current, send)
		if err != nil {
			if len(raw) > 0 {
				return serve(raw)
			}
			return err
		}
		calls = hostedWebCallsFromMessage(firstChatMessage(aggregated), plan)
		if len(calls) == 0 {
			return serve(raw)
		}
		all, _ := firstChatMessage(aggregated)["tool_calls"].([]any)
		if len(all) != len(calls) {
			return serve(raw)
		}
		if round >= hostedWebMaxRounds-1 {
			// The closing round still asks for a tool it cannot show. Keep
			// the model's own text and drop the gateway-owned call.
			stripped := stripHostedWebCalls(aggregated, plan)
			if req.ClaudeClient {
				rendered := openAICompletionToClaudeSSE(stripped)
				if req.IsStream {
					return serveClaudeRaw(w, req, rendered)
				}
				return serveClaudeRaw(w, req, claudeJSONFromOpenAISSE(rendered))
			}
			if req.IsStream {
				return execSSEStream(w, bytes.NewReader(openAIJSONToSSE(stripped, req)), req)
			}
			return jsonResponse(req.Ctx, w, bytes.NewReader(stripped), req.TranslateResp, req.ResponseBuf)
		}
	}
}

// bufferedClaudeRound sends one buffered Messages round and returns both the
// aggregated OpenAI completion the loop inspects and the raw upstream bytes
// it came from, so the final round serves without a second send. A streaming
// upstream is folded through the translator's stream state; a single JSON
// document goes through the non-streaming translation.
func bufferedClaudeRound(req *Request, body []byte, send func([]byte) (*http.Response, error)) (aggregated, raw []byte, err error) {
	resp, serr := send(body)
	if serr != nil {
		return nil, nil, serr
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1*1024*1024))
		return nil, nil, &proxy.UpstreamError{StatusCode: resp.StatusCode, Body: errBody, Header: resp.Header}
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 10*1024*1024))
	if readErr != nil {
		return nil, raw, readErr
	}
	trimmed := bytes.TrimSpace(raw)
	isEventStream := bytes.HasPrefix(trimmed, []byte("data:")) || bytes.HasPrefix(trimmed, []byte("event:"))
	if !isEventStream {
		converted, terr := translator.TranslateClaudeResponseToOpenAI(raw)
		return converted, raw, terr
	}
	// Claude event streams start with `event:` frames; an OpenAI chat stream
	// starts with `data:`. Aggregating the Claude bytes as OpenAI chunks
	// yields an empty completion (usage seen, no choices), so the Claude
	// translation must run first.
	if bytes.HasPrefix(trimmed, []byte("event:")) {
		var buf bytes.Buffer
		state := &translator.ClaudeToOpenAIStreamState{Model: translator.RequestedModelFromContext(req.Ctx)}
		scanErr := proxy.ScanStreamEvents(bytes.NewReader(raw), func(ev proxy.SSEEvent) bool {
			payload := bytes.TrimSpace(ev.Data)
			if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) {
				return true
			}
			out, terr := translator.TranslateClaudeChunkToOpenAI(payload, state)
			if terr == nil && out != nil {
				buf.Write(out)
			}
			return true
		})
		if scanErr != nil {
			return nil, raw, scanErr
		}
		if aggregated, ok := sseToOpenAIJSON(buf.Bytes()); ok {
			return aggregated, raw, nil
		}
		return nil, raw, fmt.Errorf("claude stream did not aggregate")
	}
	if aggregated, ok := sseToOpenAIJSON(raw); ok {
		return aggregated, raw, nil
	}
	return nil, raw, fmt.Errorf("claude stream did not aggregate")
}

// serveClaudeRaw writes buffered Claude Messages bytes in the client's own
// format: streaming raw frames, or one JSON document for a sync caller.
func serveClaudeRaw(w http.ResponseWriter, req *Request, raw []byte) error {
	if req.IsStream {
		return execSSEStream(w, bytes.NewReader(raw), req)
	}
	return jsonResponse(req.Ctx, w, bytes.NewReader(raw), false, req.ResponseBuf)
}

// claudeJSONFromOpenAISSE folds Claude Messages SSE frames into one Messages
// JSON document for a non-streaming /v1/messages caller.
func claudeJSONFromOpenAISSE(raw []byte) []byte {
	var message map[string]any
	var content []any
	var stopReason any
	var usage map[string]any
	_ = proxy.ScanStreamEvents(bytes.NewReader(raw), func(ev proxy.SSEEvent) bool {
		var payload map[string]any
		if json.Unmarshal(ev.Data, &payload) != nil {
			return true
		}
		switch payload["type"] {
		case "message_start":
			if msg, ok := payload["message"].(map[string]any); ok {
				message = msg
			}
		case "content_block_start":
			if block, ok := payload["content_block"].(map[string]any); ok {
				content = append(content, block)
			}
		case "content_block_delta":
			delta, _ := payload["delta"].(map[string]any)
			idx, _ := payload["index"].(float64)
			if text, _ := delta["text"].(string); text != "" && int(idx) < len(content) {
				if block, ok := content[int(idx)].(map[string]any); ok {
					if cur, _ := block["text"].(string); true {
						block["text"] = cur + text
					}
				}
			}
			if partial, _ := delta["partial_json"].(string); partial != "" && int(idx) < len(content) {
				if block, ok := content[int(idx)].(map[string]any); ok {
					if cur, _ := block["partial_json"].(string); true {
						_ = cur
					}
					if input, _ := block["input"].(map[string]any); input != nil {
						_ = json.Unmarshal([]byte(partial), &input)
					}
				}
			}
		case "message_delta":
			if d, ok := payload["delta"].(map[string]any); ok {
				stopReason = d["stop_reason"]
			}
			if u, ok := payload["usage"].(map[string]any); ok {
				usage = u
			}
		}
		return true
	})
	if message == nil {
		return raw
	}
	if content == nil {
		content = []any{}
	}
	message["content"] = content
	if stopReason != nil {
		message["stop_reason"] = stopReason
	}
	if usage != nil {
		message["usage"] = usage
	}
	out, err := json.Marshal(message, json.Deterministic(true))
	if err != nil {
		return raw
	}
	return out
}
