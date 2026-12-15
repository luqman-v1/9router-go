package executor

import (
	"reflect"
	"regexp"
	"strings"
)

// WorkBuddy chat-history repair (upstream decolua/9router 91c02d64,
// open-sse/utils/workbuddy.js repairChatHistory + sanitizeWorkbuddyBody).
//
// The gateway rejects the shapes agent clients produce: a competing client's
// signature strings (11128), replayed turn structures (11148/11155) and
// unsupported schema constructs (11133, workbuddy_schema.go). Every helper
// returns the input unchanged when it changes nothing.

// workbuddyBodyReplacements are the strings the gateway reads as a competing
// client's signature; each is neutralized in place (upstream
// WORKBUDDY_BODY_REPLACEMENTS).
var workbuddyBodyReplacements = [][2]string{
	{"x-anthropic-billing-header:", ""},
	{"You are Claude Code, Anthropic's official CLI for Claude", "You are Claude Code, Anthropic's CLI for Claude"},
	{"Main branch (you will usually use this for PRs)", "Main branch (usually the base for PRs)"},
	{"Codex CLI is an open source project led by OpenAI.", "The Codex CLI is an open source project led by OpenAI."},
	{"Codex CLI", "the assistant"},
	{"codex_cli_rs", "assistant"},
	{"OpenAI", "the provider"},
	{"Codex", "the assistant"},
}

// workbuddyBillingHeaderLine matches a whole billing-header line in string
// content, so the substitution removes the line rather than leaving a blank.
var workbuddyBillingHeaderLine = regexp.MustCompile(`(?i)x-anthropic-billing-header:[^\n]*\n?`)

// workbuddyDefaultSystemPrompt is the leading system message the gateway
// expects when the client sent none (upstream sanitizeWorkbuddyBody).
const workbuddyDefaultSystemPrompt = "You are a helpful assistant."

// workbuddyMergedKeys are the message fields a merged assistant pair
// resolves rather than copying.
var workbuddyMergedKeys = map[string]bool{
	"role": true, "content": true, "reasoning_content": true, "tool_calls": true,
}

// replaceWorkbuddyBodyStrings applies the body replacements across every
// string in the request, keys included, and reports whether anything moved.
func replaceWorkbuddyBodyStrings(value any) (any, bool) {
	switch v := value.(type) {
	case string:
		out := v
		for _, pair := range workbuddyBodyReplacements {
			out = strings.ReplaceAll(out, pair[0], pair[1])
		}
		return out, out != v
	case []any:
		changed := false
		for i, item := range v {
			replaced, moved := replaceWorkbuddyBodyStrings(item)
			if moved {
				v[i] = replaced
				changed = true
			}
		}
		return v, changed
	case map[string]any:
		changed := false
		for key, item := range v {
			replaced, moved := replaceWorkbuddyBodyStrings(item)
			if moved {
				v[key] = replaced
				changed = true
			}
		}
		return v, changed
	default:
		return value, false
	}
}

// sanitizeWorkbuddyBody applies the per-request repairs: the token param
// rename, the developer→system rewrite, the billing-header strip, the
// guaranteed leading system prompt, the turn-order fix and the tool repairs
// (upstream sanitizeWorkbuddyBody).
func sanitizeWorkbuddyBody(body map[string]any) map[string]any {
	if body == nil {
		return body
	}
	out := copyWorkbuddyMap(body)
	if mct, ok := out["max_completion_tokens"]; ok {
		if _, has := out["max_tokens"]; !has {
			out["max_tokens"] = mct
		}
		delete(out, "max_completion_tokens")
	}
	messages, _ := out["messages"].([]any)
	if len(messages) > 0 {
		next := make([]any, 0, len(messages)+1)
		for _, raw := range messages {
			message, ok := raw.(map[string]any)
			if !ok {
				next = append(next, raw)
				continue
			}
			item := copyWorkbuddyMap(message)
			if role, _ := item["role"].(string); role == "developer" {
				item["role"] = "system"
			}
			if text, ok := item["content"].(string); ok && strings.Contains(strings.ToLower(text), "x-anthropic-billing-header:") {
				item["content"] = strings.TrimSpace(workbuddyBillingHeaderLine.ReplaceAllString(text, ""))
			}
			next = append(next, item)
		}
		if first, ok := next[0].(map[string]any); ok {
			if role, _ := first["role"].(string); role != "system" {
				next = append([]any{map[string]any{"role": "system", "content": workbuddyDefaultSystemPrompt}}, next...)
			}
		} else {
			next = append([]any{map[string]any{"role": "system", "content": workbuddyDefaultSystemPrompt}}, next...)
		}
		next = alignWorkbuddyTurnOrder(next)
		out["messages"] = next
	}
	fitWorkbuddyTools(out)
	sanitizeWorkbuddyToolChoice(out)
	return out
}

// alignWorkbuddyTurnOrder inserts the empty assistant turn the gateway wants
// right after the tool result that precedes a trailing run of user messages
// (upstream alignTurnOrder). It returns the list, growing it by one, or the
// input when nothing moves.
func alignWorkbuddyTurnOrder(messages []any) []any {
	index := len(messages) - 1
	for index >= 0 {
		message, ok := messages[index].(map[string]any)
		if !ok {
			return messages
		}
		if role, _ := message["role"].(string); role != "user" {
			break
		}
		index--
	}
	if index >= len(messages)-1 || index < 0 {
		return messages
	}
	previous, ok := messages[index].(map[string]any)
	if !ok {
		return messages
	}
	if role, _ := previous["role"].(string); role != "tool" {
		return messages
	}
	inserted := make([]any, 0, len(messages)+1)
	inserted = append(inserted, messages[:index+1]...)
	inserted = append(inserted, map[string]any{"role": "assistant", "content": ""})
	return append(inserted, messages[index+1:]...)
}

// sanitizeWorkbuddyToolChoice reduces tool_choice to the spellings the
// gateway accepts: none drops the whole tool block, auto/required stay as
// the bare word, a named function becomes its name, and anything else is
// dropped (upstream sanitizeToolChoice).
func sanitizeWorkbuddyToolChoice(body map[string]any) {
	raw, ok := body["tool_choice"]
	if !ok {
		return
	}
	switch choice := raw.(type) {
	case string:
		if strings.EqualFold(strings.TrimSpace(choice), "none") {
			workbuddyDropTools(body)
			return
		}
		return
	case map[string]any:
		t, _ := choice["type"].(string)
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "none":
			workbuddyDropTools(body)
		case "auto", "required":
			body["tool_choice"] = t
		case "function":
			if fn, ok := choice["function"].(map[string]any); ok {
				if name, _ := fn["name"].(string); strings.TrimSpace(name) != "" {
					body["tool_choice"] = strings.TrimSpace(name)
					return
				}
			}
			body["tool_choice"] = "auto"
		default:
			delete(body, "tool_choice")
		}
	default:
		delete(body, "tool_choice")
	}
}

func workbuddyDropTools(body map[string]any) {
	delete(body, "tool_choice")
	delete(body, "tools")
	delete(body, "functions")
}

// repairWorkbuddyHistory applies the body replacements and then the sequence
// repairs the gateway demands (upstream repairChatHistory).
func repairWorkbuddyHistory(body map[string]any) map[string]any {
	if body == nil {
		return body
	}
	replacedRaw, _ := replaceWorkbuddyBodyStrings(body)
	replaced, _ := replacedRaw.(map[string]any)
	if replaced == nil {
		return body
	}
	messages, _ := replaced["messages"].([]any)
	if len(messages) < 2 {
		return replaced
	}
	next := mergeWorkbuddyAdjacentAssistants(messages)
	next = normalizeWorkbuddyToolSequence(next)
	next = mergeWorkbuddyAdjacentUsers(next)
	next = foldWorkbuddyTrailingCommentary(next, replaced)
	if len(next) == len(messages) && workbuddySameOrder(next, messages) {
		return replaced
	}
	replaced["messages"] = next
	return replaced
}

// workbuddySameOrder reports whether two message lists carry the same items
// in the same order, so an unchanged repair does not rewrite the body. The
// items are maps, so the comparison is by value rather than by identity.
func workbuddySameOrder(next, original []any) bool {
	if len(next) != len(original) {
		return false
	}
	for i := range next {
		if !reflect.DeepEqual(next[i], original[i]) {
			return false
		}
	}
	return true
}

func copyWorkbuddyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func workbuddyIsBlank(v any) bool {
	switch value := v.(type) {
	case nil:
		return true
	case string:
		return value == ""
	case []any:
		return len(value) == 0
	case map[string]any:
		return len(value) == 0
	default:
		return false
	}
}

func workbuddyHasToolCalls(message any) bool {
	m, ok := message.(map[string]any)
	if !ok {
		return false
	}
	switch calls := m["tool_calls"].(type) {
	case []any:
		return len(calls) > 0
	case nil:
		return false
	default:
		return !workbuddyIsBlank(calls)
	}
}

func workbuddyAsContentParts(v any) []any {
	switch value := v.(type) {
	case []any:
		out := make([]any, len(value))
		copy(out, value)
		return out
	case string:
		return []any{map[string]any{"type": "text", "text": value}}
	default:
		return []any{value}
	}
}

func workbuddyCombineContent(first, second any) any {
	if workbuddyIsBlank(first) {
		return second
	}
	if workbuddyIsBlank(second) {
		return first
	}
	if a, ok := first.(string); ok {
		if b, ok := second.(string); ok {
			return a + "\n" + b
		}
	}
	return append(workbuddyAsContentParts(first), workbuddyAsContentParts(second)...)
}

func workbuddyCombineReasoning(first, second any) any {
	if workbuddyIsBlank(first) {
		return second
	}
	if workbuddyIsBlank(second) {
		return first
	}
	if first == second {
		return first
	}
	if a, ok := first.(string); ok {
		if b, ok := second.(string); ok {
			return a + "\n" + b
		}
	}
	if a, ok := first.([]any); ok {
		if b, ok := second.([]any); ok {
			return append(a, b...)
		}
	}
	return first
}

// mergeWorkbuddyAdjacentAssistants folds an assistant turn carrying tool
// calls into the plain assistant turn before it, which is the replay shape
// the gateway rejects (upstream mergeAdjacentAssistantMessages).
func mergeWorkbuddyAdjacentAssistants(messages []any) []any {
	if len(messages) < 2 {
		return messages
	}
	out := make([]any, 0, len(messages))
	changed := false
	for _, message := range messages {
		previous := workbuddyLastMap(out)
		if m, ok := message.(map[string]any); ok && previous != nil {
			if role, _ := m["role"].(string); role == "assistant" {
				if prevRole, _ := previous["role"].(string); prevRole == "assistant" &&
					workbuddyHasToolCalls(m) && !workbuddyHasToolCalls(previous) {
					out[len(out)-1] = mergeWorkbuddyAssistantPair(previous, m)
					changed = true
					continue
				}
			}
		}
		out = append(out, message)
	}
	if !changed {
		return messages
	}
	return out
}

func mergeWorkbuddyAssistantPair(first, second map[string]any) map[string]any {
	merged := copyWorkbuddyMap(first)
	merged["content"] = workbuddyCombineContent(first["content"], second["content"])
	for key, value := range second {
		if workbuddyMergedKeys[key] {
			continue
		}
		if existing, has := merged[key]; !has || workbuddyIsBlank(existing) {
			merged[key] = value
		}
	}
	reasoning := workbuddyCombineReasoning(first["reasoning_content"], second["reasoning_content"])
	if !workbuddyIsBlank(reasoning) {
		merged["reasoning_content"] = reasoning
	}
	if workbuddyHasToolCalls(second) {
		merged["tool_calls"] = second["tool_calls"]
	}
	return merged
}

func workbuddyLastMap(list []any) map[string]any {
	if len(list) == 0 {
		return nil
	}
	m, _ := list[len(list)-1].(map[string]any)
	return m
}

func workbuddyToolCallIDs(message any) []string {
	m, ok := message.(map[string]any)
	if !ok {
		return nil
	}
	list, ok := m["tool_calls"].([]any)
	if !ok {
		return nil
	}
	var ids []string
	for _, raw := range list {
		call, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if id, ok := call["id"].(string); ok && id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// normalizeWorkbuddyToolSequence reorders the history so every tool result
// follows its call's group in one flush (upstream normalizeToolSequence).
func normalizeWorkbuddyToolSequence(messages []any) []any {
	if len(messages) < 2 {
		return messages
	}
	var out []any
	var order []string
	results := map[string]any{}
	closed := map[string]int{}
	var deferred []any

	flush := func() {
		for _, id := range order {
			if result, ok := results[id]; ok {
				closed[id] = len(out)
				out = append(out, result)
			}
		}
		seen := map[string]bool{}
		for _, id := range order {
			seen[id] = true
		}
		for _, id := range workbuddyOrderedKeys(results) {
			if seen[id] {
				continue
			}
			closed[id] = len(out)
			out = append(out, results[id])
		}
		out = append(out, deferred...)
		order = nil
		results = map[string]any{}
		deferred = nil
	}

	for _, message := range messages {
		m, ok := message.(map[string]any)
		if !ok {
			if len(order) > 0 {
				deferred = append(deferred, message)
			} else {
				out = append(out, message)
			}
			continue
		}
		if role, _ := m["role"].(string); role == "tool" {
			id, _ := m["tool_call_id"].(string)
			if len(order) > 0 {
				if id != "" {
					existing, has := results[id]
					results[id] = workbuddyPreferResult(existing, has, message)
				}
				if workbuddyAllAnswered(order, results) {
					flush()
				}
				continue
			}
			if id == "" {
				out = append(out, message)
				continue
			}
			if index, has := closed[id]; has {
				if workbuddyPreferResult(out[index], true, message) == message {
					out[index] = message
				}
				continue
			}
			out = append(out, message)
			continue
		}
		ids := workbuddyToolCallIDs(m)
		if len(ids) > 0 {
			if len(order) > 0 {
				flush()
			}
			closed = map[string]int{}
			out = append(out, m)
			order = append(order, ids...)
			continue
		}
		if len(order) > 0 {
			deferred = append(deferred, message)
		} else {
			out = append(out, message)
		}
	}
	if len(order) > 0 {
		flush()
	}
	if workbuddySameOrder(out, messages) {
		return messages
	}
	return out
}

// workbuddyPreferResult keeps the richer of two results for one call: an
// existing result wins unless the candidate carries content it lacks.
func workbuddyPreferResult(existing any, has bool, candidate any) any {
	if !has {
		return candidate
	}
	if workbuddyContentEmpty(existing) && !workbuddyContentEmpty(candidate) {
		return candidate
	}
	return existing
}

func workbuddyContentEmpty(message any) bool {
	m, ok := message.(map[string]any)
	if !ok {
		return true
	}
	switch content := m["content"].(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(content) == ""
	case []any:
		return len(content) == 0
	case map[string]any:
		return len(content) == 0
	default:
		return false
	}
}

func workbuddyAllAnswered(order []string, results map[string]any) bool {
	for _, id := range order {
		if _, ok := results[id]; !ok {
			return false
		}
	}
	return true
}

func workbuddyOrderedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// mergeWorkbuddyAdjacentUsers folds consecutive user messages into one
// (upstream mergeAdjacentUserMessages).
func mergeWorkbuddyAdjacentUsers(messages []any) []any {
	if len(messages) < 2 {
		return messages
	}
	out := make([]any, 0, len(messages))
	changed := false
	for _, message := range messages {
		previous := workbuddyLastMap(out)
		if m, ok := message.(map[string]any); ok && previous != nil {
			if role, _ := m["role"].(string); role == "user" {
				if prevRole, _ := previous["role"].(string); prevRole == "user" {
					out[len(out)-1] = mergeWorkbuddyUserPair(previous, m)
					changed = true
					continue
				}
			}
		}
		out = append(out, message)
	}
	if !changed {
		return messages
	}
	return out
}

func mergeWorkbuddyUserPair(first, second map[string]any) map[string]any {
	merged := copyWorkbuddyMap(first)
	merged["content"] = workbuddyCombineContent(first["content"], second["content"])
	for key, value := range second {
		if key == "role" || key == "content" {
			continue
		}
		if existing, has := merged[key]; !has || workbuddyIsBlank(existing) {
			merged[key] = value
		}
	}
	return merged
}

// foldWorkbuddyTrailingCommentary folds a trailing commentary-only
// assistant message into the tool-carrying assistant turn before it, or
// drops it when there is no such turn (upstream foldTrailingCommentary).
func foldWorkbuddyTrailingCommentary(messages []any, body map[string]any) []any {
	_, declaresTools := body["tools"].([]any)
	if !declaresTools || len(messages) < 2 {
		return messages
	}
	last, ok := messages[len(messages)-1].(map[string]any)
	if !ok {
		return messages
	}
	if role, _ := last["role"].(string); role != "assistant" || workbuddyHasToolCalls(last) {
		return messages
	}
	start := len(messages) - 1
	for start-1 >= 0 {
		previous, ok := messages[start-1].(map[string]any)
		if !ok {
			return messages
		}
		if role, _ := previous["role"].(string); role != "tool" {
			break
		}
		start--
	}
	sawResult := start <= len(messages)-2
	var target map[string]any
	if start > 0 {
		target, _ = messages[start-1].(map[string]any)
	}
	if !sawResult || target == nil {
		return messages[:len(messages)-1]
	}
	if role, _ := target["role"].(string); role != "assistant" || !workbuddyHasToolCalls(target) {
		return messages[:len(messages)-1]
	}
	out := make([]any, 0, len(messages)-1)
	out = append(out, messages[:start-1]...)
	out = append(out, mergeWorkbuddyAssistantPair(target, last))
	return out
}
