package translator

import (
	"crypto/sha256"
	"encoding/hex"
	json "encoding/json/v2"
	"regexp"
	"strconv"
	"strings"

	"9router/proxy/internal/log"
)

// SanitizeClaudePassthrough drops foreign server_tool_use blocks that would poison Claude history.
// Port of decolua/9router PR #3686 (fix/claude: drop server_tool_use blocks carrying a foreign id).
// Anthropic validates server_tool_use.id against ^srvtoolu_[a-zA-Z0-9_]+$ and 400s if not matched.
// Providers like z.ai/glm emit OpenAI-style call_ ids for built-in tools (e.g. analyze_image).
// In a mixed combo those blocks stay in history and every later Claude turn fails.
// This sanitizes before forwarding to a Claude/Anthropic upstream:
//   - drops server_tool_use whose id doesn't match srvtoolu_ pattern
//   - drops paired tool_result/web_search_tool_result referencing dropped ids
//   - strips empty text blocks and drops messages that end up with no content
//     Anthropic accepts (upstream #4316: a container_upload-only turn is content)
//   - restores a trailing user turn when the cleanup left an assistant tail
//
// intentionalPrefill says the client itself ended on an assistant turn (see
// ClaudeIntentionalPrefill); in that case the assistant tail is a prefill the
// client asked for and must survive untouched.
var serverToolUseIDRegex = regexp.MustCompile(`^srvtoolu_[a-zA-Z0-9_]+$`)

// claudeToolIDPattern is the Messages API's accepted tool id alphabet. Anthropic
// answers 400 "tool_use.id: String should match pattern" for any id outside it.
var claudeToolIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// SanitizeClaudeToolID rewrites an id to the Messages API alphabet.
//
// A tool call that came from another upstream — Codex, DeepSeek, Gemini, a
// custom node — can carry '.', ':', '/' or spaces in its id. 9router used to
// forward that id verbatim when translating the answer to Claude, the client
// stored it in its transcript, and every later turn routed to Anthropic was
// rejected with 400 until the turn aged out. The rewrite is deterministic
// (sha256 of the original), so a tool_use and its tool_result still pair.
func SanitizeClaudeToolID(id string) string {
	if id == "" || claudeToolIDPattern.MatchString(id) {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	return "toolu_" + hex.EncodeToString(sum[:])[:24]
}

// sanitizeClaudeToolIDs rewrites foreign tool ids in a Claude message array and
// reports whether anything changed.
func sanitizeClaudeToolIDs(messages []any) bool {
	changed := false
	for _, mRaw := range messages {
		msg, ok := mRaw.(map[string]any)
		if !ok {
			continue
		}
		blocks, ok := msg["content"].([]any)
		if !ok {
			continue
		}
		for _, bRaw := range blocks {
			block, ok := bRaw.(map[string]any)
			if !ok {
				continue
			}
			bType, _ := block["type"].(string)
			field := ""
			switch bType {
			case "tool_use", "server_tool_use":
				field = "id"
			case "tool_result", "web_search_tool_result":
				field = "tool_use_id"
			}
			if field == "" {
				continue
			}
			id, _ := block[field].(string)
			if next := SanitizeClaudeToolID(id); next != id {
				block[field] = next
				changed = true
			}
		}
	}
	return changed
}

// dropForeignBlockKeys removes `caller` from content blocks Anthropic does not
// accept it on. `caller` is agent attribution and only the tool_use block
// defines it; on a text block (or a text nested in a tool_result) the API
// answers "messages.<n>.content.<m>.text.caller: Extra inputs are not
// permitted" and refuses the whole request, so the turn poisons every later
// one. tool_use keeps it — the field is valid there.
func dropForeignBlockKeys(messages []any, anthropicLane bool) int {
	removed := 0
	for _, mRaw := range messages {
		msg, ok := mRaw.(map[string]any)
		if !ok {
			continue
		}
		removed += scrubBlockCallers(msg["content"], anthropicLane)
	}
	return removed
}

// scrubBlockCallers walks one message's content array, including the blocks
// nested in a tool_result, and reports how many callers were removed.
func scrubBlockCallers(content any, anthropicLane bool) int {
	blocks, ok := content.([]any)
	if !ok {
		return 0
	}
	removed := 0
	for _, bRaw := range blocks {
		block, ok := bRaw.(map[string]any)
		if !ok {
			continue
		}
		// tool_use keeps it only on Anthropic's own lane; a Messages-compatible
		// provider (commandcode-goat) answers "Invalid input at
		// messages.<n>.content" for the unknown key.
		if bType, _ := block["type"].(string); bType != "tool_use" || !anthropicLane {
			if _, has := block["caller"]; has {
				delete(block, "caller")
				removed++
			}
		}
		// tool_reference (Claude Code ToolSearch result) is Anthropic-only; the
		// same validator rejects it, so keep the tool name as plain text.
		if block["type"] == "tool_reference" && !anthropicLane {
			name, _ := block["tool_name"].(string)
			for k := range block {
				delete(block, k)
			}
			block["type"], block["text"] = "text", "[tool "+name+" loaded]"
			removed++
		}
		removed += scrubBlockCallers(block["content"], anthropicLane)
	}
	return removed
}

// sanitizeDropSink, when non-nil, receives the drop line instead of log.Debug.
// Tests set it to see what one body lost.
var sanitizeDropSink func(string)

// sanitizeDrops collects what one sanitize pass removed, as key:<name> /
// block:<type> tokens, and reports them once. A nil collector discards.
type sanitizeDrops struct {
	seen  map[string]bool
	items []string
}

func (d *sanitizeDrops) add(item string) {
	if d == nil || d.seen[item] {
		return
	}
	if d.seen == nil {
		d.seen = map[string]bool{}
	}
	d.seen[item] = true
	d.items = append(d.items, item)
}

func (d *sanitizeDrops) report() {
	if d == nil || len(d.items) == 0 {
		return
	}
	line := strings.Join(d.items, ",")
	if sanitizeDropSink != nil {
		sanitizeDropSink(line)
		return
	}
	log.Debug("translator", "claude sanitize removed", "items", line)
}

// adaptiveThinkingUnsupportedHaiku matches the major version around "haiku",
// in either id shape the registries use: after it (haiku-4-5, haiku-4.5) or
// before it (claude-4.5-haiku, claude-3-5-haiku-20241022). Go's regexp has no
// lookbehind, so the leading boundary is a capture group instead of the
// upstream `(?<![\d.])`.
var adaptiveThinkingUnsupportedHaiku = regexp.MustCompile(`(?i)haiku[-._]?(\d+)|(?:^|[^0-9.])(\d+)(?:[-._]\d+)?[-._]?haiku`)

// isAdaptiveThinkingUnsupported reports whether model is a Haiku that rejects
// thinking.type "adaptive" and output_config.effort. Haiku 3.x/4.x reject both;
// Haiku 5+ accepts only adaptive, so it must not be downgraded (upstream
// decolua/9router@0ad0a722b, #5183). An unversioned "haiku" keeps the old safe
// downgrade, and a non-Haiku model is never touched.
func isAdaptiveThinkingUnsupported(model string) bool {
	if !strings.Contains(strings.ToLower(model), "haiku") {
		return false
	}
	m := adaptiveThinkingUnsupportedHaiku.FindStringSubmatch(model)
	if m == nil {
		return true
	}
	major := m[1]
	if major == "" {
		major = m[2]
	}
	n, err := strconv.Atoi(major)
	if err != nil {
		return true
	}
	return n < 5
}

// downgradeUnsupportedHaikuThinking rewrites the two fields a pre-5 Haiku
// refuses, and reports whether it changed anything. Other output_config keys
// survive; the object goes only when effort was its last key.
func downgradeUnsupportedHaikuThinking(req map[string]any) bool {
	model, _ := req["model"].(string)
	if !isAdaptiveThinkingUnsupported(model) {
		return false
	}
	changed := false
	if thinking, ok := req["thinking"].(map[string]any); ok && thinking["type"] == "adaptive" {
		req["thinking"] = map[string]any{"type": "enabled", "budget_tokens": 10000}
		changed = true
	}
	outCfg, ok := req["output_config"].(map[string]any)
	if !ok || outCfg["effort"] == nil {
		return changed
	}
	delete(outCfg, "effort")
	if len(outCfg) == 0 {
		delete(req, "output_config")
	}
	return true
}

// SanitizeClaudePassthrough normalises a native Claude passthrough body with
// no provider context: mid-history system turns are always folded. The
// provider-aware form is SanitizeClaudePassthroughFor.
func SanitizeClaudePassthrough(body []byte, intentionalPrefill bool) []byte {
	return sanitizeClaudePassthrough(body, intentionalPrefill, "", "")
}

// SanitizeClaudePassthroughFor is the provider-aware form: on the gateway's
// own Claude provider a mid-history system turn may stay when the body is
// shaped for the mid-conversation-system beta (upstream
// shouldUseMidConversationSystem, decolua/9router 85e9243f).
func SanitizeClaudePassthroughFor(body []byte, intentionalPrefill bool, provider, model string) []byte {
	return sanitizeClaudePassthrough(body, intentionalPrefill, provider, model)
}

func sanitizeClaudePassthrough(body []byte, intentionalPrefill bool, provider, model string) []byte {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return body
	}
	messagesRaw, ok := req["messages"].([]any)
	if !ok || len(messagesRaw) == 0 {
		return body
	}
	droppedIDs := make(map[string]bool)
	changed := false
	var drops sanitizeDrops

	// A pre-5 Haiku answers 400 to thinking.type "adaptive" and to
	// output_config.effort, so the pair the client sent is downgraded before
	// the body goes upstream (upstream #5183). Haiku 5+ accepts only adaptive
	// and is left alone.
	if downgradeUnsupportedHaikuThinking(req) {
		changed = true
	}

	// Newer Claude models keep a role:"system" turn when the body is shaped
	// for the mid-conversation-system beta (a top-level system prompt, tools,
	// a capable model, and a real user turn before the first system message).
	// Folding them would change an operator-level directive into user text, so
	// the fold skips those bodies (upstream shouldUseMidConversationSystem,
	// decolua/9router 85e9243f).
	anthropicLane := provider == "" || provider == "claude" || provider == "anthropic"
	keepSystemRole := provider == "claude" && shouldUseMidConversationSystem(req, model)

	// A system turn is only valid at the head, or as the directive form (empty
	// content plus output_config) which the API accepts anywhere. Clients and
	// harnesses do inject reminders mid-history, and Anthropic then refuses the
	// whole request — "role 'system' must precede an 'assistant' message" — so
	// fold that text into the top-level system field instead.
	if !keepSystemRole {
		if kept, moved := liftMidArraySystemTurns(req, messagesRaw, anthropicLane); moved {
			messagesRaw = kept
			changed = true
		}
	}

	// A tool call that carries no arguments is never answerable: the client
	// rejects it for missing required fields and resends the whole history, so
	// the model reads its own bare call and repeats it. Dropping it here — and
	// the tool_result paired with it, which the second pass removes through
	// droppedIDs — stops the pattern instead of feeding it back.
	dropArgumentlessToolUses(messagesRaw, droppedIDs, &changed, &drops)

	// First pass: drop foreign server_tool_use and collect their ids
	// Wrap bare content block objects into single-element array (parity with decolua/9router v0.5.75 #8a81085)
	for _, mRaw := range messagesRaw {
		if msgMap, ok := mRaw.(map[string]any); ok {
			normalizeMessageContent(msgMap)
			for k := range foreignMessageKeys {
				if _, ok := msgMap[k]; ok {
					drops.add("key:" + k)
				}
			}
			if dropForeignMessageKeys(msgMap) {
				changed = true
			}
		}
	}

	for _, mRaw := range messagesRaw {
		msgMap, ok := mRaw.(map[string]any)
		if !ok {
			continue
		}
		contentRaw, exists := msgMap["content"]
		if !exists {
			continue
		}
		blocks, ok := contentRaw.([]any)
		if !ok {
			continue
		}
		var kept []any
		for _, bRaw := range blocks {
			block, ok := bRaw.(map[string]any)
			if !ok {
				kept = append(kept, bRaw)
				continue
			}
			bType, _ := block["type"].(string)
			if bType == "server_tool_use" {
				id, _ := block["id"].(string)
				if !serverToolUseIDRegex.MatchString(id) {
					drops.add("block:server_tool_use")
					droppedIDs[id] = true
					changed = true
					continue
				}
			}
			// Strip empty text blocks and invalid thinking blocks. The same
			// contentful rule decides whether the whole message survives below,
			// so both read it from one place.
			if (bType == "text" || bType == "thinking") && !isContentfulBlock(block) {
				drops.add("block:" + bType)
				changed = true
				continue
			}
			kept = append(kept, bRaw)
		}
		if len(kept) != len(blocks) {
			msgMap["content"] = kept
		}
	}

	// Second pass: drop tool_result referencing dropped server_tool_use ids
	if dropToolResultsForIDs(messagesRaw, droppedIDs, &drops) {
		changed = true
	}

	// Third pass: drop messages whose content carries nothing Anthropic accepts
	// and repair a tail the removal promoted to an assistant turn. The rule
	// lives in one place because the OpenAI→Claude conversion path needs it too
	// — see DropNonContentfulClaudeMessages for the emptiness rule and the
	// trailing-turn repair (upstream #4316, ensureTrailingUserTurn
	// open-sse/translator/formats/claude.js:345-349).
	if filtered, removed, dropped := dropNonContentfulClaudeMessages(messagesRaw, intentionalPrefill); dropped {
		for _, label := range removed {
			drops.add(label)
		}
		messagesRaw = filtered
		changed = true
	}

	// Drop Claude Code identity from the system field so it is not forwarded
	// to the raw Anthropic API. Only the exact Claude Code banner prefix
	// ("You are Claude Code...") is treated as identity; a user prompt such as
	// "expert on Anthropic Agent SDK" is preserved. If removal empties the
	// system field, the "system" key is deleted entirely rather than left as
	// "" or [].
	if systemVal, ok := req["system"]; ok {
		cleaned := dropClaudeIdentitySystemBlock(systemVal)
		before, _ := json.Marshal(systemVal)
		after, _ := json.Marshal(cleaned)
		if string(before) != string(after) {
			if isEmptySystem(cleaned) {
				delete(req, "system")
			} else {
				req["system"] = cleaned
			}
			changed = true
		}
	}

	if sanitizeClaudeToolIDs(messagesRaw) {
		changed = true
	}
	if dropForeignBlockKeys(messagesRaw, anthropicLane) > 0 {
		drops.add("key:caller")
		changed = true
	}
	if !changed {
		return body
	}
	drops.report()
	req["messages"] = messagesRaw

	if out, err := json.Marshal(req, json.Deterministic(true)); err == nil {
		return out
	}
	return body
}

// foreignMessageKeys are the message keys known not to belong to a Messages API
// message object. Anthropic answers them with
// "messages.<n>.<key>: Extra inputs are not permitted" and refuses the whole
// request, so one that reaches history poisons every later turn.
//
// This is a denylist on purpose: a key it does not name is forwarded. A newer
// CLI adding a field must not have it deleted silently here.
var foreignMessageKeys = map[string]struct{}{
	"reasoning_content": {},
	"output_config":     {},
	"tool_calls":        {},
	"function_call":     {},
	"reasoning":         {},
}

// dropForeignMessageKeys removes the known-foreign keys from one message and
// reports whether anything was dropped. The usual offender is
// `reasoning_content`, which OpenAI-shaped clients echo back on assistant turns
// and which passes through untouched when a combo mixes lanes. `output_config`
// is another: it is a request-level field, and on a message the API answers
// "messages.<n>.output_config: Extra inputs are not permitted".
func dropForeignMessageKeys(msgMap map[string]any) bool {
	dropped := false
	for k := range foreignMessageKeys {
		if _, ok := msgMap[k]; !ok {
			continue
		}
		delete(msgMap, k)
		dropped = true
	}
	return dropped
}

func normalizeMessageContent(msgMap map[string]any) {
	if c, ok := msgMap["content"].(map[string]any); ok {
		delete(c, "cache_control")
		msgMap["content"] = []any{c}
	}
}
