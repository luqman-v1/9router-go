package executor

import (
	"crypto/sha256"
	"encoding/hex"
	json "encoding/json/v2"
	"fmt"
	"regexp"
	"strings"

	"9router/proxy/internal/providers"
)

func qoderFileStub(name string) string {
	if name == "" {
		name = "file"
	}
	return "[file omitted: " + name + " — Qoder reads documents via its file API, not inlined bytes]"
}

// qoderTextOf flattens a message content to plain text. Image blocks
// contribute nothing, matching upstream's extractText.
func qoderTextOf(content any) string {
	switch value := content.(type) {
	case string:
		return value
	case nil:
		return ""
	case []any:
		var parts []string
		for _, item := range value {
			block, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if block["type"] == qoderBlockText {
				if text, ok := block["text"].(string); ok {
					parts = append(parts, text)
					continue
				}
			}
			if text, ok := block["text"].(string); ok {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "\n")
	default:
		return fmt.Sprintf("%v", value)
	}
}

// qoderLastUserText returns the final user turn's text, which Qoder mirrors
// into chat_context.originalContent and chat_context.text.
func qoderLastUserText(messages []any) string {
	for i := len(messages) - 1; i >= 0; i-- {
		msg, ok := messages[i].(map[string]any)
		if !ok || msg["role"] != "user" {
			continue
		}
		if content, ok := msg["content"].(string); ok {
			return content
		}
		return qoderTextOf(msg["content"])
	}
	return ""
}

// qoderStableHash is upstream's stableHash: a sha256 over the prefix and each
// part NUL-separated, truncated to 16 hex chars.
func qoderStableHash(prefix string, parts ...string) string {
	h := sha256.New()
	h.Write([]byte(prefix))
	for _, part := range parts {
		h.Write([]byte{0})
		h.Write([]byte(part))
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// qoderStableChatRecordId derives chat_record_id (and request_set_id) from the
// conversation, so the same turn keeps the same record and a changed one gets
// a fresh id. Port of upstream's stableChatRecordId.
func qoderStableChatRecordId(model string, messages []any, tools []any, maxTokens int) string {
	h := sha256.New()
	h.Write([]byte("qoder-record\x00"))
	h.Write([]byte(model))
	for _, item := range messages {
		msg, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if role, ok := msg["role"].(string); ok && role != "" {
			h.Write([]byte{0})
			h.Write([]byte(role))
		}
		switch content := msg["content"].(type) {
		case string:
			if content != "" {
				h.Write([]byte{0})
				h.Write([]byte(content))
			}
		case []any:
			// Include image refs so the same prompt with a different image
			// gets a distinct chat_record_id.
			encoded, err := json.Marshal(content)
			if err != nil {
				continue
			}
			h.Write([]byte{0})
			h.Write(encoded)
		}
	}
	if tools != nil {
		if encoded, err := json.Marshal(tools); err == nil {
			h.Write([]byte{0})
			h.Write(encoded)
		}
	}
	_, _ = fmt.Fprintf(h, "\x00mt=%d", maxTokens)
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// qoderTruncate shortens a string for the business.name label, upstream's
// truncate().
func qoderTruncate(s string, n int) string {
	if s == "" {
		return ""
	}
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// qoderNormalizeContent shapes one message's content for Qoder.
//
// Text-only content is flattened to a plain string (Qoder's historical shape).
// When images are present the content stays an array and image blocks are kept
// as OpenAI-style image_url parts. The legacy top-level image_urls and
// chat_context.imageUrls slots stay null: qodercli leaves them null too.
func qoderNormalizeContent(content any) any {
	switch value := content.(type) {
	case string:
		return value
	case nil:
		return ""
	case []any:
		return qoderNormalizeBlocks(value)
	default:
		return fmt.Sprintf("%v", value)
	}
}

// qoderNormalizeBlocks is the multipart half of qoderNormalizeContent.
func qoderNormalizeBlocks(content []any) any {
	var blocks []any
	var textParts []string
	hasImage := false

	pushText := func(text string) {
		if text == "" {
			return
		}
		// Text before the first image block is collected separately and
		// prepended once, so a text→image turn keeps its reading order.
		if hasImage || len(blocks) > 0 {
			blocks = append(blocks, map[string]any{"type": qoderBlockText, "text": text})
			return
		}
		textParts = append(textParts, text)
	}

	for _, item := range content {
		block, ok := item.(map[string]any)
		if !ok {
			continue
		}
		// OpenAI image_url and Claude image blocks both become one canonical
		// image_url part.
		if url := qoderImageURLOf(block); url != "" {
			blocks = append(blocks, qoderImageBlock(url))
			hasImage = true
			continue
		}
		if url := qoderClaudeImageURL(block); url != "" {
			blocks = append(blocks, qoderImageBlock(url))
			hasImage = true
			continue
		}
		switch block["type"] {
		case qoderBlockFile:
			pushText(qoderFileStub(qoderFileName(block)))
		case qoderBlockDocument:
			name, _ := block["title"].(string)
			pushText(qoderFileStub(name))
		default:
			if text, ok := block["text"].(string); ok && text != "" {
				pushText(text)
			}
		}
	}

	if !hasImage {
		return strings.Join(textParts, "\n")
	}
	if len(textParts) > 0 {
		blocks = append([]any{map[string]any{"type": qoderBlockText, "text": strings.Join(textParts, "\n")}}, blocks...)
	}
	return blocks
}

// qoderImageBlock is the one image shape Qoder accepts, in both OpenAI and
// Claude form.
func qoderImageBlock(url string) map[string]any {
	return map[string]any{
		"type":      qoderBlockImageURL,
		"image_url": map[string]any{"url": url},
	}
}

// qoderImageURLOf reads an OpenAI image_url block's URL, tolerating both the
// string and the {url:…} form.
func qoderImageURLOf(block map[string]any) string {
	if block["type"] != qoderBlockImageURL {
		return ""
	}
	switch value := block["image_url"].(type) {
	case string:
		return value
	case map[string]any:
		if url, ok := value["url"].(string); ok {
			return url
		}
	}
	return ""
}

// qoderClaudeImageURL converts a Claude {type:"image",source:{…}} block to an
// OpenAI image_url URL. Claude base64 becomes a data URI; a plain URL is used
// as-is.
func qoderClaudeImageURL(block map[string]any) string {
	if block["type"] != qoderBlockImage || block["source"] == nil {
		return ""
	}
	source, ok := block["source"].(map[string]any)
	if !ok {
		return ""
	}
	if data, ok := source["data"].(string); ok && data != "" && source["type"] == "base64" {
		mime, _ := source["media_type"].(string)
		if mime == "" {
			mime = "image/png"
		}
		return "data:" + mime + ";base64," + data
	}
	if url, ok := source["url"].(string); ok {
		return url
	}
	return ""
}

// qoderFileName picks a filename out of an OpenAI file block.
func qoderFileName(block map[string]any) string {
	file, ok := block["file"].(map[string]any)
	if !ok {
		return ""
	}
	for _, key := range []string{"filename", "name"} {
		if name, ok := file[key].(string); ok && name != "" {
			return name
		}
	}
	return ""
}

// qoderModelKey is the model id Qoder knows the model by: the wire id with any
// Qoder qualifier stripped, so `qd/qfmodel`, `qoder/qfmodel` and `qfmodel`
// all resolve to the same key.
//
// The chat router normally hands the executor an already-resolved bare id, but
// a client can send the aliased form and an unknown prefix must not be mistaken
// for part of the model name — that would look up a model_config key the
// catalogue has never heard of.
func qoderModelKey(model string) string {
	key := strings.TrimSpace(model)
	if prefix, rest, found := strings.Cut(key, "/"); found {
		switch providers.ResolveAlias(prefix) {
		case "qoder", "qoder-cn", "qoder-team":
			key = rest
		}
	}
	return key
}

// qoderAsAgentSDK rewrites Claude Code's identity line to the Claude Agent SDK
// form Qoder accepts. Port of upstream's asAgentSDK.
var qoderAsAgentSDKRe = regexp.MustCompile(`You\s+are\s+Claude\s+Code,\s+Anthropic's\s+official\s+CLI\s+for\s+Claude(?:,\s+running\s+within\s+the\s+Claude\s+Agent\s+SDK)?\.`)

func qoderAsAgentSDK(text string) string {
	return qoderAsAgentSDKRe.ReplaceAllString(text, "You are a Claude agent, built on Anthropic's Claude Agent SDK.")
}

// qoderHarnessComma inserts a comma before a harness verb so Qoder's queue
// does not stall. Port of upstream's harnessComma.
var qoderHarnessCommaRe = regexp.MustCompile(`(?i)(\bYou are (?:an?|the)\s[^\n.,]{0,60}?\b(?:agent|assistant))\s+(powered by|running on|running in|built on|based on)\b`)

func qoderHarnessComma(text string) string {
	return qoderHarnessCommaRe.ReplaceAllString(text, "$1, $2")
}

// qoderNeutralKimi rewrites Kimi Code's identity opener to a neutral coding
// agent line. Qoder CN parks a request whose system prompt opens with "You
// are Kimi Code, ..." in the never-moving 10605 / p2 / RESOURCE_LIMIT queue;
// the same request with a neutral opening answers at once. The match is the
// identity at the start of a line only, so later mentions of Kimi Code and the
// user's own messages go as written. Port of upstream's neutralKimi
// (magpie-community/plugins packages/qoder 0.2.81, commit 39bc3afe5).
var qoderNeutralKimiRe = regexp.MustCompile(`(?im)^([ \t]*)You\s+are\s+Kimi(?:\s+Code)?\b`)

func qoderNeutralKimi(text string) string {
	return qoderNeutralKimiRe.ReplaceAllString(text, "${1}You are a coding agent")
}

// qoderNameAlone splits a capitalized agent name written before a comma into
// two sentences. Qoder CN parks "You are ZCode, an interactive agent" in the
// same never-moving queue; "You are ZCode. You are an interactive agent" is
// answered at once. Any name whose first token is one of Qoder's own
// (Qoder, Lingma, QwenWork) is left unchanged, multiword or not ("You are
// Qoder Code, an agent"), matching upstream's `(?!Qoder\b|Lingma\b|QwenWork\b)`
// negative lookahead. Lowercase forms ("You are opencode, ...") and
// non-descriptor clauses ("You are Dev, and...") are also left unchanged. Port
// of upstream's nameAlone (magpie-community/plugins packages/qoder 0.2.79,
// commit 577aedc9d); Go RE2 has no lookahead, so the follower is captured and
// re-emitted.
var qoderNameAloneRe = regexp.MustCompile(`\bYou are ([A-Z][\w.+-]*(?:[ \t][A-Z][\w.+-]*){0,2}),[ \t]*(an?|the|based|built|powered|running|made|created|developed|trained)\b`)

func qoderNameAlone(text string) string {
	return qoderNameAloneRe.ReplaceAllStringFunc(text, func(match string) string {
		sub := qoderNameAloneRe.FindStringSubmatch(match)
		if len(sub) != 3 {
			return match
		}
		name := sub[1]
		if i := strings.IndexAny(name, " \t"); i >= 0 {
			name = name[:i]
		}
		switch name {
		case "Qoder", "Lingma", "QwenWork":
			return match
		}
		return "You are " + name + ". You are " + sub[2]
	})
}

// qoderNormalizedMessages extracts role:system and role:developer messages into
// one combined systemText (so developer is never sent raw and prompt rewrites
// run once before prepending a single leading role:system message) and flattens
// multipart content, except image blocks.
func qoderNormalizedMessages(messages []any) ([]any, string) {
	if len(messages) == 0 {
		return []any{}, ""
	}
	var systemParts []string
	out := make([]any, 0, len(messages))
	for _, item := range messages {
		msg, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if msg["role"] == qoderSystemRole || msg["role"] == qoderDeveloperRole {
			if text := qoderTextOf(msg["content"]); text != "" {
				systemParts = append(systemParts, text)
			}
			continue
		}
		cloned := make(map[string]any, len(msg))
		for k, v := range msg {
			cloned[k] = v
		}
		cloned["content"] = qoderNormalizeContent(msg["content"])
		out = append(out, cloned)
	}
	return out, strings.Join(systemParts, "\n\n")
}

// qoderResolveMaxTokens mirrors upstream's clamp: start from the model's own
// output ceiling (falling back to 32768) and never exceed what the client
// asked for.
func qoderResolveMaxTokens(modelConfig map[string]any, body map[string]any) int {
	maxTokens := qoderDefaultMaxTokens
	if ceiling := qoderPositiveInt(modelConfig["max_output_tokens"]); ceiling > 0 {
		maxTokens = ceiling
	}
	for _, key := range []string{"max_tokens", "max_completion_tokens"} {
		if requested := qoderPositiveInt(body[key]); requested > 0 && requested < maxTokens {
			maxTokens = requested
		}
	}
	return maxTokens
}

// qoderPositiveInt reads a decoded JSON number that must be a positive
// integer, returning 0 for anything else (absent, null, string, negative).
func qoderPositiveInt(v any) int {
	value, ok := jsonNumber(v)
	if !ok || value <= 0 {
		return 0
	}
	return int(value)
}

// qoderBuiltChat is the outcome of building the request body.
type qoderBuiltChat struct {
	QoderKey    string
	Payload     map[string]any
	ModelConfig map[string]any
}

// qoderChatModelConfig copies the catalog entry echoed as model_config, minus
// its `source` field. Qoder routes the chat by that field: with the catalog's
// source:"system" the request lands in the managed lane and answers
// 10605/queueType=p3 whenever that lane is busy — measured live against a
// free model (dfmodel) that the same payload with the field absent (or set to
// "user") is served immediately. Everything else stays the catalog's, so
// max_input_tokens, is_reasoning and context_config keep steering the request
// exactly as they do for the IDE. The X-Model-Source header keeps reporting
// the catalog's source.
func qoderChatModelConfig(modelConfig map[string]any) map[string]any {
	if _, ok := modelConfig["source"]; !ok {
		return modelConfig
	}
	withoutSource := make(map[string]any, len(modelConfig))
	for k, v := range modelConfig {
		if k == "source" {
			continue
		}
		withoutSource[k] = v
	}
	return withoutSource
}

// buildQoderChatRequestWithAttachments maps an OpenAI chat body onto the payload
// Qoder expects, optionally rewriting inlined attachments and uploading them
