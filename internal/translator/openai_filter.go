package translator

import (
	json "encoding/json/v2"
	"errors"
)

// ErrNoMessages reports that the request carries no messages. Both OpenAI
// and Anthropic answer an empty messages array with a 400, so the caller
// fails the request locally instead of spending the call.
var ErrNoMessages = errors.New("the request carries no messages")

// ErrInvalidToolChoice reports that a Responses request's `tool_choice:
// {"type":"allowed_tools", ...}` admitted no declared tool. The request is
// answered with a 4xx locally instead of forwarding a body the provider would
// reject, matching the fail-closed contract.
var ErrInvalidToolChoice = errors.New("allowed_tools matched no declared tool")

// OpenAI content/message block types missing from the package's existing
// sets (claude_blocks.go, responses_request.go), mirroring
// open-sse/translator/schema/blocks.js.
const (
	openaiBlockImage      = "image"
	openaiBlockInputAudio = "input_audio"
	openaiBlockAudioURL   = "audio_url"
	openaiBlockFile       = "file"

	claudeBlockRedactedThinking = "redacted_thinking"
	claudeBlockToolUse          = "tool_use"
)

// validOpenAIContentTypes mirrors VALID_OPENAI_CONTENT_TYPES.
var validOpenAIContentTypes = map[string]bool{
	openaiBlockText:       true,
	openaiBlockImageURL:   true,
	openaiBlockImage:      true,
	openaiBlockInputAudio: true,
	openaiBlockAudioURL:   true,
	openaiBlockFile:       true,
}

// FilterOptions carries the per-provider quirks the filter honours. The one
// upstream registers is preserveCacheControl: a provider registered with it
// keeps the cache_control markers on its content blocks (the alicode family
// on DashScope), so the filter must not strip them.
type FilterOptions struct {
	PreserveCacheControl bool
	// StrictReasoningRemoving removes reasoning fields (reasoning_content,
	// reasoning, reasoning_details) echoed on assistant history. Upstream
	// paramSupport strips these for groq/mistral/cerebras: strict validators
	// reject unknown assistant-message fields, which knocks those providers
	// out of every multi-turn combo where a client replays prior reasoning.
	StrictReasoningRemoving bool
	// FlattenContent flattens message content arrays into a single concatenated
	// text string. Upstream open-sse/translator/concerns/paramSupport.js
	// STRIP_RULES enables this for cloudflare-ai: Cloudflare AI Workers reject
	// array content with 400 AiError: Bad input: oneOf at '/' not met ...
	// Type mismatch of '/messages/0/content', 'array' not in 'string' (code 5006).
	FlattenContent bool
}

// FilterToOpenAIFormat normalises a body to clean OpenAI shape — port of
// filterToOpenAIFormat in open-sse/translator/formats/openai.js:10-133.
func FilterToOpenAIFormat(body map[string]any, opts FilterOptions) map[string]any {
	filterToOpenAIFormat(body, opts)
	return body
}

// filterToOpenAIFormat normalises the body and reports whether it changed
// anything. The JSON entry point needs the flag: a body the filter does not
// touch is returned byte for byte, so a plain request pays no
// re-serialisation on the way out.
func filterToOpenAIFormat(body map[string]any, opts FilterOptions) bool {
	changed := false
	if msgs, ok := body["messages"].([]any); ok {
		if filtered, messagesChanged := filterMessages(msgs, opts); messagesChanged {
			body["messages"] = filtered
			changed = true
		}
	}
	if normalizeTools(body, opts) {
		changed = true
	}
	if normalizeToolChoice(body) {
		changed = true
	}
	if opts.PreserveCacheControl && capOpenAICacheControlMarkers(body) {
		changed = true
	}
	return changed
}

// capOpenAICacheControlMarkers enforces Anthropic's four-breakpoint limit on a
// direct OpenAI-format request body when PreserveCacheControl is set, dropping
// the leading markers so at most four survive. It returns true when a marker
// was removed. Markers are gathered across the top-level system field, tools
// and messages in document order, mirroring capOpenAICacheControlBlocks.
func capOpenAICacheControlMarkers(body map[string]any) bool {
	markers := make([]map[string]any, 0, 8)
	if sys, ok := body["system"].([]any); ok {
		for _, b := range sys {
			if m, ok := b.(map[string]any); ok && m["cache_control"] != nil {
				markers = append(markers, m)
			}
		}
	} else if m, ok := body["system"].(map[string]any); ok && m["cache_control"] != nil {
		markers = append(markers, m)
	}
	if tools, ok := body["tools"].([]any); ok {
		for _, t := range tools {
			tool, ok := t.(map[string]any)
			if !ok {
				continue
			}
			if tool["cache_control"] != nil {
				markers = append(markers, tool)
			}
			if fn, ok := tool["function"].(map[string]any); ok && fn["cache_control"] != nil {
				markers = append(markers, fn)
			}
		}
	}
	if msgs, ok := body["messages"].([]any); ok {
		for _, m := range msgs {
			msg, ok := m.(map[string]any)
			if !ok {
				continue
			}
			switch c := msg["content"].(type) {
			case []any:
				for _, b := range c {
					if bm, ok := b.(map[string]any); ok && bm["cache_control"] != nil {
						markers = append(markers, bm)
					}
				}
			case map[string]any:
				if c["cache_control"] != nil {
					markers = append(markers, c)
				}
			}
			if msg["cache_control"] != nil {
				markers = append(markers, msg)
			}
		}
	}
	if len(markers) <= cacheControlMarkerBudget {
		return false
	}
	drop := len(markers) - cacheControlMarkerBudget
	for i := range drop {
		delete(markers[i], "cache_control")
	}
	return true
}

// FilterToOpenAIFormatJSON is FilterToOpenAIFormat over raw bytes;
// decode errors return the input unchanged. A body the filter does not change
// is returned unchanged as well, so the bytes the client sent are the bytes
// the upstream sees.
//
// A body whose message list ends up empty is reported as ErrNoMessages: the
// upstream would answer that with a 400, so the caller answers it here.
func FilterToOpenAIFormatJSON(body []byte, opts FilterOptions) ([]byte, error) {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil || m == nil {
		return body, nil
	}
	out, err := FilterToOpenAIFormatJSONMap(m, opts)
	if out == nil {
		// Unchanged (or a marshal failure): the client's bytes ride on
		// untouched, which is the byte-identity contract this entry point
		// has always had.
		return body, err
	}
	return out, nil
}

// FilterToOpenAIFormatJSONMap is FilterToOpenAIFormatJSON over an
// already-decoded body: the caller hands it a map it owns (the request
// path's single decode, see the chat package's body_decode.go) and saves the
// filter's own decode. The filter mutates the map it is given, exactly as it
// mutates the fresh decode in the JSON entry point, so the caller must not
// read the map afterwards. A nil result with a nil error reports an
// unchanged body — the caller keeps the bytes it offered.
func FilterToOpenAIFormatJSONMap(m map[string]any, opts FilterOptions) ([]byte, error) {
	changed := filterToOpenAIFormat(m, opts)
	if msgs, ok := m["messages"].([]any); ok && len(msgs) == 0 {
		return nil, ErrNoMessages
	}
	if !changed {
		return nil, nil
	}
	out, err := json.Marshal(m, json.Deterministic(true))
	if err != nil {
		return nil, nil
	}
	return out, nil
}

// stripBlock drops the signature and, unless the provider keeps them, the
// cache_control markers from a kept block. The bool reports whether anything
// was dropped.
func stripBlock(block map[string]any, opts FilterOptions) (map[string]any, bool) {
	out := shallowCopy(block)
	changed := false
	if _, has := out["signature"]; has {
		delete(out, "signature")
		changed = true
	}
	if !opts.PreserveCacheControl {
		if _, has := out["cache_control"]; has {
			delete(out, "cache_control")
			changed = true
		}
	}
	return out, changed
}

func shallowCopy(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func stringField(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

// openAIToolFunction builds the Chat Completions `{type:"function",function:{…}}`
// tool. "description" is set only for a non-empty value: Bedrock Converse
// rejects a tool declaration whose description is "" with HTTP 400, and an MCP
// tool with no description is common.
func openAIToolFunction(name, description string, parameters any) map[string]any {
	fn := map[string]any{
		"name":       name,
		"parameters": parameters,
	}
	if description != "" {
		fn["description"] = description
	}
	return map[string]any{
		"type":     openaiBlockFunction,
		"function": fn,
	}
}

func parametersField(m map[string]any, key string) any {
	p, ok := m[key]
	if ok && p != nil {
		return p
	}
	return map[string]any{"type": "object", "properties": map[string]any{}}
}
