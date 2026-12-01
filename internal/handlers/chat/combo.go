package chat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
	internalproxy "9router/proxy/internal/proxy"
	"9router/proxy/internal/tokensaver"
	"9router/proxy/internal/translator"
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
// quota, not the request: 401/402/403 and 429 are in
// providers.RetryableStatusCodes, so the remaining connections of that account
// must still be tried, and a later member's 5xx must stay the answer when none
// of them can serve. Re-sending a true request-scoped 4xx to those connections
// cannot help: the request is what was rejected.
func isRequestScopedComboError(ue *upstreamError) bool {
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
	return !providers.RetryableStatusCodes[ue.StatusCode]
}

// noteRequestScoped records the pass's first request-scoped refusal when ue is
// one and none was recorded yet. The first wins: later members are a different
// provider's opinion about the same request, and a 5xx from one of them says
// nothing a client could act on.
func noteRequestScoped(slot **upstreamError, ue *upstreamError) {
	if *slot == nil && isRequestScopedComboError(ue) {
		*slot = ue
	}
}

func (h *ChatHandler) comboFallbackCombos(comboName string) []string {
	if h.Repo == nil || comboName == "" {
		return nil
	}
	settings, err := h.Repo.GetSettings()
	if err != nil || settings == nil {
		log.Warn("combo", "comboFallbackCombos GetSettings failed", "error", err)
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

// visionProviders lists providers known to support vision/image input.
var visionProviders = map[string]bool{
	"openai":      true,
	"anthropic":   true,
	"claude":      true,
	"gemini":      true,
	"antigravity": true,
	"xai":         true,
	"mistral":     true,
	"groq":        true,
	"openrouter":  true,
}

// pdfProviders lists providers known to support PDF/document input.
var pdfProviders = map[string]bool{
	"openai":      true,
	"anthropic":   true,
	"claude":      true,
	"gemini":      true,
	"antigravity": true,
}

// modelHasCapability checks if a model (from a "provider/model" entry) supports
// the given capability. Returns true when uncertain (optimistic default).
func modelHasCapability(modelEntry string, cap string) bool {
	provider := modelEntry
	if idx := strings.Index(modelEntry, "/"); idx >= 0 {
		provider = modelEntry[:idx]
	}

	return capabilityFlag(providers.GetCapabilitiesForModel(provider, modelEntry), cap)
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
	required := make(map[string]bool)

	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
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
		tier[m] = capabilityTier(m, hard, soft)
		order[i] = m
	}

	sort.SliceStable(order, func(i, j int) bool { return tier[order[i]] < tier[order[j]] })
	return order
}

// capabilityTier scores one model entry: 0 covers hard+soft, 1 covers hard
// only, 2 covers neither.
func capabilityTier(modelEntry string, hard, soft []string) int {
	caps := modelEntryCaps(modelEntry)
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

// modelEntryCaps resolves the capability block for a "provider/model" entry.
func modelEntryCaps(modelEntry string) providers.Capabilities {
	provider, model, _ := strings.Cut(modelEntry, "/")
	return providers.GetCapabilitiesForModel(provider, model)
}

// comboRespectsStoredOrder reports whether this combo asked to skip the
// rotation strategy and walk its stored model list in order. The flag lives in
// the combo's own strategy row (settings.comboStrategies[name]) so it can
// differ per combo, the same place smartPolicy and sessionSticky live.
//
// A settings read that fails is treated as "not set" rather than as an error:
// the caller is mid-request with a combo to route, and the rotation strategy
// is the behaviour every combo had before the flag existed.
func (h *ChatHandler) comboRespectsStoredOrder(comboName string) bool {
	if h.Repo == nil || comboName == "" {
		return false
	}
	settings, err := h.Repo.GetSettings()
	if err != nil || settings == nil {
		return false
	}
	cfg, ok := settings.ComboStrategies[comboName]
	if !ok {
		return false
	}
	return cfg.RespectStoredOrder
}

// NormalizeComboWeights validates and normalizes weights for the given model list.
// Missing models default to weight 1.
// Weights are clamped to [0, 1000].
// Returns nil if rawWeights is empty, all models have weight 1, or no model has weight > 0.
func NormalizeComboWeights(models []string, rawWeights map[string]int) map[string]int {
	if len(models) == 0 || len(rawWeights) == 0 {
		return nil
	}

	weights := make(map[string]int, len(models))
	hasPositive := false
	allOne := true

	for _, m := range models {
		w, ok := rawWeights[m]
		if !ok {
			w = 1
		} else {
			if w < 0 {
				w = 0
			} else if w > 1000 {
				w = 1000
			}
		}
		weights[m] = w
		if w > 0 {
			hasPositive = true
		}
		if w != 1 {
			allOne = false
		}
	}

	if !hasPositive || allOne {
		return nil
	}
	return weights
}

func (h *ChatHandler) resolveComboWeights(comboName string, explicitWeights ...map[string]int) map[string]int {
	if len(explicitWeights) > 0 && explicitWeights[0] != nil {
		return explicitWeights[0]
	}
	if comboName == "" || h.Repo == nil {
		return nil
	}

	// 1. Settings comboStrategies[comboName].weights
	if settings, err := h.Repo.GetSettings(); err == nil && settings != nil {
		if cs, ok := settings.ComboStrategies[comboName]; ok && len(cs.Weights) > 0 {
			return cs.Weights
		}
	}

	// 2. combo.Models in DB
	if combo, err := h.Repo.GetComboByName(comboName); err == nil && combo != nil {
		if weights := combo.ModelWeights(); len(weights) > 0 {
			return weights
		}
	}

	return nil
}

func advanceWeightedRotation(
	state *comboStickyState,
	models []string,
	weights map[string]int,
	stickyLimit int,
	newTurn bool,
	comboModels []string,
) []string {
	if stickyLimit <= 0 {
		stickyLimit = 1
	}

	seatPool := models
	if len(comboModels) > 0 {
		seatPool = comboModels
	}

	seats := make([]string, 0, len(seatPool))
	for _, m := range seatPool {
		if weights[m] > 0 {
			seats = append(seats, m)
		}
	}
	if len(seats) == 0 {
		out := make([]string, len(models))
		copy(out, models)
		return out
	}

	var sigBuilder strings.Builder
	for i, m := range seats {
		if i > 0 {
			sigBuilder.WriteByte('|')
		}
		sigBuilder.WriteString(m)
	}
	sigBuilder.WriteString("::")
	for i, m := range seats {
		if i > 0 {
			sigBuilder.WriteByte(',')
		}
		sigBuilder.WriteString(strconv.Itoa(weights[m]))
	}
	sig := sigBuilder.String()

	if state.Sig != sig || state.CurrentWeights == nil {
		state.Sig = sig
		state.CurrentWeights = make(map[string]int, len(seats))
		state.LastSeat = ""
		state.ConsecutiveUseCount = 0
		state.ServingRotated = nil
	}

	total := 0
	for _, m := range seats {
		total += weights[m]
	}

	var head string
	if !newTurn && state.LastSeat != "" && slices.Contains(seats, state.LastSeat) {
		if len(state.ServingRotated) > 0 {
			return slices.Clone(state.ServingRotated)
		}
		head = state.LastSeat
	} else if state.LastSeat != "" && state.ConsecutiveUseCount < stickyLimit && slices.Contains(seats, state.LastSeat) {
		head = state.LastSeat
		state.ConsecutiveUseCount++
	} else {
		for _, m := range seats {
			state.CurrentWeights[m] += weights[m]
		}
		head = seats[0]
		for _, m := range seats {
			if state.CurrentWeights[m] > state.CurrentWeights[head] {
				head = m
			}
		}
		state.CurrentWeights[head] -= total
		state.LastSeat = head
		state.ConsecutiveUseCount = 1
	}

	rotated := orderSeatsByWeights(models, weights, state.CurrentWeights, head)
	state.ServingRotated = rotated
	return rotated
}

func orderSeatsByWeights(models []string, weights map[string]int, currentWeights map[string]int, head string) []string {
	score := func(m string) int {
		return currentWeights[m] + weights[m]
	}

	modelIndex := make(map[string]int, len(models))
	for i, m := range models {
		modelIndex[m] = i
	}

	var ranked []string
	var excluded []string
	for _, m := range models {
		if weights[m] > 0 {
			ranked = append(ranked, m)
		} else {
			excluded = append(excluded, m)
		}
	}

	sort.SliceStable(ranked, func(i, j int) bool {
		a, b := ranked[i], ranked[j]
		if a == head {
			return true
		}
		if b == head {
			return false
		}
		scoreA := score(a)
		scoreB := score(b)
		if scoreA != scoreB {
			return scoreA > scoreB
		}
		return modelIndex[a] < modelIndex[b]
	})

	result := make([]string, 0, len(models))
	result = append(result, ranked...)
	result = append(result, excluded...)
	return result
}

// ApplyComboStrategy rotates the array of models based on the selected strategy.
// Supports optional explicit weights map for weighted round-robin.
// It treats every call as a new turn (backward-compatible wrapper).
func (h *ChatHandler) ApplyComboStrategy(strategy string, models []string, comboName string, stickyLimit int, weights ...map[string]int) []string {
	var w map[string]int
	if len(weights) > 0 {
		w = weights[0]
	}
	return h.applyComboStrategy(strategy, models, comboName, stickyLimit, true, w)
}

// ApplyComboStrategyWeighted rotates models using weighted round-robin with explicit weights.
func (h *ChatHandler) ApplyComboStrategyWeighted(strategy string, models []string, comboName string, stickyLimit int, weights map[string]int) []string {
	return h.applyComboStrategy(strategy, models, comboName, stickyLimit, true, weights)
}

// applyComboStrategy is ApplyComboStrategy with turn awareness: the rotation
// index advances only on a new turn (newTurn=true), so a mid-turn tool-use
// sequence stays on the same provider/model.
func (h *ChatHandler) applyComboStrategy(strategy string, models []string, comboName string, stickyLimit int, newTurn bool, explicitWeights ...map[string]int) []string {
	return h.applyComboStrategyWithSeats(strategy, models, comboName, stickyLimit, newTurn, nil, explicitWeights...)
}

func (h *ChatHandler) applyComboStrategyWithSeats(strategy string, models []string, comboName string, stickyLimit int, newTurn bool, comboOwnModels []string, explicitWeights ...map[string]int) []string {
	return h.applyComboStrategyForConversation(strategy, models, comboName, stickyLimit, newTurn, "", comboOwnModels, explicitWeights...)
}

// conversationFingerprint identifies a conversation across its turns.
//
// The FIRST user message is the anchor: it is written once when the conversation
// starts and never changes as the history grows, whereas hashing the whole
// message list would produce a new key on every turn. Providers that bind a
// conversation to the account that opened it refuse a later turn arriving from a
// different account, so the rotation state has to be keyed by something stable
// for the conversation's life.
//
// Returns "" when the body carries no user message, which leaves the caller on
// the per-combo key rather than inventing an identity.
func conversationFingerprint(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var req struct {
		Messages []struct {
			Role    string         `json:"role"`
			Content jsontext.Value `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return ""
	}
	for _, m := range req.Messages {
		if m.Role != "user" || len(m.Content) == 0 {
			continue
		}
		sum := sha256.Sum256(m.Content)
		return hex.EncodeToString(sum[:16])
	}
	return ""
}

// applyComboStrategyForConversation is applyComboStrategyWithSeats with the
// rotation state scoped to one conversation.
//
// convKey "" keeps the per-combo behaviour the callers had before; a non-empty
// key gives each conversation its own rotation cursor, so a conversation stays
// on the seat that opened it while round-robin still spreads NEW conversations
// across seats. Without that, sticky=1 advances on every request and turn 2 of a
// conversation lands on a different account — which a provider that binds
// conversations to accounts rejects outright.
func (h *ChatHandler) applyComboStrategyForConversation(strategy string, models []string, comboName string, stickyLimit int, newTurn bool, convKey string, comboOwnModels []string, explicitWeights ...map[string]int) []string {
	if len(models) <= 1 {
		return models
	}

	switch strategy {
	case "round-robin", "roundrobin":
		if stickyLimit <= 0 {
			stickyLimit = 1
		}
		fallthrough
	case "sticky":
		if stickyLimit <= 0 {
			stickyLimit = 1
		}
		h.stickyMu.Lock()
		defer h.stickyMu.Unlock()
		if h.stickyState == nil {
			h.stickyState = make(map[string]*comboStickyState)
		}

		key := comboName
		if key == "" {
			key = "__default__"
		}
		if convKey != "" {
			key += "\x00" + convKey
		}
		state, exists := h.stickyState[key]
		if !exists {
			h.pruneComboStickyLocked()
			state = &comboStickyState{Index: 0, ConsecutiveUseCount: 0}
			h.stickyState[key] = state
		}
		state.LastUsed = time.Now()

		// A conversation-bound provider refuses a later turn arriving from a
		// different account, so the conversation's seat is PINNED rather than
		// counted: every request of this conversation reuses the seat that
		// opened it, and round-robin still spreads new conversations across
		// seats. Without this, sticky=1 advances on the next request and turn 2
		// lands on another account — which is exactly what upstream refuses.
		if convKey != "" && comboBindsConversations(models) {
			newTurn = false
		}

		resolvedWeights := h.resolveComboWeights(comboName, explicitWeights...)
		normWeights := NormalizeComboWeights(models, resolvedWeights)
		if normWeights != nil {
			return advanceWeightedRotation(state, models, normWeights, stickyLimit, newTurn, comboOwnModels)
		}

		if state.Sig != "" {
			state.Sig = ""
			state.CurrentWeights = nil
			state.LastSeat = ""
			state.ServingRotated = nil
		}

		// The model owning this turn. A new turn starts from the rotation
		// pointer; a mid-turn request reuses the model serving the turn even
		// after the pointer has advanced for the next turn.
		//
		// The pointer lives in the combo's initial configured target space, not
		// in the list this turn can serve: a seat that capability or affinity
		// filtering dropped still occupies its rotation slot, so filtering a
		// seat out for one turn no longer skips it for good.
		if len(state.Space) == 0 {
			state.Space = slices.Clone(comboOwnModels)
		}
		if len(state.Space) == 0 {
			state.Space = slices.Clone(models)
		}
		// Advance the pointer at the turn boundary, then read it: `Index` is
		// always the seat the next turn starts from.
		if !newTurn && slices.Equal(state.Models, models) && state.ServingIndex < len(models) {
			rotated := make([]string, len(models))
			for i := range models {
				rotated[i] = models[(state.ServingIndex+i)%len(models)]
			}
			return rotated
		}
		state.Models = slices.Clone(models)

		// Sticky serves the scheduled seat for stickyLimit turns, then
		// advances. True round-robin (stickyLimit<=1) advances every turn.
		if newTurn {
			state.ConsecutiveUseCount++
			if state.ConsecutiveUseCount > stickyLimit {
				state.Index = (state.Index + 1) % len(state.Space)
				state.ConsecutiveUseCount = 1
			}
		}
		scheduled := state.Index % len(state.Space)

		// Map the scheduled seat onto this turn's list: the seat itself, or the
		// first seat after it when a filter dropped it.
		servingIndex := slices.Index(models, state.Space[scheduled])
		if servingIndex < 0 {
			for at := scheduled + 1; servingIndex < 0 && at < scheduled+len(state.Space); at++ {
				servingIndex = slices.Index(models, state.Space[at%len(state.Space)])
			}
		}
		if servingIndex < 0 {
			servingIndex = 0
		}
		state.ServingIndex = servingIndex

		rotated := make([]string, len(models))
		for i := range models {
			rotated[i] = models[(servingIndex+i)%len(models)]
		}

		return rotated
	case "cascade":
		// Escalation is the combo loop's own failure path; cascade's job is
		// only to start that walk at the cheapest member. See
		// OrderModelsByCascade.
		return OrderModelsByCascade(models)
	case "lkgp":
		// Last-known-good: the member that led the previous order tries first.
		return h.orderLkgp(orderStateKey(comboName, convKey), models)
	case "least-used":
		// Spread the chain: the least scheduled member leads.
		return h.orderLeastUsed(orderStateKey(comboName, convKey), models)
	case "random":
		return orderRandom(models)
	case "strict-random":
		// Deal from a shuffled deck: every member leads once before repeats.
		return h.orderStrictRandom(orderStateKey(comboName, convKey), models)
	case "capacity":
		fallthrough
	default:
		out := make([]string, len(models))
		copy(out, models)
		return out
	}
}

// keysString returns a comma-separated list of map keys.
func keysString(m map[string]bool) string {
	return strings.Join(slices.Sorted(maps.Keys(m)), ",")
}

// upstreamErrorBody renders the terminal error a combo answers with when no
// member could serve the turn.
//
// The message is encoded by json.Marshal, never interpolated into a template:
// an upstream failure routinely carries characters that are illegal raw inside
// a JSON string — a URL that failed to parse embeds itself in quotes, a Windows
// path carries backslashes — and a format string emits them verbatim. The
// result is a body no client can parse: the first quote in the error text
// closes the string early and the following backslash becomes a bare token,
// which is what a JavaScript client reports as
// `JSON Parse error: Unrecognized token '\'`.
func upstreamErrorBody(message string) []byte {
	body, err := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    "upstream_error",
			"code":    http.StatusBadGateway,
		},
	})
	if err != nil {
		return []byte(`{"error":{"message":"upstream error","type":"upstream_error","code":502}}`)
	}
	return body
}

// comboLastTried tracks the index of the last entry a pass over models can
// still send a request for. The loop skips entries that do not resolve, a
// provider whose model is locked, and a provider whose every connection is
// excluded, cooling down or parked — none of which is knowable from
// len(models)-1. Keying the per-candidate timeout and the zero-content probe to
// that index cut off the one remaining attempt whenever the stored tail was
// skipped (#776).
//
// The answer also changes while the pass runs: a retryable failure locks a
// connection and adds it to excludeIDs, so an entry that was sendable when the
// pass started may be unreachable by the time the loop reaches it. Erring late
// is the failure — it arms the timer on the entry that really is last — so the
// index is recomputed whenever the exclusion set grows rather than once before
// the loop.
type comboLastTried struct {
	h      *ChatHandler
	ctx    context.Context
	models []string
	seen   []string
	idx    int
	valid  bool
}

// newComboLastTried returns a tracker for one pass over models. The ctx is
// the request's, so the sendable walk shares its connection-list memo.
func newComboLastTried(ctx context.Context, h *ChatHandler, models []string) *comboLastTried {
	return &comboLastTried{h: h, ctx: ctx, models: models, idx: -1}
}

// index reports the last sendable entry for the pass's current exclusions,
// recomputing only when they have changed since the last call.
func (t *comboLastTried) index(excludeIDs []string) int {
	if t.valid && slices.Equal(t.seen, excludeIDs) {
		return t.idx
	}
	t.seen = slices.Clone(excludeIDs)
	t.idx = t.lastSendableComboIndex(t.seen)
	t.valid = true
	return t.idx
}

// lastSendableComboIndex returns the index of the last entry a request could
// still be sent for under excludeIDs, or -1 when none can be.
func (t *comboLastTried) lastSendableComboIndex(excludeIDs []string) int {
	cache := make(map[string][]*models.ProviderConnection, len(t.models))
	for i := len(t.models) - 1; i >= 0; i-- {
		modelInfo := t.h.resolveModelEntry(t.ctx, t.models[i])
		if modelInfo == nil {
			continue
		}
		if t.h.comboEntrySendable(t.ctx, modelInfo, excludeIDs, cache) {
			return i
		}
	}
	return -1
}

// comboEntrySendable reports whether a pass could still send a request for one
// combo entry under excludeIDs. It mirrors the three skips the loop performs
// before forwarding: a provider with no active connection, a provider whose
// model is locked, and a provider whose every connection is excluded or
// cooling down. A provider that needs no credentials is always sendable, the
// same way the loop synthesizes its connection instead of selecting one.
//
// The connection query is memoised per pass: the predicate runs for every entry
// on every exclusion change, and re-querying a provider's rows each time would
// put the database back in the hot loop this tracker exists to keep it out of.
func (h *ChatHandler) comboEntrySendable(ctx context.Context, modelInfo *ModelInfo, excludeIDs []string, cache map[string][]*models.ProviderConnection) bool {
	if cfg, ok := providers.KnownProviders[modelInfo.Provider]; ok && (cfg.NoAuth || cfg.DefaultAPIKey != "") {
		return true
	}
	if h.Repo == nil {
		return true
	}
	conns, ok := cache[modelInfo.Provider]
	if !ok {
		var err error
		conns, err = h.Repo.ProviderConnectionsForRequest(ctx, modelInfo.Provider, true)
		if err != nil {
			// An unreadable table is not evidence that the entry cannot run:
			// let the loop find out, which keeps this predicate from turning a
			// transient database error into a shorter combo.
			conns = nil
		}
		if len(conns) == 0 {
			if fallbackProvider, has := CredentialFallbacks[modelInfo.Provider]; has {
				conns, _ = h.Repo.ProviderConnectionsForRequest(ctx, fallbackProvider, true)
			}
		}
		cache[modelInfo.Provider] = conns
	}
	if len(conns) == 0 {
		// No connection at all: the loop's getBestConnectionWithContext fails
		// and it moves on, so this entry cannot be the last one tried.
		return false
	}
	excluded := make(map[string]bool, len(excludeIDs))
	for _, id := range excludeIDs {
		excluded[id] = true
	}
	now := time.Now()
	for _, c := range conns {
		if c == nil || excluded[c.ID] {
			continue
		}
		if h.connectionModelBlocked(c, modelInfo.Provider, modelInfo.Model) {
			continue
		}
		// A reauth park or an account ban is never bypassed, even flagged.
		if _, binding := bindingParkBlocked(c, now); binding {
			continue
		}
		if until, ok := accountParkBlocked(c, now); ok && until.After(now) {
			continue
		}
		return true
	}
	return false
}

// handleComboFallback iterates through combo model entries, trying each one.
// Auto-capability-switch: floats vision/pdf-capable models to the front.
// adapterModels holds the capacity-adapter entries injected for this request;
// their history is trimmed to their context window before forwarding.
func (h *ChatHandler) handleComboFallback(ctx context.Context, w http.ResponseWriter, body []byte, comboModels []string, strategy string, isStream bool, translateResponse bool, comboName string, stickyLimit int, adapterModels ...string) {
	if FallbackAttemptRecorderFrom(ctx) == nil {
		ctx = WithFallbackAttemptRecorder(ctx, NewFallbackAttemptRecorder())
	}
	// Inject the combo's own custom system prompt before any model attempt, so
	// every member of the combo carries the same operator instructions. When
	// set, the global system prompt prefix/suffix is skipped for this request
	// (the combo prompt replaces it, it does not stack on top).
	// handleComboFallback serves /v1/chat/completions, so the body is OpenAI
	// format: inject into messages[] with claudeNative=false.
	if h.Repo != nil && comboName != "" {
		if combo, err := h.Repo.GetComboByName(comboName); err == nil && combo != nil && combo.CustomPrompt != "" {
			if next, did := tokensaver.InjectPrefixSystemPrompt(body, combo.CustomPrompt, false); did {
				body = next
				ctx = WithComboCustomPrompt(ctx)
			}
		}
	}
	cw := newCommittedResponseWriter(w)
	cw.stream = isStream
	cw.responsesClient = translator.IsResponsesClient(ctx)
	h.handleComboFallbackWithVisited(ctx, cw, body, comboModels, strategy, isStream, translateResponse, comboName, stickyLimit, nil, true, adapterModels...)
}

func (h *ChatHandler) handleComboFallbackWithVisited(ctx context.Context, cw *committedResponseWriter, body []byte, comboModels []string, strategy string, isStream bool, translateResponse bool, comboName string, stickyLimit int, visited map[string]bool, isRoot bool, adapterModels ...string) {
	var lastErr *upstreamError
	// firstRequestScoped is the first member failure that names the request
	// rather than the account. When every member refuses, that refusal is the
	// one the client can act on (#5057).
	var firstRequestScoped *upstreamError
	// noReplay ends the turn after a custom JSON business attempt, whose
	// operation must never be repeated against another connection or model.
	var noReplay bool
	// inbandError records that the current candidate committed a
	// provider-injected in-band error frame. The chain must stop: no failover
	// to subsequent models, no retry pass.
	var inbandError bool
	var retry passRetry
	responseTimeout, timeoutGrace := h.comboTimeoutPolicy(comboName)
	modelTimedOut := false
	// Connections that failed with a retryable status this request; remaining
	// combo models must not re-select them (same account = same 429 quota).
	var excludeIDs []string

	var settings, _ = h.Repo.GetSettings()

	var models []string
	comboModels, adapterModels = h.filterAvailableComboModels(ctx, comboModels, adapterModels)
	if len(comboModels) == 0 {
		lastErr = allComboModelsUnavailableError()
	} else {
		// 1. Apply combo rotation strategy first. The smart strategy orders the
		// models itself (System One evaluation + session stickiness) and carries
		// its routing state on the context for the failure loop below.
		//
		// RespectStoredOrder skips the rotation and walks the stored list as-is,
		// so the order the operator arranged in the editor is the fallback chain.
		// The smart, tokenmaxxing, expiry-first, and cascade strategies are
		// exempt: they compute dynamic ranking (by task suitability, quota
		// allowance, quota deadline, and unit price respectively), so honoring
		// stored order would defeat the evaluation they exist to perform.
		if strategy == "smart" {
			ctx, models = h.applySmartRouting(ctx, body, comboModels, comboName)
		} else if strategy == "tokenmaxxing" {
			models = h.applyTokenmaxxingRouting(ctx, comboModels)
		} else if strategy == "expiry-first" {
			models = h.applyExpiryFirstRouting(ctx, comboModels)
		} else if strategy == "cascade" {
			models = OrderModelsByCascade(comboModels)
		} else if h.comboRespectsStoredOrder(comboName) {
			models = slices.Clone(comboModels)
		} else {
			var comboOwn []string
			if len(adapterModels) > 0 && len(comboModels) >= len(adapterModels) {
				comboOwn = comboModels[len(adapterModels):]
			}
			models = h.applyComboStrategyForConversation(strategy, comboModels, comboName, stickyLimit, detectNewTurn(body), conversationFingerprint(body), comboOwn)
		}

		// 2. Auto-capability-switch: float models that satisfy the request's required capabilities to the front.
		// This ensures that if the rotated model lacks required capabilities (e.g., vision), a capable model overrides it.
		if required := DetectRequiredCapabilities(body); len(required) > 0 && len(models) > 0 {
			reordered := ReorderByCapabilities(models, required)
			if len(reordered) > 0 && reordered[0] != models[0] {
				log.Info("combo", "auto-switch", "caps", keysString(required), "model", reordered[0])
			}
			models = reordered
		}
		// A model that recently timed out sits out its grace period.
		models = h.withoutBenchedModels(comboName, models, timeoutGrace)
		// A request-level provider.order outranks every ranking above: the
		// strategies reorder by their own logic (smart evaluation, cascade
		// price, rotation), so the client's steer is reapplied last. Its
		// first choice is tried first; everything else keeps the strategy's
		// relative order behind it.
		if prefs := providerPreferencesFromContext(ctx); prefs.active() {
			prefixToNode, _ := h.nodePrefixToIDMap()
			models = prefs.reorder(models, prefixToNode, h.providerSortMetrics(prefs.Sort))
		}
	}

	// If every model fails, retry the whole pass once after a bounded
	// Retry-After wait so a transient provider blip doesn't surface as a hard
	// 429 to the client.
	for attempt := 0; attempt < 2 && len(models) > 0; attempt++ {
		if attempt > 0 {
			wait := retry.wait()
			if wait == 0 {
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			// Fresh pass: re-allow connections locked by the previous attempt
			// (their cooldown has elapsed) and clear the error state.
			lastErr = nil
			firstRequestScoped = nil
			retry.reset()
			excludeIDs = nil
		}

		// The entry tried last is the last one this pass can actually send a
		// request for, not the last one stored: unresolved entries, a
		// model-locked provider and a provider with nothing left to dial are
		// all skipped before anything is forwarded. The tracker recomputes
		// when this pass excludes another connection, so a member that the
		// pass itself takes out of reach stops counting as the last one.
		lastTried := newComboLastTried(ctx, h, models)

		for i, entry := range models {
			modelInfo := h.resolveModelEntry(ctx, entry)
			if modelInfo == nil {
				continue
			}
			isLastModel := i == lastTried.index(excludeIDs)

			// Skip unavailable (model-locked) providers
			if !h.Repo.ProviderAvailableForRequest(ctx, modelInfo.Provider, modelInfo.Model) {
				log.Warn("combo", "skip unhealthy", "provider", modelInfo.Provider, "model", modelInfo.Model)
				if lastErr == nil {
					lastErr = &upstreamError{StatusCode: http.StatusTooManyRequests, Body: []byte(`{"error":{"message":"all connections for this provider are rate-limited","type":"rate_limit_error","code":429}}`)}
				}
				continue
			}

			candidateCtx := ctx
			var seatBudgetMs int
			if settings != nil {
				seatBudgetMs = settings.SeatAttemptBudgetMs
				if settings.ProviderOverrides != nil {
					if ov, ok := settings.ProviderOverrides[modelInfo.Provider]; ok && ov.SeatBudgetMs > 0 {
						seatBudgetMs = ov.SeatBudgetMs
					}
				}
			}
			if seatBudgetMs > 0 {
				candidateCtx = internalproxy.WithSeatBudget(candidateCtx, seatBudgetMs)
			}
			candidateWriter := http.ResponseWriter(cw)
			// The candidate tried last keeps the global deadline: the response
			// timeout only advances a combo, it never makes one fail sooner
			// than it would without the setting (#744).
			var timeoutGate *comboResponseTimeout
			if responseTimeout > 0 && !isLastModel {
				timeoutGate = newComboResponseTimeout(ctx, cw, responseTimeout)
				defer timeoutGate.finish()
				candidateCtx, candidateWriter = timeoutGate.ctx, timeoutGate
			}
			var entrySuccess bool
			// Connections this entry already sent the request to. A failure
			// that does not lock the account (a 400, a 500, a busy endpoint)
			// left it selectable, so without this the next connection attempt
			// picked the same account and resent the same request.
			var tried []string
			// memberCap bounds the failed accounts this entry may spend before
			// the combo moves on; 0 keeps the exhaustive ten-connection walk.
			memberCap := db.ComboMemberAttemptCapFor(settings, modelInfo.Provider)
			// Try up to 10 connections for this model entry
			for connAttempt := 0; connAttempt < 10; connAttempt++ {
				// The cap counts failed accounts, not iterations: a connection
				// skipped as locked or unavailable costs no attempt, so only
				// `tried` is compared against it. Breaking here leaves the
				// entry to the next combo member, which is the whole point of
				// the setting.
				if memberCap > 0 && len(tried) >= memberCap {
					log.Warn("combo", "member attempt cap reached, next member",
						"provider", modelInfo.Provider, "model", modelInfo.Model,
						"failed", len(tried), "cap", memberCap)
					break
				}
				var connID string
				var picked *ProviderConnection
				var connData *ConnectionData
				isKnownNoAuth := false
				if cfg, ok := providers.KnownProviders[modelInfo.Provider]; ok && (cfg.NoAuth || cfg.DefaultAPIKey != "") {
					isKnownNoAuth = true
					connData = &ConnectionData{
						APIKey:      cfg.DefaultAPIKey,
						Provider:    modelInfo.Provider,
						ProxyPoolID: h.ResolveProviderProxyPoolID(modelInfo.Provider),
					}
				} else {
					var cData *ConnectionData
					var err error
					picked, cData, err = h.getBestConnectionWithContext(candidateCtx, modelInfo.Provider, modelInfo.ConnectionID, entryExcludes(excludeIDs, tried), modelInfo.Model)
					if err != nil {
						// A node the gateway refuses on purpose — expired contract,
						// spent lifetime quota — must reach the client as that
						// refusal rather than as an anonymous "all combo models
						// failed": an operator can act on the first and not on the
						// second.
						if refusal, blocked := providerLimitRefusal(err); blocked {
							log.Info("combo", "provider node unusable, next candidate",
								"provider", modelInfo.Provider, "model", modelInfo.Model, "axis", refusal.Axis)
							var refusedErr *upstreamError
							errors.As(err, &refusedErr)
							if refusedErr != nil {
								lastErr = refusedErr
							}
						}
						break
					}
					connID = picked.ID
					connData = cData
				}
				// Skip a connection that is already locked for this model.
				// picked.Data is already in memory — the repo call re-fetched
				// and re-parsed the same row per connection attempt.
				// ignoreRateLimit lifts the lock: the operator chose to ride
				// out rate-limit windows on this connection instead of
				// skipping them (recordModelCooldown still writes the lock,
				// and the dashboard badge keeps showing it).
				if picked != nil {
					lockKey := canonicalLockModel(modelInfo.Provider, modelInfo.Model)
					locked := db.ConnectionModelLockedData(picked.Data, lockKey)
					if !locked && lockKey != modelInfo.Model {
						locked = db.ConnectionModelLockedData(picked.Data, modelInfo.Model)
					}
					if locked && !ignoresRateLimit(picked) {
						log.Warn("combo", "skip locked connection", "provider", modelInfo.Provider, "model", modelInfo.Model, "lockKey", lockKey, "conn", picked.ID)
						excludeIDs = append(excludeIDs, picked.ID)
						continue
					}
				}

				var upstreamBody map[string]any
				upstreamBodyJSON := adapterTrimmedBody(body, entry, adapterModels)

				if err := json.Unmarshal(upstreamBodyJSON, &upstreamBody); err != nil {
					handlerutil.WriteJSONError(cw, http.StatusBadRequest, "failed to parse request body")
					return
				}
				upstreamBody["model"] = h.wireModelForNode(modelInfo.Provider, modelInfo.Model)
				repairToolCallIDsInMap(upstreamBody)
				candidateCtx = h.applyJailbreak(candidateCtx, upstreamBody, comboName, jailbreakLegIDs(modelInfo.Provider, modelInfo.Model)...)
				upstreamJSON, err := json.Marshal(upstreamBody, json.Deterministic(true))
				if err != nil {
					break
				}

				var fwdErr error
				fwdCtx := candidateCtx
				targetWriter := candidateWriter
				var streamPeeker *internalproxy.StreamContentPeeker
				customJSON := isCustomJSONConn(connData)
				// The response timeout advances a combo to the next member,
				// which for a business endpoint would replay its operation.
				// Its member runs to completion instead; a gate that already
				// fired leaves the request unsent and falls back as usual.
				if customJSON && timeoutGate != nil {
					timeoutGate.disarm()
				}
				// A custom JSON answer is final even when empty, so it is served
				// like the last member's rather than probed for a fallback that
				// would replay the business request.
				if !isStream {
					fwdCtx = internalproxy.WithZeroContentProbe(candidateCtx, !isLastModel && !customJSON)
				} else if !isLastModel && !customJSON {
					streamPeeker = internalproxy.NewStreamContentPeeker(candidateWriter)
					targetWriter = streamPeeker
				}
				attemptStart := time.Now()
				if modelInfo.Provider == "mimo-free" {
					comboMetrics := &streamMetrics{}
					upstreamJSON = clampMimoFreeReasoning(upstreamJSON, modelInfo.Model)
					fwdErr = h.MimoFreeChat(fwdCtx, targetWriter, upstreamJSON, isStream, comboMetrics)
				} else {
					comboParams := forwardRequestParams{
						Ctx: fwdCtx, W: targetWriter, Provider: modelInfo.Provider, Model: modelInfo.Model,
						RequestedModel: comboName, ComboName: comboName, Attempts: attemptCount(ctx),
						ConnectionID: connID, ConnName: connObjName(picked), ConnEmail: connObjEmail(picked),
						ConnData: connData, Body: upstreamJSON,
						IsStream: isStream, TranslateResponse: translateResponse,
						Endpoint: forwardEndpoint(ctx, "/v1/chat/completions"),
					}
					fwdErr = h.tryForwardWithConnection(comboParams)
					if fwdErr != nil && (timeoutGate == nil || !timeoutGate.timedOut()) {
						fwdErr = h.walkPoolOnFreeTierRefusalFor(comboParams, connID, connObjName(picked), connObjEmail(picked), fwdErr)
					}
				}
				if timeoutGate != nil && timeoutGate.timedOut() && ctx.Err() == nil {
					fwdErr = context.DeadlineExceeded
				}
				if streamPeeker != nil {
					if finishErr := streamPeeker.Finish(); finishErr != nil {
						if fwdErr == nil || errors.Is(finishErr, internalproxy.ErrStreamingInbandError) {
							fwdErr = finishErr
						}
					}
				}
				RecordAttemptFromContext(ctx, connID, connObjName(picked), modelInfo.Provider, modelInfo.Model, 0, fwdErr, time.Since(attemptStart).Milliseconds())
				if fwdErr != nil && connID != "" {
					tried = append(tried, connID)
				}

				if fwdErr != nil {
					if timeoutGate != nil && timeoutGate.timedOut() && ctx.Err() == nil {
						log.Warn("combo", "model response timeout, falling back to next model", "provider", modelInfo.Provider, "model", modelInfo.Model)
						lastErr = comboTimeoutError()
						break
					}
					if errors.Is(fwdErr, internalproxy.ErrStreamingInbandError) {
						// A provider-injected in-band error is an explicit
						// failure signal. The peeker already committed the
						// error frame to the client, so stop the chain and
						// do not fail over to the next combo member.
						log.Warn("combo", "in-band upstream error, stopping chain, no failover",
							"provider", modelInfo.Provider, "model", modelInfo.Model, "conn", connID)
						var ue *upstreamError
						if !errors.As(fwdErr, &ue) {
							ue = &upstreamError{
								StatusCode: http.StatusBadGateway,
								Body:       upstreamErrorBody(fwdErr.Error()),
							}
						}
						h.recordModelCooldown(ctx, modelInfo.Provider, modelInfo.Model, connID, ue)
						if providers.RetryableStatusCodes[ue.StatusCode] {
							h.comboLockRetryable(ctx, &excludeIDs, connID, modelInfo.Provider, modelInfo.Model, ue)
						}
						retry.note(ue)
						lastErr = ue
						inbandError = true
						break
					}
					if errors.Is(fwdErr, internalproxy.ErrStreamingZeroContent) {
						log.Warn("combo", "streaming zero content, falling back to next model", "provider", modelInfo.Provider, "model", modelInfo.Model)
						lastErr = &upstreamError{StatusCode: http.StatusOK, Body: []byte(`{"error":{"message":"streaming zero content"}}`)}
						break
					}
					var zcErr *internalproxy.ZeroContentError
					if errors.As(fwdErr, &zcErr) {
						log.Warn("combo", "zero usable content, falling back to next model", "provider", modelInfo.Provider, "model", modelInfo.Model)
						lastErr = &upstreamError{StatusCode: http.StatusOK, Body: zcErr.Body}
						break
					}
					if ctx.Err() != nil {
						// The gateway's own bound expiring is a 504, not a 499:
						// the client is still there and needs to know the cut
						// was policy, not a hangup.
						if isRequestDeadline(ctx) && errors.Is(ctx.Err(), context.DeadlineExceeded) {
							// Local: the account was never exercised, so the 504
							// must not cool it (see the same branch in fallback.go).
							lastErr = &upstreamError{StatusCode: http.StatusGatewayTimeout, Body: requestDeadlineBody(), Local: true}
							break
						}
						lastErr = &upstreamError{StatusCode: StatusClientClosedRequest, Body: []byte(clientClosedBody)}
						break
					}
					if isGuardrailBlock(fwdErr) {
						// A policy refusal is final: every other connection and
						// model in the combo would receive the same prompt and
						// answer with the same refused content, so continuing
						// would spread it across every provider the combo names.
						log.Warn("combo", "guardrail block, stopping turn", "provider", modelInfo.Provider, "conn", connID)
						var ue *upstreamError
						errors.As(fwdErr, &ue)
						lastErr = ue
						break
					}
					if _, refused := providerLimitRefusal(fwdErr); customJSON && !refused {
						log.Warn("combo", "custom JSON attempt failed, not replaying", "provider", modelInfo.Provider, "conn", connID)
						lastErr = customJSONTerminalError(fwdErr)
						noReplay = true
						break
					}
					if attempt, refused := providerLimitRefusal(fwdErr); refused {
						// A provider at its own capacity is neither an account
						// fault nor a bad model: cooling the connection down
						// would park a healthy account, and the next candidate
						// may be free. Keep the refusal as the terminal error for
						// when none is left.
						log.Info("combo", "provider limit, next candidate",
							"provider", modelInfo.Provider, "model", modelInfo.Model,
							"axis", attempt.Axis, "conn", connID)
						var refusedErr *upstreamError
						errors.As(fwdErr, &refusedErr)
						if refusedErr != nil {
							lastErr = refusedErr
						}
						if isKnownNoAuth {
							break
						}
						continue
					}
					var ue *upstreamError
					if errors.As(fwdErr, &ue) {
						// A 410 naming a dead model is a routing fact, not an account
						// fault: every connection to this provider answers the same
						// way. Record it, then leave this entry for the next combo
						// model (#179).
						//
						// The connection is deliberately NOT added to excludeIDs:
						// that list spans the whole pass, so excluding it here would
						// starve every later entry on a single-account provider —
						// exactly the case the failover exists to rescue. The model
						// lock recordModelDeprecation writes is per provider/model,
						// which is the scope that actually matters.
						if providers.IsModelDeprecation(ue.StatusCode, ue.Body) {
							h.recordModelDeprecation(ctx, modelInfo.Provider, modelInfo.Model, connID, ue)
							retry.note(ue)
							lastErr = ue
							break
						}
						// A model-level fault that is not a permanent
						// deprecation (404, model-scoped 429, or gateway
						// fault 500-504) earns a transient cooldown badge.
						// One cooldown per business request per model —
						// deduped by the TTL cache inside
						// recordModelCooldown.
						h.recordModelCooldown(ctx, modelInfo.Provider, modelInfo.Model, connID, ue)
						// A prompt that does not fit this model fails the same
						// way on every connection to it, so advancing to the
						// next combo member is the only move that can succeed
						// (#338). Breaking here also skips
						// comboLockRetryable: the account is fine, and cooling
						// it down would take a healthy connection out of the
						// rotation.
						if providers.IsModelFitError(ue.StatusCode, ue.Body) {
							log.Info("combo", "model too small for request, next member",
								"provider", modelInfo.Provider, "model", modelInfo.Model)
							retry.note(ue)
							lastErr = ue
							break
						}
						// A 4xx outside 429 rejects the request itself, so the
						// account's other connections answer the same way:
						// advance to the next combo member instead of re-sending
						// here, and keep the first such refusal as the terminal
						// error — it is the only one that names what to change.
						if isRequestScopedComboError(ue) {
							noteRequestScoped(&firstRequestScoped, ue)
							log.Info("combo", "request-scoped rejection, next member",
								"status", ue.StatusCode, "provider", modelInfo.Provider, "model", modelInfo.Model)
							retry.note(ue)
							lastErr = ue
							break
						}
						if providers.RetryableStatusCodes[ue.StatusCode] {
							h.comboLockRetryable(ctx, &excludeIDs, connID, modelInfo.Provider, modelInfo.Model, ue)
						}
						if ue.StatusCode == http.StatusServiceUnavailable || ue.StatusCode == http.StatusBadGateway || ue.StatusCode == http.StatusGatewayTimeout {
							// In combo loops, fail over immediately to the next connection/model without blocking the client turn
							log.Info("combo", "transient failover skip", "status", ue.StatusCode, "provider", modelInfo.Provider, "conn", connID)
						}
						retry.note(ue)
						lastErr = ue
						if isKnownNoAuth {
							break
						}
						continue
					}
					lastErr = &upstreamError{StatusCode: http.StatusBadGateway, Body: upstreamErrorBody(fmt.Sprintf("upstream error: %v", fwdErr))}
					if isKnownNoAuth {
						break
					}
					continue
				}

				entrySuccess = true
				break
			}
			if timeoutGate != nil && timeoutGate.finish() && ctx.Err() == nil {
				lastErr = comboTimeoutError()
				modelTimedOut = true
				entrySuccess = false
				h.benchTimedOutModel(comboName, entry, timeoutGrace)
			}

			// A failed smart-pinned model loses its session pin, so the next
			// turn re-evaluates instead of returning to a dead model.
			if !entrySuccess {
				h.clearFailedSmartSticky(ctx, entry)
			}
			if inbandError {
				break
			}
			if entrySuccess || ctx.Err() != nil {
				return
			}
			if noReplay || isGuardrailBlock(lastErr) {
				// A policy refusal ends the whole turn, not just this entry: the
				// next model would be sent the same prompt and answer with the
				// same refused content.
				break
			}
		}
		if noReplay || isGuardrailBlock(lastErr) {
			break
		}

		// All entries failed. Retry once only if a bounded wait is available;
		// otherwise fall through to the error response below.
		if lastErr == nil || ctx.Err() != nil || attempt == 1 || modelTimedOut || inbandError {
			break
		}
	}

	if cw.IsCommitted() {
		return
	}

	if lastErr != nil && isRetryableComboError(lastErr) {
		if fallbackCombos := h.comboFallbackCombos(comboName); len(fallbackCombos) > 0 {
			if visited == nil {
				visited = make(map[string]bool)
			}
			visited[comboName] = true
			for _, fbComboName := range fallbackCombos {
				if visited[fbComboName] {
					continue
				}
				if h.Repo == nil {
					continue
				}
				combo, err := h.Repo.GetComboByName(fbComboName)
				log.Info("combo", "trying fallback combo repo result", "fbComboName", fbComboName, "err", err, "comboNil", combo == nil)
				if err != nil || combo == nil || combo.Models == "" {
					continue
				}
				fbModels := combo.ModelNames()
				if len(fbModels) == 0 {
					if err := json.Unmarshal([]byte(combo.Models), &fbModels); err != nil || len(fbModels) == 0 {
						continue
					}
				}
				flattened, err := h.flattenComboModels(ctx, fbModels)
				if err != nil || len(flattened) == 0 {
					continue
				}
				// The fallback combo's members are fresh entries that never
				// passed the request's steer, so they face the same filter
				// here — an excluded provider must not become reachable
				// through a fallback combo after the primary one failed. A
				// survivor-empty set skips this fallback rather than
				// dispatching to an excluded provider.
				if prefs := providerPreferencesFromContext(ctx); prefs.active() {
					prefixToNode, nerr := h.nodePrefixToIDMap()
					if nerr != nil {
						log.Warn("combo", "fallback combo skipped, provider preferences cannot be enforced", "combo", fbComboName, "error", nerr)
						continue
					}
					kept, ferr := prefs.filterCandidates(flattened, prefixToNode)
					if ferr != nil {
						log.Info("combo", "fallback combo excluded by provider preferences", "combo", fbComboName, "reason", ferr)
						continue
					}
					flattened = kept
				}
				strat, sticky, _ := h.resolveComboRouting(combo.Name, combo.Strategy)

				nextVisited := make(map[string]bool, len(visited)+1)
				for k, v := range visited {
					nextVisited[k] = v
				}
				nextVisited[fbComboName] = true

				if cw.IsCommitted() {
					return
				}
				clearRouteHeaders(cw)

				h.handleComboFallbackWithVisited(ctx, cw, body, flattened, strat, isStream, translateResponse, fbComboName, sticky, nextVisited, false, adapterModels...)
				if cw.IsCommitted() {
					return
				}
			}
		}
	}

	if !isRoot {
		// As a child fallback combo, do not commit terminal error to cw so the parent
		// combo can continue trying its remaining fallbackCombos.
		return
	}

	if cw.IsCommitted() {
		return
	}
	// The pass is over with nothing committed. The terminal error is the first
	// member that rejected the request itself — a 400/404/422 — and not the
	// last failure: a later member failing with a 5xx says nothing the client
	// can act on, while the 4xx names the parameter or the model to change
	// (#5057).
	terminal := firstRequestScoped
	if terminal == nil {
		terminal = lastErr
	}
	if terminal != nil {
		if cw.IsCommitted() {
			log.Error("combo", "upstream error after headers committed", "error", terminal)
			return
		}
		retry.writeError(cw, terminal)
		return
	}
	if cw.IsCommitted() {
		return
	}
	handlerutil.WriteJSONError(cw, http.StatusBadGateway, "all combo models failed: no valid entries")
}

// handleMessagesComboFallback iterates through combo models for the Claude endpoint.
// Auto-capability-switch: floats vision/pdf-capable models to the front.
// adapterModels holds the capacity-adapter entries injected for this request;
// their history is trimmed to their context window before forwarding.
func (h *ChatHandler) handleMessagesComboFallback(ctx context.Context, w http.ResponseWriter, translatedReq map[string]any, comboModels []string, strategy string, isStream bool, comboName string, stickyLimit int, adapterModels ...string) {
	if FallbackAttemptRecorderFrom(ctx) == nil {
		ctx = WithFallbackAttemptRecorder(ctx, NewFallbackAttemptRecorder())
	}
	// Inject the combo's own custom system prompt before any model attempt, so
	// every member of the combo carries the same operator instructions. When
	// set, the global system prompt prefix/suffix is skipped for this request
	// (the combo prompt replaces it, it does not stack on top).
	// Messages-endpoint bodies may be Claude-native (top-level system field)
	// or OpenAI-format (messages array), so detect from the body shape.
	claudeNative := translatedReq["system"] != nil
	if h.Repo != nil && comboName != "" {
		if combo, err := h.Repo.GetComboByName(comboName); err == nil && combo != nil && combo.CustomPrompt != "" {
			body, err := json.Marshal(translatedReq)
			if err == nil {
				if next, did := tokensaver.InjectPrefixSystemPrompt(body, combo.CustomPrompt, claudeNative); did {
					_ = json.Unmarshal(next, &translatedReq)
					ctx = WithComboCustomPrompt(ctx)
				}
			}
		}
	}
	cw := newCommittedResponseWriter(w)
	cw.stream = isStream
	cw.responsesClient = translator.IsResponsesClient(ctx)
	h.handleMessagesComboFallbackWithVisited(ctx, cw, translatedReq, comboModels, strategy, isStream, comboName, stickyLimit, nil, true, adapterModels...)
}

func (h *ChatHandler) handleMessagesComboFallbackWithVisited(ctx context.Context, cw *committedResponseWriter, translatedReq map[string]any, comboModels []string, strategy string, isStream bool, comboName string, stickyLimit int, visited map[string]bool, isRoot bool, adapterModels ...string) {
	var lastErr *upstreamError
	// firstRequestScoped is the first member failure that names the request
	// rather than the account. When every member refuses, that refusal is the
	// one the client can act on (#5057).
	var firstRequestScoped *upstreamError
	// noReplay ends the turn after a custom JSON business attempt, whose
	// operation must never be repeated against another connection or model.
	var noReplay bool
	// inbandError records that the current candidate committed a
	// provider-injected in-band error frame. The chain must stop: no failover
	// to subsequent models, no retry pass.
	var inbandError bool
	var retry passRetry
	responseTimeout, timeoutGrace := h.comboTimeoutPolicy(comboName)
	modelTimedOut := false
	// Read once per request, like the chat loop: the member attempt cap is
	// resolved per provider inside the entry loop.
	settings, _ := h.Repo.GetSettings()

	// Auto-capability-switch: convert body to JSON for detection
	bodyJSON, _ := json.Marshal(translatedReq)
	// Connections that failed with a retryable status this request; remaining
	// combo models must not re-select them (same account = same 429 quota).
	var excludeIDs []string
	var models []string
	comboModels, adapterModels = h.filterAvailableComboModels(ctx, comboModels, adapterModels)
	if len(comboModels) == 0 {
		lastErr = allComboModelsUnavailableError()
	} else {
		// smart, tokenmaxxing, expiry-first, and cascade compute dynamic rankings and override stored order.
		if strategy == "smart" {
			ctx, models = h.applySmartRouting(ctx, bodyJSON, comboModels, comboName)
		} else if strategy == "tokenmaxxing" {
			models = h.applyTokenmaxxingRouting(ctx, comboModels)
		} else if strategy == "expiry-first" {
			models = h.applyExpiryFirstRouting(ctx, comboModels)
		} else if strategy == "cascade" {
			models = OrderModelsByCascade(comboModels)
		} else if h.comboRespectsStoredOrder(comboName) {
			models = slices.Clone(comboModels)
		} else {
			var comboOwn []string
			if len(adapterModels) > 0 && len(comboModels) >= len(adapterModels) {
				comboOwn = comboModels[len(adapterModels):]
			}
			models = h.applyComboStrategyForConversation(strategy, comboModels, comboName, stickyLimit, detectNewTurn(bodyJSON), conversationFingerprint(bodyJSON), comboOwn)
		}
		if required := DetectRequiredCapabilities(bodyJSON); len(required) > 0 && len(models) > 0 {
			reordered := ReorderByCapabilities(models, required)
			models = reordered
		}
		// A model that recently timed out sits out its grace period.
		models = h.withoutBenchedModels(comboName, models, timeoutGrace)
		// A request-level provider.order outranks every ranking above: the
		// strategies reorder by their own logic (smart evaluation, cascade
		// price, rotation), so the client's steer is reapplied last. Its
		// first choice is tried first; everything else keeps the strategy's
		// relative order behind it.
		if prefs := providerPreferencesFromContext(ctx); prefs.active() {
			prefixToNode, _ := h.nodePrefixToIDMap()
			models = prefs.reorder(models, prefixToNode, h.providerSortMetrics(prefs.Sort))
		}
	}

	// If every model fails, retry the whole pass once after a bounded
	// Retry-After wait so a transient provider blip doesn't surface as a hard
	// 429 to the client.
	for attempt := 0; attempt < 2 && len(models) > 0; attempt++ {
		if attempt > 0 {
			wait := retry.wait()
			if wait == 0 {
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			// Fresh pass: re-allow connections locked by the previous attempt
			// (their cooldown has elapsed) and clear the error state.
			lastErr = nil
			firstRequestScoped = nil
			retry.reset()
			excludeIDs = nil
		}

		// See the chat loop: the entry tried last is the last one this pass
		// can actually send a request for, not the last one stored.
		lastTried := newComboLastTried(ctx, h, models)

		for i, entry := range models {
			modelInfo := h.resolveModelEntry(ctx, entry)
			if modelInfo == nil {
				continue
			}
			isLastModel := i == lastTried.index(excludeIDs)

			// Skip unavailable (model-locked) providers
			if !h.Repo.ProviderAvailableForRequest(ctx, modelInfo.Provider, modelInfo.Model) {
				log.Warn("combo", "skip unhealthy", "provider", modelInfo.Provider, "model", modelInfo.Model)
				if lastErr == nil {
					lastErr = &upstreamError{StatusCode: http.StatusTooManyRequests, Body: []byte(`{"error":{"message":"all connections for this provider are rate-limited","type":"rate_limit_error","code":429}}`)}
				}
				continue
			}

			candidateCtx := ctx
			candidateWriter := http.ResponseWriter(cw)
			// See the chat loop: the candidate tried last keeps the global deadline.
			var timeoutGate *comboResponseTimeout
			if responseTimeout > 0 && !isLastModel {
				timeoutGate = newComboResponseTimeout(ctx, cw, responseTimeout)
				defer timeoutGate.finish()
				candidateCtx, candidateWriter = timeoutGate.ctx, timeoutGate
			}

			var entrySuccess bool
			// See the chat loop: never resend this entry to a connection it
			// already tried.
			var tried []string
			// See the chat loop: the same cap, resolved from the same settings
			// row, so a business request and a chat request agree on how long a
			// member may grind its pool.
			memberCap := db.ComboMemberAttemptCapFor(settings, modelInfo.Provider)
			// Try up to 10 connections for this model entry
			for connAttempt := 0; connAttempt < 10; connAttempt++ {
				// See the chat loop: only failed accounts count toward the cap.
				if memberCap > 0 && len(tried) >= memberCap {
					log.Warn("combo", "member attempt cap reached, next member",
						"provider", modelInfo.Provider, "model", modelInfo.Model,
						"failed", len(tried), "cap", memberCap)
					break
				}
				var connID string
				var picked *ProviderConnection
				var connData *ConnectionData
				isKnownNoAuth := false
				if cfg, ok := providers.KnownProviders[modelInfo.Provider]; ok && (cfg.NoAuth || cfg.DefaultAPIKey != "") {
					isKnownNoAuth = true
					connData = &ConnectionData{
						APIKey:      cfg.DefaultAPIKey,
						Provider:    modelInfo.Provider,
						ProxyPoolID: h.ResolveProviderProxyPoolID(modelInfo.Provider),
					}
				} else {
					var cData *ConnectionData
					var err error
					picked, cData, err = h.getBestConnectionWithContext(candidateCtx, modelInfo.Provider, modelInfo.ConnectionID, entryExcludes(excludeIDs, tried), modelInfo.Model)
					if err != nil {
						if refusal, blocked := providerLimitRefusal(err); blocked {
							log.Info("combo", "provider node unusable, next candidate",
								"provider", modelInfo.Provider, "model", modelInfo.Model, "axis", refusal.Axis)
							var refusedErr *upstreamError
							errors.As(err, &refusedErr)
							if refusedErr != nil {
								lastErr = refusedErr
							}
						}
						break
					}
					connID = picked.ID
					connData = cData
				}
				// Skip a connection already locked for this model, reading the
				// blob picked already carries — same rationale as the chat loop.
				// ignoreRateLimit lifts the lock (see the chat loop's twin).
				if picked != nil {
					lockKey := canonicalLockModel(modelInfo.Provider, modelInfo.Model)
					locked := db.ConnectionModelLockedData(picked.Data, lockKey)
					if !locked && lockKey != modelInfo.Model {
						locked = db.ConnectionModelLockedData(picked.Data, modelInfo.Model)
					}
					if locked && !ignoresRateLimit(picked) {
						log.Warn("combo", "skip locked connection", "provider", modelInfo.Provider, "model", modelInfo.Model, "lockKey", lockKey, "conn", picked.ID)
						excludeIDs = append(excludeIDs, picked.ID)
						continue
					}
				}

				entryBody, err := adapterTrimmedMap(translatedReq, entry, adapterModels)
				if err != nil {
					handlerutil.WriteJSONError(cw, http.StatusBadRequest, "failed to parse request body")
					return
				}
				entryBody["model"] = h.wireModelForNode(modelInfo.Provider, modelInfo.Model)
				candidateCtx = h.applyJailbreak(candidateCtx, entryBody, comboName, jailbreakLegIDs(modelInfo.Provider, modelInfo.Model)...)

				upstreamJSON, err := json.Marshal(entryBody, json.Deterministic(true))
				if err != nil {
					break
				}

				fwdCtx := candidateCtx
				targetWriter := candidateWriter
				var streamPeeker *internalproxy.StreamContentPeeker
				customJSON := isCustomJSONConn(connData)
				// The response timeout advances a combo to the next member,
				// which for a business endpoint would replay its operation.
				// Its member runs to completion instead; a gate that already
				// fired leaves the request unsent and falls back as usual.
				if customJSON && timeoutGate != nil {
					timeoutGate.disarm()
				}
				// A custom JSON answer is final even when empty, so it is served
				// like the last member's rather than probed for a fallback that
				// would replay the business request.
				if !isStream {
					fwdCtx = internalproxy.WithZeroContentProbe(candidateCtx, !isLastModel && !customJSON)
				} else if !isLastModel && !customJSON {
					streamPeeker = internalproxy.NewStreamContentPeeker(candidateWriter)
					targetWriter = streamPeeker
				}
				var providerCfg *providers.ProviderConfig
				if cfg, err := h.getProviderConfigCtx(candidateCtx, modelInfo.Provider, nil); err == nil {
					providerCfg = cfg
				}
				upstreamClaude := modelInfo.Provider == "claude" || modelInfo.Provider == "anthropic" ||
					servesClaudeMessages(modelInfo.Provider, providerCfg) ||
					(providerCfg != nil && providerCfg.ClaudeMessagesURL != "")
				translateResp := !upstreamClaude && !translator.IsResponsesClient(ctx)

				attemptStart := time.Now()
				msgComboParams := forwardRequestParams{
					Ctx: fwdCtx, W: targetWriter, Provider: modelInfo.Provider, Model: modelInfo.Model,
					RequestedModel: comboName, ComboName: comboName, Attempts: attemptCount(ctx),
					ConnectionID: connID, ConnName: connObjName(picked), ConnEmail: connObjEmail(picked),
					ConnData: connData, Body: upstreamJSON,
					IsStream: isStream, TranslateResponse: translateResp,
					Endpoint: forwardEndpoint(ctx, "/v1/messages"),
				}
				fwdErr := h.tryForwardWithConnection(msgComboParams)
				if fwdErr != nil && (timeoutGate == nil || !timeoutGate.timedOut()) {
					fwdErr = h.walkPoolOnFreeTierRefusalFor(msgComboParams, connID, connObjName(picked), connObjEmail(picked), fwdErr)
				}
				if timeoutGate != nil && timeoutGate.timedOut() && ctx.Err() == nil {
					fwdErr = context.DeadlineExceeded
				}
				if streamPeeker != nil {
					if finishErr := streamPeeker.Finish(); finishErr != nil {
						if fwdErr == nil || errors.Is(finishErr, internalproxy.ErrStreamingInbandError) {
							fwdErr = finishErr
						}
					}
				}
				RecordAttemptFromContext(ctx, connID, connObjName(picked), modelInfo.Provider, modelInfo.Model, 0, fwdErr, time.Since(attemptStart).Milliseconds())
				if fwdErr != nil && connID != "" {
					tried = append(tried, connID)
				}

				if fwdErr != nil {
					if timeoutGate != nil && timeoutGate.timedOut() && ctx.Err() == nil {
						log.Warn("combo", "model response timeout, falling back to next model", "provider", modelInfo.Provider, "model", modelInfo.Model)
						lastErr = comboTimeoutError()
						break
					}
					if errors.Is(fwdErr, internalproxy.ErrStreamingInbandError) {
						// A provider-injected in-band error is an explicit
						// failure signal. The peeker already committed the
						// error frame to the client, so stop the chain and
						// do not fail over to the next combo member.
						log.Warn("combo", "in-band upstream error, stopping chain, no failover",
							"provider", modelInfo.Provider, "model", modelInfo.Model, "conn", connID)
						var ue *upstreamError
						if !errors.As(fwdErr, &ue) {
							ue = &upstreamError{
								StatusCode: http.StatusBadGateway,
								Body:       upstreamErrorBody(fwdErr.Error()),
							}
						}
						h.recordModelCooldown(ctx, modelInfo.Provider, modelInfo.Model, connID, ue)
						if providers.RetryableStatusCodes[ue.StatusCode] {
							h.comboLockRetryable(ctx, &excludeIDs, connID, modelInfo.Provider, modelInfo.Model, ue)
						}
						retry.note(ue)
						lastErr = ue
						inbandError = true
						break
					}
					if errors.Is(fwdErr, internalproxy.ErrStreamingZeroContent) {
						log.Warn("combo", "streaming zero content, falling back to next model", "provider", modelInfo.Provider, "model", modelInfo.Model)
						lastErr = &upstreamError{StatusCode: http.StatusOK, Body: []byte(`{"error":{"message":"streaming zero content"}}`)}
						break
					}
					var zcErr *internalproxy.ZeroContentError
					if errors.As(fwdErr, &zcErr) {
						log.Warn("combo", "zero usable content, falling back to next model", "provider", modelInfo.Provider, "model", modelInfo.Model)
						lastErr = &upstreamError{StatusCode: http.StatusOK, Body: zcErr.Body}
						break
					}
					if ctx.Err() != nil {
						// The gateway's own bound expiring is a 504, not a 499:
						// the client is still there and needs to know the cut
						// was policy, not a hangup.
						if isRequestDeadline(ctx) && errors.Is(ctx.Err(), context.DeadlineExceeded) {
							// Local: the account was never exercised, so the 504
							// must not cool it (see the same branch in fallback.go).
							lastErr = &upstreamError{StatusCode: http.StatusGatewayTimeout, Body: requestDeadlineBody(), Local: true}
							break
						}
						lastErr = &upstreamError{StatusCode: StatusClientClosedRequest, Body: []byte(clientClosedBody)}
						break
					}
					if isGuardrailBlock(fwdErr) {
						// See the chat branch above: a policy refusal stops the
						// turn instead of being replayed against the next model.
						log.Warn("combo", "guardrail block, stopping turn", "provider", modelInfo.Provider, "conn", connID)
						var blocked *upstreamError
						errors.As(fwdErr, &blocked)
						lastErr = blocked
						break
					}
					if _, refused := providerLimitRefusal(fwdErr); customJSON && !refused {
						log.Warn("combo", "custom JSON attempt failed, not replaying", "provider", modelInfo.Provider, "conn", connID)
						lastErr = customJSONTerminalError(fwdErr)
						noReplay = true
						break
					}
					if attempt, refused := providerLimitRefusal(fwdErr); refused {
						// Same contract as the OpenAI loop: the endpoint is busy,
						// so the next candidate is tried without a cooldown on an
						// account that did nothing wrong.
						log.Info("combo", "provider limit, next candidate",
							"provider", modelInfo.Provider, "model", modelInfo.Model,
							"axis", attempt.Axis, "conn", connID)
						var refusedErr *upstreamError
						errors.As(fwdErr, &refusedErr)
						if refusedErr != nil {
							lastErr = refusedErr
						}
						if isKnownNoAuth {
							break
						}
						continue
					}
					var ue *upstreamError
					if errors.As(fwdErr, &ue) {
						// Same contract as the OpenAI loop: a 410 naming a dead
						// model is a provider-wide fact, so it is recorded and
						// the next combo entry is tried (#179). The connection
						// stays out of excludeIDs — see the OpenAI loop: that
						// list spans the pass, and a single-account provider
						// would have nothing left to fail over to.
						if providers.IsModelDeprecation(ue.StatusCode, ue.Body) {
							h.recordModelDeprecation(ctx, modelInfo.Provider, modelInfo.Model, connID, ue)
							retry.note(ue)
							lastErr = ue
							break
						}
						// A model-level fault that is not a permanent
						// deprecation (404, model-scoped 429, or gateway
						// fault 500-504) earns a transient cooldown badge.
						// One cooldown per business request per model —
						// deduped by the TTL cache inside
						// recordModelCooldown.
						h.recordModelCooldown(ctx, modelInfo.Provider, modelInfo.Model, connID, ue)
						// A prompt that does not fit this model fails the same
						// way on every connection to it, so advancing to the
						// next combo member is the only move that can succeed
						// (#338). Breaking here also skips
						// comboLockRetryable: the account is fine, and cooling
						// it down would take a healthy connection out of the
						// rotation.
						if providers.IsModelFitError(ue.StatusCode, ue.Body) {
							log.Info("combo", "model too small for request, next member",
								"provider", modelInfo.Provider, "model", modelInfo.Model)
							retry.note(ue)
							lastErr = ue
							break
						}
						// Same contract as the chat loop: a 4xx outside 429
						// rejects the request itself, so the account's other
						// connections answer the same way. Advance to the next
						// combo member and keep the first such refusal as the
						// terminal error — it is the only one that names what
						// to change (#5057).
						if isRequestScopedComboError(ue) {
							noteRequestScoped(&firstRequestScoped, ue)
							log.Info("combo", "request-scoped rejection, next member",
								"status", ue.StatusCode, "provider", modelInfo.Provider, "model", modelInfo.Model)
							retry.note(ue)
							lastErr = ue
							break
						}
						if providers.RetryableStatusCodes[ue.StatusCode] {
							h.comboLockRetryable(ctx, &excludeIDs, connID, modelInfo.Provider, modelInfo.Model, ue)
						}
						if ue.StatusCode == http.StatusServiceUnavailable || ue.StatusCode == http.StatusBadGateway || ue.StatusCode == http.StatusGatewayTimeout {
							// In combo loops, fail over immediately to the next connection/model without blocking the client turn
							log.Info("combo", "transient failover skip", "status", ue.StatusCode, "provider", modelInfo.Provider, "conn", connID)
						}
						retry.note(ue)
						lastErr = ue
						if isKnownNoAuth {
							break
						}
						continue
					}
					lastErr = &upstreamError{StatusCode: http.StatusBadGateway, Body: upstreamErrorBody(fmt.Sprintf("upstream error: %v", fwdErr))}
					if isKnownNoAuth {
						break
					}
					continue
				}

				entrySuccess = true
				break
			}
			if timeoutGate != nil && timeoutGate.finish() && ctx.Err() == nil {
				lastErr = comboTimeoutError()
				modelTimedOut = true
				entrySuccess = false
				h.benchTimedOutModel(comboName, entry, timeoutGrace)
			}

			// A failed smart-pinned model loses its session pin, so the next
			// turn re-evaluates instead of returning to a dead model.
			if !entrySuccess {
				h.clearFailedSmartSticky(ctx, entry)
			}
			if inbandError {
				break
			}
			if entrySuccess || ctx.Err() != nil {
				return
			}
			if noReplay || isGuardrailBlock(lastErr) {
				// See handleComboFallback: a policy refusal ends the turn.
				break
			}
		}
		if noReplay || isGuardrailBlock(lastErr) {
			break
		}

		// All entries failed. Retry once only if a bounded wait is available;
		// otherwise fall through to the error response below.
		if lastErr == nil || ctx.Err() != nil || attempt == 1 || modelTimedOut || inbandError {
			break
		}
	}

	if cw.IsCommitted() {
		return
	}

	if lastErr != nil && isRetryableComboError(lastErr) {
		if fallbackCombos := h.comboFallbackCombos(comboName); len(fallbackCombos) > 0 {
			if visited == nil {
				visited = make(map[string]bool)
			}
			visited[comboName] = true
			for _, fbComboName := range fallbackCombos {
				if visited[fbComboName] {
					continue
				}
				if h.Repo == nil {
					continue
				}
				combo, err := h.Repo.GetComboByName(fbComboName)
				log.Info("combo", "trying fallback combo repo result", "fbComboName", fbComboName, "err", err, "comboNil", combo == nil)
				if err != nil || combo == nil || combo.Models == "" {
					continue
				}
				fbModels := combo.ModelNames()
				if len(fbModels) == 0 {
					if err := json.Unmarshal([]byte(combo.Models), &fbModels); err != nil || len(fbModels) == 0 {
						continue
					}
				}
				flattened, err := h.flattenComboModels(ctx, fbModels)
				if err != nil || len(flattened) == 0 {
					continue
				}
				// The fallback combo's members are fresh entries that never
				// passed the request's steer, so they face the same filter
				// here — an excluded provider must not become reachable
				// through a fallback combo after the primary one failed. A
				// survivor-empty set skips this fallback rather than
				// dispatching to an excluded provider.
				if prefs := providerPreferencesFromContext(ctx); prefs.active() {
					prefixToNode, nerr := h.nodePrefixToIDMap()
					if nerr != nil {
						log.Warn("combo", "fallback combo skipped, provider preferences cannot be enforced", "combo", fbComboName, "error", nerr)
						continue
					}
					kept, ferr := prefs.filterCandidates(flattened, prefixToNode)
					if ferr != nil {
						log.Info("combo", "fallback combo excluded by provider preferences", "combo", fbComboName, "reason", ferr)
						continue
					}
					flattened = kept
				}
				strat, sticky, _ := h.resolveComboRouting(combo.Name, combo.Strategy)

				nextVisited := make(map[string]bool, len(visited)+1)
				for k, v := range visited {
					nextVisited[k] = v
				}
				nextVisited[fbComboName] = true

				if cw.IsCommitted() {
					return
				}
				clearRouteHeaders(cw)

				h.handleMessagesComboFallbackWithVisited(ctx, cw, translatedReq, flattened, strat, isStream, fbComboName, sticky, nextVisited, false, adapterModels...)
				if cw.IsCommitted() {
					return
				}
			}
		}
	}

	if !isRoot {
		// As a child fallback combo, do not commit terminal error to cw so the parent
		// combo can continue trying its remaining fallbackCombos.
		return
	}

	if cw.IsCommitted() {
		return
	}
	// Same terminal rule as the chat loop: the first member that rejected the
	// request itself outranks a later member's 5xx, which names nothing the
	// client can fix (#5057).
	terminal := firstRequestScoped
	if terminal == nil {
		terminal = lastErr
	}
	if terminal != nil {
		if cw.IsCommitted() {
			log.Error("combo", "upstream error after headers committed", "error", terminal)
			return
		}
		retry.writeError(cw, terminal)
		return
	}
	if cw.IsCommitted() {
		return
	}
	handlerutil.WriteJSONError(cw, http.StatusBadGateway, "all combo models failed: no valid entries")
}

// entryExcludes returns the connections one combo entry must not select: the
// pass-wide exclusions plus the connections this entry already tried. The
// tried set stays per entry on purpose — a connection that rejected this
// model may serve the next one, and on a single-account provider excluding it
// for the whole pass would starve every later entry (see the 410 note in the
// chat loop). Clip forces a copy so excludeIDs is never written through.
func entryExcludes(excludeIDs, tried []string) []string {
	if len(tried) == 0 {
		return excludeIDs
	}
	return append(slices.Clip(excludeIDs), tried...)
}

// comboLockRetryable classifies a retryable upstream error in a combo loop and
// locks the failed connection+model so the exponential backoff persists across
// requests. The combo path iterates tryForwardWithConnection directly and used
// to skip this entirely — so a 429 never set a lock, every request re-tried all
// combo models on the same account, and Google rate-limited it forever. The
// connection is also appended to excludeIDs so the remaining combo models in
// this request skip it instead of re-hitting the same quota bucket.
// isLocalQueueRefusal reports a refusal our own admission control produced. It
// says nothing about the account or the model, so cooling either on it parks a
// healthy connection because our queue was busy.
//
// The verdict comes from UpstreamError.Local, which only admitAntigravity sets.
// Reading it out of the body would let an upstream that echoes a queue_full
// payload dodge its own cooldown.
func isLocalQueueRefusal(ue *upstreamError) bool {
	return ue != nil && ue.Local
}

func (h *ChatHandler) comboLockRetryable(ctx context.Context, excludeIDs *[]string, connID, provider, model string, ue *upstreamError) {
	if handlerutil.IsProbeContext(ctx) {
		*excludeIDs = append(*excludeIDs, connID)
		return
	}
	if connID == "" {
		return
	}
	// Same contract as the single-provider failover loop: an OpenCode free-tier
	// refusal is an egress verdict, not an account or model fault. Cooling
	// either would park a healthy account (and, for the 429 usage-limit shape,
	// hide it behind a quota it does not own), so the connection is only
	// excluded for the rest of this pass and the next combo entry is tried.
	if isOpencodeFreeTierRefusal(provider, ue) {
		*excludeIDs = append(*excludeIDs, connID)
		log.Warn("combo", "opencode free-tier refusal, not locking the account",
			"provider", provider, "model", model, "conn", connID, "status", ue.StatusCode)
		return
	}
	// Our own queue was full: exclude the connection for this pass and try the
	// next entry, but leave its cooldown and backoff alone.
	if isLocalQueueRefusal(ue) {
		*excludeIDs = append(*excludeIDs, connID)
		log.Warn("combo", "local queue full, not locking the account",
			"provider", provider, "model", model, "conn", connID)
		return
	}
	currentLevel := h.Repo.GetConnectionBackoffLevel(ctx, connID)
	cls := providers.ClassifyErrorForProvider(ue.StatusCode, extractErrorText(ue.Body), currentLevel, provider, ue.Body)
	// Upstream parity (checkFallbackError): request-scoped 4xx (400/404/405/
	// 409/422/...) must not lock the account — the bug is in the request,
	// not the credential. Only lock when ShouldFallback is set.
	if !cls.ShouldFallback || cls.CooldownMs <= 0 {
		return
	}
	cooldownSec := retryableCooldownSec(ue.StatusCode, time.Duration(cls.CooldownMs)*time.Millisecond, ue, provider)
	lockKey := canonicalLockModel(provider, model)
	// ignoreRateLimit skips the per-model locks too: on a custom endpoint a
	// model-scoped 429 is the same upstream window as an account one, and a
	// lock written here would block the next request the toggle promised to
	// keep serving. Within this request the connection is still excluded
	// below, so the turn does not re-dial the same exhausted account.
	skipParks := h.connectionIgnoresRateLimitByID(connID)
	if !skipParks {
		if err := h.Repo.LockConnectionModel(ctx, connID, lockKey, cooldownSec, cls.NewBackoffLevel); err != nil {
			log.Warn("combo", "lock failed", "conn", connID, "provider", provider, "model", lockKey, "error", err)
		}
		if lockKey != model {
			_ = h.Repo.LockConnectionModel(ctx, connID, model, cooldownSec, cls.NewBackoffLevel)
		}
	}
	// Account-scoped cooldown alongside the per-model locks, so the selector
	// can skip this account before spending a request (upstream applyErrorState).
	// Only lock if error is account-scoped, not model-scoped (e.g. 401 auth
	// issues, or a rule that declared itself model-scoped such as an NVIDIA
	// NIM degraded cluster), so unrelated models stay available.
	//
	// ignoreRateLimit keeps the park off entirely: the operator flagged this
	// connection to keep serving while rate limited, so a 429 here only
	// excludes it for the rest of this pass and the next request tries it
	// again.
	if cls.ModelScoped || isModelScopedError(ue.StatusCode, extractErrorText(ue.Body), model, ue.Body) {
		if recErr := h.Repo.RecordConnectionScopedError(ctx, connID, model, "chat", ue.StatusCode, extractErrorText(ue.Body), cls.NewBackoffLevel); recErr != nil {
			log.Warn("combo", "record connection error failed", "conn", connID, "error", recErr)
		}
	} else if skipParks {
		if recErr := h.Repo.RecordConnectionScopedError(ctx, connID, model, "chat", ue.StatusCode, extractErrorText(ue.Body), cls.NewBackoffLevel); recErr != nil {
			log.Warn("combo", "record connection error failed", "conn", connID, "error", recErr)
		}
		log.Info("combo", "ignoring rate-limit park on flagged connection",
			"provider", provider, "model", model, "conn", connID, "status", ue.StatusCode)
	} else {
		until := time.Now().UTC().Add(time.Duration(cooldownSec) * time.Second)
		if err := h.Repo.LockConnectionRateLimit(ctx, connID, until, cls.NewBackoffLevel, ue.StatusCode, extractErrorText(ue.Body)); err != nil {
			log.Warn("combo", "rate limit lock failed", "conn", connID, "error", err)
		}
	}
	*excludeIDs = append(*excludeIDs, connID)
	log.Warn("combo", "locked on retryable error", "provider", provider, "model", model, "lockKey", lockKey, "conn", connID, "status", ue.StatusCode, "cooldown_s", cooldownSec)
}

// ---- Fusion (parallel fan-out + judge synthesis) ----

// fusionResult holds a single panel model's response.
type fusionResult struct {
	model string
	body  []byte
	ok    bool
	err   error
}

// FusionTuning tunes parallel-collection behavior of combo fusion.
// Matches JS FUSION_DEFAULTS in open-sse/services/combo.js.
type FusionTuning struct {
	MinPanel           int `json:"minPanel"`
	StragglerGraceMs   int `json:"stragglerGraceMs"`
	PanelHardTimeoutMs int `json:"panelHardTimeoutMs"`
}

var fusionDefaults = FusionTuning{
	MinPanel:           2,
	StragglerGraceMs:   8000,
	PanelHardTimeoutMs: 90000,
}

// handleFusion implements combo fusion: parallel model fan-out + judge synthesis.
// Matches JS handleFusionChat in combo.js.
func (h *ChatHandler) handleFusion(ctx context.Context, w http.ResponseWriter, body []byte, comboModels []string, strategy string, isStream bool, translateResponse bool, comboName string, stickyLimit int, customJudgeModel string) {
	cw := newCommittedResponseWriter(w)
	if h.Repo != nil {
		avail := h.loadComboAvailability(ctx)
		comboModels, _ = avail.filterModels(comboModels)
		if len(comboModels) == 0 {
			handlerutil.WriteJSONError(cw, http.StatusServiceUnavailable, "all fusion combo models are currently disabled or unavailable")
			return
		}
		if customJudgeModel != "" && !avail.isEntryAvailable(customJudgeModel) {
			customJudgeModel = ""
		}
	}
	panel := h.ApplyComboStrategy(strategy, comboModels, comboName, stickyLimit)
	if len(panel) == 0 {
		handlerutil.WriteJSONError(cw, http.StatusBadRequest, "fusion combo has no models")
		return
	}
	if len(panel) == 1 {
		h.handleComboFallback(ctx, cw, body, panel, "fallback", isStream, translateResponse, comboName, stickyLimit)
		return
	}

	// Build panel body: strip tools → prose, force non-streaming
	var panelBody map[string]any
	if err := json.Unmarshal(body, &panelBody); err != nil {
		handlerutil.WriteJSONError(cw, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if msgs, ok := panelBody["messages"].([]any); ok {
		panelBody["messages"] = flattenToolHistory(msgs)
	}
	panelBody["stream"] = false
	delete(panelBody, "tools")
	delete(panelBody, "tool_choice")
	panelJSON, err := json.Marshal(panelBody)
	if err != nil {
		handlerutil.WriteJSONError(cw, http.StatusInternalServerError, "failed to marshal panel body")
		return
	}

	// Fan-out panel calls (ctx aborts stragglers the panel moves on without).
	ft := fusionDefaults
	calls := make([]func(context.Context) *fusionResult, len(panel))
	for i, entry := range panel {
		calls[i] = h.makePanelCall(panelJSON, entry, comboName)
	}

	settled := collectPanel(ctx, calls, ft)

	// Extract successful answers
	var answers []fusionAnswer
	judgeModel := panel[0] // default: first panel model
	if customJudgeModel != "" {
		judgeModel = customJudgeModel
	}
	for i, res := range settled {
		if res == nil || !res.ok {
			continue
		}
		text := extractPanelText(res.body)
		if text == "" {
			continue
		}
		answers = append(answers, fusionAnswer{model: panel[i], text: text})
	}

	// Degradation
	if len(answers) == 0 {
		handlerutil.WriteJSONError(cw, http.StatusServiceUnavailable, "all fusion panel models failed")
		return
	}
	if len(answers) == 1 {
		h.handleComboFallback(ctx, cw, body, []string{answers[0].model}, "fallback", isStream, translateResponse, comboName, stickyLimit)
		return
	}

	// Judge synthesizes final answer
	judgeBody := appendUserTurn(body, buildJudgePrompt(answers))

	var ub map[string]any
	if err := json.Unmarshal(judgeBody, &ub); err != nil {
		log.Error("fusion", "unmarshal judge body failed", "error", err)
		handlerutil.WriteJSONError(cw, http.StatusInternalServerError, "failed to parse judge request")
		return
	}
	ub["model"] = judgeModel
	ctx = h.applyJailbreak(ctx, ub, comboName, judgeModel)
	if isStream {
		ub["stream"] = true
	} else {
		delete(ub, "stream")
	}
	judgeJSON, err := json.Marshal(ub)
	if err != nil {
		log.Error("combo", "marshal judge body failed", "error", err)
		handlerutil.WriteJSONError(cw, http.StatusInternalServerError, "failed to marshal judge request")
		return
	}

	modelInfo := h.resolveModelEntry(ctx, judgeModel)
	if modelInfo == nil {
		handlerutil.WriteJSONError(cw, http.StatusBadGateway, fmt.Sprintf("unresolved judge model: %s", judgeModel))
		return
	}
	h.handleSingleModel(ctx, cw, judgeJSON, modelInfo, isStream, translateResponse)
}

// ResetComboState clears the sticky state for combos
func (h *ChatHandler) ResetComboState(comboName string) {
	h.stickyMu.Lock()
	defer h.stickyMu.Unlock()
	if h.stickyState == nil {
		h.stickyState = make(map[string]*comboStickyState)
	}
	if comboName != "" {
		delete(h.stickyState, comboName)
	} else {
		h.stickyState = make(map[string]*comboStickyState)
	}
}

// comboBindsConversations reports whether any seat of a combo is served by a
// provider that ties a conversation to the account that opened it.
//
// Registry-driven on purpose (AGENTS.md §3.B/§3.C): the capability is declared on
// the provider, never matched by a string comparison against a provider id here.
func comboBindsConversations(seats []string) bool {
	for _, seat := range seats {
		prefix, _, ok := strings.Cut(seat, "/")
		if !ok {
			continue
		}
		if providers.BindsConversations(providers.ResolveAlias(prefix)) {
			return true
		}
	}
	return false
}

// comboStickyMaxConversations bounds the conversation-keyed rotation state. The
// key is derived from a client-supplied conversation, so the map would otherwise
// grow without limit (AGENTS.md §4.G). Sits above smartMaxStickySessions because
// every conversation of every combo lands here, not one entry per session.
const comboStickyMaxConversations = 8192

// comboStickyConversationTTL drops a conversation's cursor once it goes idle.
// Long enough that a conversation paused over lunch keeps its account; short
// enough that abandoned conversations do not hold the map open.
const comboStickyConversationTTL = 6 * time.Hour

// pruneComboStickyLocked evicts idle conversation state. The caller holds
// stickyMu.
//
// A conversation's cursor is only needed while the conversation is live: once it
// has gone quiet, a returning client starting a fresh turn can safely be placed
// on any seat. Deleting the oldest quarter when still at the cap keeps the cost
// amortised instead of pruning on every request.
func (h *ChatHandler) pruneComboStickyLocked() {
	if len(h.stickyState) < comboStickyMaxConversations {
		return
	}
	now := time.Now()
	for k, v := range h.stickyState {
		if !v.LastUsed.IsZero() && now.Sub(v.LastUsed) > comboStickyConversationTTL {
			delete(h.stickyState, k)
		}
	}
	if len(h.stickyState) < comboStickyMaxConversations {
		return
	}
	type aged struct {
		key string
		at  time.Time
	}
	entries := make([]aged, 0, len(h.stickyState))
	for k, v := range h.stickyState {
		entries = append(entries, aged{k, v.LastUsed})
	}
	drop := len(entries) / 4
	for drop > 0 && len(entries) > 0 {
		oldest := 0
		for i := range entries {
			if entries[i].at.Before(entries[oldest].at) {
				oldest = i
			}
		}
		delete(h.stickyState, entries[oldest].key)
		entries = append(entries[:oldest], entries[oldest+1:]...)
		drop--
	}
}
