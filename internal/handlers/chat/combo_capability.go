package chat

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"net/http"
	"slices"
	"sort"
	"strings"

	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
)

func isRetryableComboError(ue *upstreamError) bool {
	if ue == nil {
		return false
	}
	if ue.StatusCode >= 400 && ue.StatusCode < 500 &&
		ue.StatusCode != http.StatusTooManyRequests &&
		!providers.FreePiIsConcurrentSessionCode(ue.Body) {
		return false
	}
	return true
}

// isRequestScopedComboError reports whether the failure is about the request
// rather than about the account. Advancing to the next member is still worth
// trying — another provider may accept what this one rejected — but when every
// member refuses, the first such refusal is the only failure that tells the
// client what to change, so it is the one to return.
//
// The carve-outs are the statuses whose verdict is about the credential or the
// quota, not the request: the combo's effective trigger set lists them (the
// global default is providers.RetryableStatusCodes), so the remaining
// connections of that account must still be tried, and a later member's 5xx
// must stay the answer when none of them can serve. Re-sending a true
// request-scoped 4xx to those connections cannot help: the request is what
// was rejected. triggers is the combo's resolved set (comboFallbackTriggerSet);
// a nil map reads every 4xx as request-scoped.
func isRequestScopedComboError(ue *upstreamError, triggers map[int]bool) bool {
	if ue == nil || ue.StatusCode < 400 || ue.StatusCode >= 500 {
		return false
	}
	// free-pi's `concurrent_session` is a 409 whose verdict is about the
	// ACCOUNT'S capacity, not about the request: the account already holds its
	// maximum number of live sessions, so another account can serve this exact
	// request unchanged. Treating it as request-scoped ended the pass and
	// returned the conflict to the client, which is why a second free-pi account
	// never picked up a mid-conversation switch. Keyed on the envelope `code`
	// rather than the status: 409 is a generic conflict and only this provider's
	// session code means "try another account".
	if ue.StatusCode == http.StatusConflict && providers.FreePiIsConcurrentSessionCode(ue.Body) {
		return false
	}
	return !triggers[ue.StatusCode]
}

// noteRequestScoped records the pass's first request-scoped refusal when ue is
// one and none was recorded yet. The first wins: later members are a different
// provider's opinion about the same request, and a 5xx from one of them says
// nothing a client could act on.
func noteRequestScoped(slot **upstreamError, ue *upstreamError, triggers map[int]bool) {
	if *slot == nil && isRequestScopedComboError(ue, triggers) {
		*slot = ue
	}
}

// comboFallbackTriggerSet resolves the effective fallback trigger set for the
// combo a request addresses by name: the combo's stored per-combo status
// codes when it carries one, else the global providers.RetryableStatusCodes
// map. A read failure fails open to the global map — the override is an
// operator steer, not a gate.
func (h *ChatHandler) comboFallbackTriggerSet(ctx context.Context, comboName string) map[int]bool {
	if h.Repo == nil || comboName == "" {
		return providers.RetryableStatusCodes
	}
	raw, err := h.Repo.ComboFallbackStatusCodesByName(ctx, comboName)
	if err != nil {
		return providers.RetryableStatusCodes
	}
	return providers.FallbackTriggerSet(raw)
}

func (h *ChatHandler) comboFallbackCombos(ctx context.Context, comboName string) []string {
	if h.Repo == nil || comboName == "" {
		return nil
	}
	settings := h.settingsForRequest(ctx)
	if settings == nil {
		log.Warn("combo", "comboFallbackCombos settings row unreadable for this request")
		return nil
	}
	cfg, ok := settings.ComboStrategies[comboName]
	log.Info("combo", "comboFallbackCombos check", "comboName", comboName, "ok", ok, "fallbackCombos", cfg.FallbackCombos)
	if !ok {
		return nil
	}
	return cfg.FallbackCombos
}

// detectNewTurn reports whether the request body starts a new conversation
// turn. A turn boundary is the most recent plain-text user message; a request
// whose last user-type message is a tool result continues the current turn,
// and the combo must not switch providers mid-turn (Gemini thinking models
// require a thought_signature on every current-turn functionCall, which only
// the model that made the call can provide).
func detectNewTurn(body []byte) bool {
	var req struct {
		Messages []struct {
			Role    string         `json:"role"`
			Content jsontext.Value `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return true
	}
	for i := len(req.Messages) - 1; i >= 0; i-- {
		msg := req.Messages[i]
		if msg.Role == "tool" {
			return false
		}
		if msg.Role != "user" {
			continue
		}
		return contentHasText(msg.Content)
	}
	return true
}

// contentHasText reports whether OpenAI message content contains plain text.
func contentHasText(content jsontext.Value) bool {
	var s string
	if err := json.Unmarshal(content, &s); err == nil {
		return s != ""
	}
	var parts []struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(content, &parts); err == nil {
		for _, p := range parts {
			if p.Text != "" {
				return true
			}
		}
	}
	return false
}

// DetectRequiredCapabilities extracts the capabilities a request needs.
//
// Modalities (vision/pdf/audioInput/videoInput) are scanned only on the current
// user turn — the trailing run after the last assistant/model message, which
// may span several messages. Media in older turns must not pin the combo to a
// vision model; that history is stripped or placeholdered downstream.
// "tools" is request-wide because it lives in the top-level tools array.
//
// Port of upstream detectRequiredCapabilities (open-sse/services/combo.js).
func DetectRequiredCapabilities(body []byte) map[string]bool {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return map[string]bool{}
	}
	return DetectRequiredCapabilitiesMap(m)
}

// DetectRequiredCapabilitiesMap is DetectRequiredCapabilities over an
// already-decoded body. It only reads the map, so the request path can share
// its single decode instead of paying a second one here (body_decode.go).
func DetectRequiredCapabilitiesMap(m map[string]any) map[string]bool {
	required := make(map[string]bool)
	if m == nil {
		return required
	}

	// OpenAI / Claude / Hermes / Ollama.
	for _, msg := range trailingUserItems(m["messages"]) {
		scanMessage(msg, required)
	}
	// Responses API.
	for _, item := range trailingUserItems(m["input"]) {
		scanContentBlocks(itemContent(item), required)
	}
	// Gemini / Antigravity.
	contents, _ := m["contents"].([]any)
	if len(contents) == 0 {
		if req, ok := m["request"].(map[string]any); ok {
			contents, _ = req["contents"].([]any)
		}
	}
	for _, c := range trailingUserItems(contents) {
		scanContentBlocks(itemParts(c), required)
	}

	if tools, ok := m["tools"].([]any); ok {
		for _, t := range tools {
			tm, ok := t.(map[string]any)
			if !ok {
				continue
			}
			// Three spellings of one tool declaration, because three
			// surfaces reach this loop: the OpenAI wrapper
			// ({"type":"function","function":{...}}), Gemini's
			// functionDeclarations, and the native Anthropic Messages
			// shape ({"name":...,"input_schema":{...}}) Claude Code
			// sends on /v1/messages. A detector that only knew the first
			// left the whole requirement unarmed on that surface, so a
			// steered request passed every candidate there.
			if tm["type"] == "function" || tm["function"] != nil ||
				tm["functionDeclarations"] != nil || tm["name"] != nil ||
				tm["input_schema"] != nil {
				required["tools"] = true
				break
			}
		}
	}

	return required
}

// isAssistantRole reports whether a message is a model turn, which ends the
// current user run.
func isAssistantRole(role string) bool {
	return role == "assistant" || role == "model"
}

// trailingUserItems returns the trailing run of items after the last
// assistant/model entry — the current user turn. It may span several messages
// (text + image split across blocks).
func trailingUserItems(arr any) []any {
	list, ok := arr.([]any)
	if !ok || len(list) == 0 {
		return nil
	}
	i := len(list) - 1
	for i >= 0 {
		role := ""
		if m, ok := list[i].(map[string]any); ok {
			role, _ = m["role"].(string)
		}
		if isAssistantRole(role) {
			break
		}
		i--
	}
	return list[i+1:]
}

// itemParts reads a Gemini content entry's parts field.
func itemParts(item any) any {
	if m, ok := item.(map[string]any); ok {
		return m["parts"]
	}
	return nil
}

// scanMessage checks one message for capability requirements, covering the
// shapes that carry media outside the standard content array.
func scanMessage(msg any, required map[string]bool) {
	m, ok := msg.(map[string]any)
	if !ok {
		return
	}

	// Ollama / Hermes images array.
	if images, ok := m["images"].([]any); ok && len(images) > 0 {
		required["vision"] = true
	}

	// Vercel AI SDK / Hermes attachments / experimental_attachments.
	attachments, _ := m["experimental_attachments"].([]any)
	if len(attachments) == 0 {
		attachments, _ = m["attachments"].([]any)
	}
	for _, raw := range attachments {
		att, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		mime := firstString(att, "contentType", "mediaType")
		if mime == "" {
			if url, ok := att["url"].(string); ok {
				mime = dataURIMime(url)
			}
		}
		if mime != "" {
			addByMime(required, mime)
		} else if att["url"] != nil || att["data"] != nil {
			required["vision"] = true
		}
	}

	// Direct message-level modality properties.
	if m["image_url"] != nil || m["image"] != nil {
		required["vision"] = true
	}
	if m["audio_url"] != nil || m["audio"] != nil {
		required["audioInput"] = true
	}

	scanContentBlocks(m["content"], required)

	// Data URIs embedded in plain string content.
	if s, ok := m["content"].(string); ok {
		switch {
		case strings.Contains(s, "data:image/"):
			required["vision"] = true
		case strings.Contains(s, "data:audio/"):
			required["audioInput"] = true
		case strings.Contains(s, "data:application/pdf"):
			required["pdf"] = true
		}
	}
}

// scanContentBlocks walks a content array.
func scanContentBlocks(content any, required map[string]bool) {
	blocks, ok := content.([]any)
	if !ok {
		return
	}
	for _, b := range blocks {
		scanContentBlock(b, required)
	}
}

// scanContentBlock checks a single content block for capability requirements.
func scanContentBlock(block any, required map[string]bool) {
	b, ok := block.(map[string]any)
	if !ok {
		return
	}
	typ, _ := b["type"].(string)
	switch typ {
	case "image_url", "image", "input_image":
		required["vision"] = true
	case "input_audio", "audio_url", "audio":
		required["audioInput"] = true
	case "input_video", "video_url", "video":
		required["videoInput"] = true
	case "file", "document", "input_file":
		// Infer the modality from an embedded mime when available; fall back
		// to pdf for a generic file.
		if mime := fileBlockMime(b); mime != "" {
			addByMime(required, mime)
		} else {
			required["pdf"] = true
		}
	}

	// Gemini parts carry a mime on inlineData / fileData.
	if inner, ok := b["inlineData"].(map[string]any); ok {
		addByMime(required, stringOf(inner, "mimeType"))
	}
	if inner, ok := b["fileData"].(map[string]any); ok {
		addByMime(required, stringOf(inner, "mimeType"))
	}
}

// fileBlockMime digs a mime type out of the several shapes a file block uses
// to carry its payload.
func fileBlockMime(b map[string]any) string {
	if ia, ok := b["input_audio"].(map[string]any); ok {
		if format := stringOf(ia, "format"); format != "" {
			return "audio/" + format
		}
	}
	if file, ok := b["file"].(map[string]any); ok {
		if data := stringOf(file, "file_data"); data != "" {
			return dataURIMime(data)
		}
	}
	if source, ok := b["source"].(map[string]any); ok {
		if mime := stringOf(source, "media_type"); mime != "" {
			return mime
		}
		if data := stringOf(source, "data"); data != "" {
			return dataURIMime(data)
		}
	}
	return ""
}

// addByMime maps a mime type to its capability. An empty or unknown mime is
// ignored so an unrelated content type does not pin the combo.
func addByMime(required map[string]bool, mime string) {
	switch {
	case mime == "":
		return
	case strings.HasPrefix(mime, "image/"):
		required["vision"] = true
	case mime == "application/pdf":
		required["pdf"] = true
	case strings.HasPrefix(mime, "audio/"):
		required["audioInput"] = true
	case strings.HasPrefix(mime, "video/"):
		required["videoInput"] = true
	}
}

// dataURIMime extracts the mime from a "data:<mime>;base64,..." URL.
func dataURIMime(url string) string {
	rest, ok := strings.CutPrefix(url, "data:")
	if !ok {
		return ""
	}
	mime, _, ok := strings.Cut(rest, ",")
	if !ok {
		return ""
	}
	mime, _, _ = strings.Cut(mime, ";")
	return mime
}

// firstString returns the first key that holds a string value.
func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v := stringOf(m, k); v != "" {
			return v
		}
	}
	return ""
}

// stringOf reads a string field, returning "" when absent or another type.
func stringOf(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

// ReorderByCapabilities stably floats models satisfying constraints to the
// front. Never drops a model, so the fallback chain stays intact.
//
// Tier 0: satisfies all hard AND all soft capabilities.
// Tier 1: satisfies every hard capability.
// Tier 2: the rest.
//
// Port of upstream reorderByCapabilities (open-sse/services/combo.js).
func ReorderByCapabilities(comboModels []string, required map[string]bool) []string {
	return reorderByCapabilities(comboModels, required, nil)
}

// reorderComboByCapabilities is ReorderByCapabilities with the request's
// provider-node map, so a custom node's seat resolves to that node's id —
// the spelling its declared capabilities (caps overrides, custom-model caps)
// are stored under — instead of its display prefix, which no table knows.
// prefixToNode maps a display prefix to the node id; nil keeps the alias-only
// resolution of ReorderByCapabilities.
func (h *ChatHandler) reorderComboByCapabilities(comboModels []string, required map[string]bool) []string {
	prefixToNode, err := h.nodePrefixToIDMap()
	if err != nil {
		// The node namespace is a nice-to-have for ordering: failing the
		// reorder over an unreadable node table would break routing, and
		// the alias-only resolution still answers every registry entry.
		log.Warn("combo", "provider node prefixes unavailable for capability reorder", "error", err)
		prefixToNode = nil
	}
	return reorderByCapabilities(comboModels, required, prefixToNode)
}

func reorderByCapabilities(comboModels []string, required map[string]bool, prefixToNode map[string]string) []string {
	if len(required) == 0 || len(comboModels) <= 1 {
		return comboModels
	}

	hard := requiredHardCaps(required)
	soft := make([]string, 0, len(required))
	for cap := range required {
		if !slices.Contains(adapterCapabilityKeys, cap) {
			soft = append(soft, cap)
		}
	}

	tier := make(map[string]int, len(comboModels))
	order := make([]string, len(comboModels))
	for i, m := range comboModels {
		tier[m] = capabilityTier(m, hard, soft, prefixToNode)
		order[i] = m
	}

	sort.SliceStable(order, func(i, j int) bool { return tier[order[i]] < tier[order[j]] })
	return order
}

// capabilityTier scores one model entry: 0 covers hard+soft, 1 covers hard
// only, 2 covers neither.
//
// A seat that dispatches through a custom provider node always scores 0.
// The capability tables are keyed by registry provider and model name, so
// for a custom node a missing flag (vision, tools, …) is absence of
// knowledge, not a declaration of incapability — the node's upstream may
// serve the capability today and the tables would still read false. Tiering
// that absence as 2 silently demoted every custom seat behind any registry
// member that declares the capability, overriding the operator's fallback
// order on every image/tool request even though the custom upstream answers
// fine when reached. The seat keeps its operator-arranged position in both
// directions: a custom seat declaring the capability is not promoted either,
// it is already where the fallback chain puts it. Registry seats keep the
// full 0/1/2 scoring, so a known text-only built-in still sinks behind a
// known-capable one.
func capabilityTier(modelEntry string, hard, soft []string, prefixToNode map[string]string) int {
	if isCustomNodeEntry(modelEntry, prefixToNode) {
		return 0
	}
	caps := modelEntryCapsMapped(modelEntry, prefixToNode)
	for _, c := range hard {
		if !capabilityFlag(caps, c) {
			return 2
		}
	}
	for _, c := range soft {
		if !capabilityFlag(caps, c) {
			return 1
		}
	}
	return 0
}

// isCustomNodeEntry reports whether a "provider/model" entry dispatches
// through a custom provider node: spelled with the node's display prefix
// (prefixToNode hit), with the node's id (an openai-/anthropic-compatible
// or custom-embedding id, or a registered node id), so both combo seat
// spellings are covered.
func isCustomNodeEntry(modelEntry string, prefixToNode map[string]string) bool {
	prefix, _ := splitProviderModel(modelEntry)
	key := strings.ToLower(strings.TrimSpace(prefix))
	if _, ok := prefixToNode[key]; ok {
		return true
	}
	id := entryProviderID(modelEntry, prefixToNode)
	if isCompatibleProviderID(id) || isCompatibleProviderID(prefix) {
		return true
	}
	for _, nodeID := range prefixToNode {
		if nodeID == id {
			return true
		}
	}
	return false
}

// modelEntryCaps resolves the capability block for a "provider/model" entry.
func modelEntryCaps(modelEntry string) providers.Capabilities {
	return modelEntryCapsMapped(modelEntry, nil)
}

// modelEntryCapsMapped is modelEntryCaps with the provider-node map: the
// entry's provider is resolved to the id it dispatches through (node id for
// a custom prefix, canonical id for a registry alias) before the lookup, so
// declarations stored under that id are visible. A nil map keeps alias-only
// resolution.
func modelEntryCapsMapped(modelEntry string, prefixToNode map[string]string) providers.Capabilities {
	_, model := splitProviderModel(modelEntry)
	return providers.GetCapabilitiesForModel(entryProviderID(modelEntry, prefixToNode), model)
}

// comboRespectsStoredOrder reports whether this combo asked to skip the
// rotation strategy and walk its stored model list in order. The flag lives in
// the combo's own strategy row (settings.comboStrategies[name]) so it can
// differ per combo, the same place smartPolicy and sessionSticky live.
//
// A settings read that fails is treated as "not set" rather than as an error:
// the caller is mid-request with a combo to route, and the rotation strategy
// is the behaviour every combo had before the flag existed.
func (h *ChatHandler) comboRespectsStoredOrder(ctx context.Context, comboName string) bool {
	if h.Repo == nil || comboName == "" {
		return false
	}
	settings := h.settingsForRequest(ctx)
	if settings == nil {
		return false
	}
	cfg, ok := settings.ComboStrategies[comboName]
	if !ok {
		return false
	}
	return cfg.RespectStoredOrder
}
