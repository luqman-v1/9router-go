package executor

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"strings"

	"9router/proxy/internal/proxy"
)

// ChatGPT (plan) — "Sign in with ChatGPT" (SIWC) plan-usage lane on the
// public Responses API (upstream decolua/9router 91c02d64,
// open-sse/executors/chatgpt.js). Separate from the Codex backend the codex
// executor serves: the plan quota is spent on api.openai.com/v1/responses,
// so this lane keeps its own request shaping.
//
// Two behaviours the generic Responses lane (ForwardCompatibleResponses)
// does not carry:
//   - the plan scope gate: a token issued without chatgpt.tokens.use.direct
//     is refused with 403 instead of burning a request on it;
//   - the preview request shape: the plan endpoint rejects the sampling/
//     token-limit params and only accepts hosted (web_search) plus client
//     (function/custom) tools, so client tools move into an additional_tools
//     input item and every system role is rewritten to developer.

// chatgptPlanScope is the scope a ChatGPT plan token must carry.
const chatgptPlanScope = "chatgpt.tokens.use.direct"

// chatgptPlanScopeMessage mirrors upstream's refusal text.
const chatgptPlanScopeMessage = "ChatGPT plan usage has not been authorized. Sign in again and allow plan usage."

// chatgptToolShapeMessage mirrors upstream's 400 text.
const chatgptToolShapeMessage = "This request contains unsupported ChatGPT input or tools. Check the ChatGPT preview limitations."

// chatgptOmitFields are the params the ChatGPT plan endpoint rejects.
// Everything else passes through (upstream OMIT_FIELDS).
var chatgptOmitFields = []string{
	"background", "conversation", "max_output_tokens", "max_tokens", "max_completion_tokens",
	"max_tool_calls", "metadata", "moderation", "multi_agent", "prompt",
	"prompt_cache_retention", "safety_identifier", "temperature", "top_logprobs",
	"top_p", "truncation", "user", "previous_response_id",
}

// chatgptHostedToolTypes run server-side; client tools move to additional_tools.
var chatgptHostedToolTypes = map[string]bool{"web_search": true, "web_search_preview": true}

// chatgptClientToolTypes are the tool types the client executes.
var chatgptClientToolTypes = map[string]bool{"function": true, "custom": true}

// chatgptToolMaxDepth bounds the namespace recursion (upstream checkTools).
const chatgptToolMaxDepth = 5

func ForwardChatGptPlan(w http.ResponseWriter, req *Request) error {
	if !chatgptPlanScopeGranted(req.ConnData) {
		return &proxy.UpstreamError{StatusCode: http.StatusForbidden, Body: jsonError(chatgptPlanScopeMessage)}
	}
	body, _, err := buildResponsesBody(req.Body)
	if err != nil {
		return fmt.Errorf("transform body: %w", err)
	}
	body, err = prepareChatGptBody(body)
	if err != nil {
		return &proxy.UpstreamError{StatusCode: http.StatusBadRequest, Body: jsonError(chatgptToolShapeMessage)}
	}

	ctx := req.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	// Always dial the event stream: the Responses lane is consumed frame by
	// frame and buildResponsesBody pins stream:true in the body anyway.
	resp, err := proxy.ForwardOpenAI(ctx, req.Client, req.Config, req.APIKey, body, true)
	if err != nil {
		return fmt.Errorf("ForwardChatGptPlan: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if err := upstreamStatusError(resp); err != nil {
		return err
	}
	return handleCodexStream(w, req, resp.Body)
}

// chatgptPlanScopeGranted reports whether the connection's token carries the
// plan scope. The login stored the granted scopes; a refresh keeps them in
// step. A row without scopes fails closed: the scope is what makes the plan
// quota spendable, and an unverified token must not spend it.
func chatgptPlanScopeGranted(connData map[string]any) bool {
	if connData == nil {
		return false
	}
	if granted, ok := connData["planScopeGranted"].(bool); ok {
		return granted
	}
	switch scopes := connData["scopes"].(type) {
	case []any:
		for _, s := range scopes {
			if str, ok := s.(string); ok && str == chatgptPlanScope {
				return true
			}
		}
	case []string:
		for _, s := range scopes {
			if s == chatgptPlanScope {
				return true
			}
		}
	}
	return false
}

// prepareChatGptBody shapes a Responses-API body for the ChatGPT plan
// endpoint: reject the unsupported params, rewrite system roles to
// developer, and move client-executed tools into an additional_tools input
// item so hosted tools stay declarative (upstream prepareChatGptRequest).
func prepareChatGptBody(body []byte) ([]byte, error) {
	var envelope map[string]any
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, fmt.Errorf("parse responses body: %w", err)
	}
	for k := range envelope {
		if strings.HasPrefix(k, "_") {
			delete(envelope, k)
		}
	}
	for _, k := range chatgptOmitFields {
		delete(envelope, k)
	}

	// input normalization: a bare string becomes one user item; every item
	// gets its system role rewritten to developer, and a nested tools block
	// is validated like a top-level one.
	envelope["store"] = false
	envelope["stream"] = true

	switch in := envelope["input"].(type) {
	case string:
		envelope["input"] = []any{map[string]any{"role": "user", "content": in}}
	case []any:
		items := make([]any, 0, len(in)+1)
		for _, raw := range in {
			item, ok := raw.(map[string]any)
			if !ok {
				items = append(items, raw)
				continue
			}
			if t, _ := item["type"].(string); t == "additional_tools" {
				if err := chatgptCheckTools(item["tools"], 0); err != nil {
					return nil, err
				}
			}
			if role, _ := item["role"].(string); role == "system" {
				item["role"] = "developer"
			}
			items = append(items, item)
		}
		if tools, ok := envelope["tools"]; ok {
			if err := chatgptCheckTools(tools, 0); err != nil {
				return nil, err
			}
			list, _ := tools.([]any)
			var hosted, client []any
			for _, raw := range list {
				tool, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				if t, _ := tool["type"].(string); chatgptClientToolTypes[t] {
					client = append(client, tool)
				} else {
					hosted = append(hosted, tool)
				}
			}
			if len(client) > 0 {
				items = append([]any{map[string]any{
					"type": "additional_tools", "role": "developer", "tools": client,
				}}, items...)
			}
			if len(hosted) > 0 {
				envelope["tools"] = hosted
			} else {
				delete(envelope, "tools")
			}
		}
		envelope["input"] = items
	default:
		envelope["input"] = []any{}
	}

	return marshalStable(envelope)
}

// chatgptCheckTools validates a tool list against the shapes the plan
// endpoint accepts: hosted (server-executed) and client (function/custom)
// types, plus namespaces of either. Anything else is a 400 (upstream
// checkTools).
func chatgptCheckTools(tools any, depth int) error {
	if depth > chatgptToolMaxDepth {
		return fmt.Errorf("chatgpt tools nested too deep")
	}
	list, ok := tools.([]any)
	if !ok {
		return fmt.Errorf("chatgpt tools must be an array")
	}
	for _, raw := range list {
		tool, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("chatgpt tool entry is not an object")
		}
		t, _ := tool["type"].(string)
		if t == "namespace" {
			if err := chatgptCheckTools(tool["tools"], depth+1); err != nil {
				return err
			}
			continue
		}
		if !chatgptHostedToolTypes[t] && !chatgptClientToolTypes[t] {
			return fmt.Errorf("chatgpt does not support tool type: %s", t)
		}
	}
	return nil
}
