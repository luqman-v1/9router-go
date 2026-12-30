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
)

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

var hostedSearchTypes = map[string]bool{
	"web_search": true, "web_search_preview": true,
	"web_search_2025_08_26": true, "web_search_preview_2025_03_11": true,
}

var hostedFetchTypes = map[string]bool{
	"web_fetch": true, "web_fetch_preview": true,
}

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

type hostedWebCall struct {
	ID   string
	Name string
	Arg  string
}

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

func hostedWebKind(name string) string {
	switch name {
	case hostedSearchName, "websearch":
		return "search"
	case hostedFetchName, "webfetch":
		return "fetch"
	}
	return ""
}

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
