package translator

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Signed Claude thinking blocks kept server-side for clients that cannot
// replay them (OpenAI / Responses / Gemini only receive reasoning text), plus
// a memory of every signature Anthropic issued through this gateway so a
// signature format change never drops a genuine block.
// Port of upstream open-sse/services/claudeThinkingStore.js
// (decolua/9router f62c8c04). Memory only, TTL + size bounded; never persisted.

const (
	claudeThinkingTTLMS       = int64(60 * 60 * 1000) // 1h
	claudeThinkingMaxEntries  = 1000
	claudeThinkingMaxEntryChr = 2 * 1024 * 1024
	claudeThinkingMaxTotalChr = 64 * 1024 * 1024
	claudeSeenTTLMS           = int64(12 * 60 * 60 * 1000) // 12h
	claudeSeenMax             = 50_000
)

type claudeThinkingSegment struct {
	ToolUseID string           `json:"toolUseId"`
	Blocks    []map[string]any `json:"blocks"`
}

type claudeThinkingEntry struct {
	binding   string
	segments  []claudeThinkingSegment
	size      int
	expiresAt int64
}

var (
	claudeThinkingMu       sync.Mutex
	claudeThinkingEntries  = map[string]*claudeThinkingEntry{} // toolUseId -> entry
	claudeThinkingTotalChr int
	claudeSeenSigs         = map[string]int64{} // provider + model + sha256(sig) -> expiresAt
)

// normalizeClaudeModel strips provider prefixes, "(level)"/"[1m]" suffixes and
// the -YYYYMMDD date suffix; all name the same model to Anthropic.
var claudeModelParenSuffix = regexp.MustCompile(`\s*(\([^()]*\)|\[[^\[\]]*\])\s*$`)
var claudeModelDateSuffix = regexp.MustCompile(`-\d{8}$`)

func normalizeClaudeModel(model string) string {
	if model == "" {
		return ""
	}
	parts := strings.Split(strings.TrimSpace(strings.ToLower(model)), "/")
	leaf := parts[len(parts)-1]
	leaf = claudeModelParenSuffix.ReplaceAllString(leaf, "")
	leaf = claudeModelDateSuffix.ReplaceAllString(leaf, "")
	return leaf
}

func claudeThinkingBindingKey(provider, model, connectionID string) string {
	m := normalizeClaudeModel(model)
	if provider == "" || m == "" || connectionID == "" {
		return ""
	}
	return provider + "\x00" + m + "\x00" + connectionID
}

// claudeConnectionScope is the binding id used by the request/response wiring;
// the OAuth connection when known, else the authenticated key id.
func ClaudeConnectionScope(connectionID, apiKeyID string) string {
	if connectionID != "" {
		return connectionID
	}
	if apiKeyID != "" {
		return "key:" + apiKeyID
	}
	return ""
}

func claudeBlockSize(block map[string]any) int {
	if block["type"] == "thinking" {
		thinking, _ := block["thinking"].(string)
		sig, _ := block["signature"].(string)
		return len(thinking) + len(sig)
	}
	data, _ := block["data"].(string)
	return len(data)
}

func claudeThinkingDeleteKey(key string) {
	entry, ok := claudeThinkingEntries[key]
	if !ok {
		return
	}
	delete(claudeThinkingEntries, key)
	claudeThinkingTotalChr -= entry.size
}

func claudeThinkingPrune(now int64) {
	for key, entry := range claudeThinkingEntries {
		if entry.expiresAt <= now {
			claudeThinkingDeleteKey(key)
		}
	}
	for len(claudeThinkingEntries) > claudeThinkingMaxEntries || claudeThinkingTotalChr > claudeThinkingMaxTotalChr {
		for key := range claudeThinkingEntries {
			claudeThinkingDeleteKey(key)
			break
		}
	}
	for key, expiresAt := range claudeSeenSigs {
		if expiresAt <= now || len(claudeSeenSigs) > claudeSeenMax {
			delete(claudeSeenSigs, key)
		}
	}
}

// claudeReplayableBlock returns the exact replay shape, or nil.
func claudeReplayableBlock(block map[string]any) map[string]any {
	bType, _ := block["type"].(string)
	switch bType {
	case "thinking":
		sig, _ := block["signature"].(string)
		if sig == "" {
			return nil
		}
		thinking, _ := block["thinking"].(string)
		return map[string]any{"type": "thinking", "thinking": thinking, "signature": sig}
	case "redacted_thinking":
		data, _ := block["data"].(string)
		if data == "" {
			return nil
		}
		return map[string]any{"type": "redacted_thinking", "data": data}
	}
	return nil
}

// claudeCollectSegments builds one segment per tool_use holding the signed
// blocks that preceded it. All-or-nothing (upstream collectSegments).
func claudeCollectSegments(content []any) ([]claudeThinkingSegment, int) {
	var segments []claudeThinkingSegment
	var pending []map[string]any
	size := 0
	for _, bRaw := range content {
		block, ok := bRaw.(map[string]any)
		if !ok {
			continue
		}
		bType, _ := block["type"].(string)
		if bType == "thinking" || bType == "redacted_thinking" {
			replayable := claudeReplayableBlock(block)
			if replayable == nil {
				return nil, 0
			}
			pending = append(pending, replayable)
			size += claudeBlockSize(replayable)
		} else if bType == "tool_use" {
			id, _ := block["id"].(string)
			if id == "" {
				continue
			}
			segments = append(segments, claudeThinkingSegment{ToolUseID: id, Blocks: pending})
			pending = nil
		}
	}
	if len(segments) == 0 || len(pending) > 0 || size == 0 || size > claudeThinkingMaxEntryChr {
		return nil, 0
	}
	return segments, size
}

// StoreClaudeThinking remembers the signed thinking of one assistant turn
// under each of its tool_use ids, bound to provider + model + connection.
func StoreClaudeThinking(content []any, provider, model, connectionID string) bool {
	key := claudeThinkingBindingKey(provider, model, connectionID)
	if key == "" || content == nil {
		return false
	}
	segments, size := claudeCollectSegments(content)
	if segments == nil {
		return false
	}
	now := time.Now().UnixMilli()
	claudeThinkingMu.Lock()
	defer claudeThinkingMu.Unlock()
	for _, seg := range segments {
		claudeThinkingDeleteKey(seg.ToolUseID)
		claudeThinkingEntries[seg.ToolUseID] = &claudeThinkingEntry{binding: key, segments: segments, size: size, expiresAt: now + claudeThinkingTTLMS}
		claudeThinkingTotalChr += size
	}
	claudeThinkingPrune(now)
	return true
}

// RestoreClaudeThinking returns fresh copies of the segments stored for the
// first known tool_use id, or nil when nothing is stored or the binding differs.
func RestoreClaudeThinking(toolUseIDs []string, provider, model, connectionID string) []claudeThinkingSegment {
	key := claudeThinkingBindingKey(provider, model, connectionID)
	if key == "" || len(toolUseIDs) == 0 {
		return nil
	}
	now := time.Now().UnixMilli()
	claudeThinkingMu.Lock()
	defer claudeThinkingMu.Unlock()
	claudeThinkingPrune(now)
	for _, id := range toolUseIDs {
		entry, ok := claudeThinkingEntries[id]
		if !ok {
			continue
		}
		if entry.binding != key {
			return nil
		}
		out := make([]claudeThinkingSegment, len(entry.segments))
		for i, seg := range entry.segments {
			blocks := make([]map[string]any, len(seg.Blocks))
			for j, b := range seg.Blocks {
				cp := make(map[string]any, len(b))
				for k, v := range b {
					cp[k] = v
				}
				blocks[j] = cp
			}
			out[i] = claudeThinkingSegment{ToolUseID: seg.ToolUseID, Blocks: blocks}
		}
		return out
	}
	return nil
}

// ForgetClaudeThinking drops stored turns holding any of these tool_use ids.
func ForgetClaudeThinking(toolUseIDs []string) {
	claudeThinkingMu.Lock()
	defer claudeThinkingMu.Unlock()
	doomed := map[string]bool{}
	for _, id := range toolUseIDs {
		if entry, ok := claudeThinkingEntries[id]; ok {
			for _, seg := range entry.segments {
				doomed[seg.ToolUseID] = true
			}
		}
	}
	for id := range doomed {
		claudeThinkingDeleteKey(id)
	}
}

func claudeSeenKey(provider, model, signature string) string {
	m := normalizeClaudeModel(model)
	if provider == "" || m == "" || signature == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(signature))
	return provider + "\x00" + m + "\x00" + hex.EncodeToString(sum[:])
}

// RememberClaudeSignatures records every thinking signature in an Anthropic
// response content array.
func RememberClaudeSignatures(content []any, provider, model string) {
	now := time.Now().UnixMilli()
	claudeThinkingMu.Lock()
	defer claudeThinkingMu.Unlock()
	for _, bRaw := range content {
		block, ok := bRaw.(map[string]any)
		if !ok || block["type"] != "thinking" {
			continue
		}
		sig, _ := block["signature"].(string)
		key := claudeSeenKey(provider, model, sig)
		if key == "" {
			continue
		}
		claudeSeenSigs[key] = now + claudeSeenTTLMS
	}
	claudeThinkingPrune(now)
}

// IsKnownClaudeSignature reports whether this gateway saw Anthropic issue
// signature for the same provider + model.
func IsKnownClaudeSignature(signature, provider, model string) bool {
	key := claudeSeenKey(provider, model, signature)
	if key == "" {
		return false
	}
	claudeThinkingMu.Lock()
	defer claudeThinkingMu.Unlock()
	expiresAt, ok := claudeSeenSigs[key]
	return ok && expiresAt > time.Now().UnixMilli()
}

// isKnownClaudeSignatureAny reports whether the signature was seen for any
// provider + model; used where the request context lacks provider/model.
func isKnownClaudeSignatureAny(signature string) bool {
	if signature == "" {
		return false
	}
	sum := sha256.Sum256([]byte(signature))
	suffix := hex.EncodeToString(sum[:])
	now := time.Now().UnixMilli()
	claudeThinkingMu.Lock()
	defer claudeThinkingMu.Unlock()
	for key, expiresAt := range claudeSeenSigs {
		if expiresAt > now && strings.HasSuffix(key, suffix) {
			return true
		}
	}
	return false
}

// IsKeepableClaudeSignature: a signature this gateway saw, or one that passes
// the format check. A dropped one is the signal of a new format (upstream
// isKeepableClaudeSignature, f62c8c04).
func IsKeepableClaudeSignature(signature, provider, model string) bool {
	if IsKnownClaudeSignature(signature, provider, model) {
		return true
	}
	return IsValidClaudeSignature(signature)
}

// thinkingRejectedRe matches Anthropic 400s caused by restored thinking blocks.
var thinkingRejectedRe = regexp.MustCompile(`(?i)(invalid\s+['"]?signature['"]?\s+in\s+['"]?thinking['"]?\s+block|thinking['"]?\s+or\s+['"]?redacted_thinking['"]?\s+blocks\s+in\s+the\s+latest\s+assistant\s+message\s+cannot\s+be\s+modified)`)

// claudeStoredOwner returns a tool_use id whose stored segments contain a
// block equal to block, or "".
func claudeStoredOwner(block map[string]any) string {
	replayable := claudeReplayableBlock(block)
	if replayable == nil {
		return ""
	}
	bType, _ := replayable["type"].(string)
	for toolUseID, entry := range claudeThinkingEntries {
		for _, seg := range entry.segments {
			for _, b := range seg.Blocks {
				t, _ := b["type"].(string)
				if t != bType {
					continue
				}
				if bType == "thinking" {
					if b["signature"] == replayable["signature"] {
						return toolUseID
					}
				} else if b["data"] == replayable["data"] {
					return toolUseID
				}
			}
		}
	}
	return ""
}

// BuildThinkingRecoveryBody: when Anthropic rejects a restored thinking
// block, forget it and return a copy of body without the restored blocks
// (the caller resends once). Nil when the error is not a thinking rejection
// or no restored block is present.
func BuildThinkingRecoveryBody(errorText string, body map[string]any) map[string]any {
	messages, ok := body["messages"].([]any)
	if !ok || len(messages) == 0 {
		return nil
	}
	claudeThinkingMu.Lock()
	hasEntries := len(claudeThinkingEntries) > 0
	claudeThinkingMu.Unlock()
	if !hasEntries || !thinkingRejectedRe.MatchString(errorText) {
		return nil
	}
	var owners []string
	outMessages := make([]any, 0, len(messages))
	for _, mRaw := range messages {
		msg, ok := mRaw.(map[string]any)
		if !ok || msg["role"] != "assistant" {
			outMessages = append(outMessages, mRaw)
			continue
		}
		content, ok := msg["content"].([]any)
		if !ok {
			outMessages = append(outMessages, mRaw)
			continue
		}
		claudeThinkingMu.Lock()
		var kept []any
		for _, bRaw := range content {
			block, ok := bRaw.(map[string]any)
			if !ok {
				kept = append(kept, bRaw)
				continue
			}
			bType, _ := block["type"].(string)
			if bType != "thinking" && bType != "redacted_thinking" {
				kept = append(kept, bRaw)
				continue
			}
			if owner := claudeStoredOwner(block); owner != "" {
				owners = append(owners, owner)
			} else {
				kept = append(kept, bRaw)
			}
		}
		claudeThinkingMu.Unlock()
		if len(kept) == len(content) {
			outMessages = append(outMessages, mRaw)
			continue
		}
		cp := make(map[string]any, len(msg))
		for k, v := range msg {
			cp[k] = v
		}
		cp["content"] = kept
		outMessages = append(outMessages, cp)
	}
	if len(owners) == 0 {
		return nil
	}
	ForgetClaudeThinking(owners)
	out := make(map[string]any, len(body))
	for k, v := range body {
		out[k] = v
	}
	out["messages"] = outMessages
	return out
}

// ClearClaudeThinkingStore drops everything (tests).
func ClearClaudeThinkingStore() {
	claudeThinkingMu.Lock()
	defer claudeThinkingMu.Unlock()
	claudeThinkingEntries = map[string]*claudeThinkingEntry{}
	claudeSeenSigs = map[string]int64{}
	claudeThinkingTotalChr = 0
}

// RestoreClaudeStoredThinkingBody splices stored signed thinking back in
// front of the tool_use it preceded, but only when the request has thinking
// enabled — replaying thinking into a thinking-off request is not something
// Claude emitted (upstream restoreSignedThinking, f62c8c04). Returns body
// unchanged when nothing is stored.
func RestoreClaudeStoredThinkingBody(body []byte, provider, model, connectionID string) []byte {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return body
	}
	thinking, _ := req["thinking"].(map[string]any)
	tType, _ := thinking["type"].(string)
	if tType != "enabled" && tType != "adaptive" {
		return body
	}
	messages, ok := req["messages"].([]any)
	if !ok {
		return body
	}
	changed := false
	for _, mRaw := range messages {
		msg, ok := mRaw.(map[string]any)
		if !ok || msg["role"] != "assistant" {
			continue
		}
		content, ok := msg["content"].([]any)
		if !ok || len(content) == 0 {
			continue
		}
		var toolUseIDs []string
		hasThinking := false
		for _, bRaw := range content {
			block, ok := bRaw.(map[string]any)
			if !ok {
				continue
			}
			bType, _ := block["type"].(string)
			switch bType {
			case "tool_use":
				if id, _ := block["id"].(string); id != "" {
					toolUseIDs = append(toolUseIDs, id)
				}
			case "thinking", "redacted_thinking":
				hasThinking = true
			}
		}
		if hasThinking || len(toolUseIDs) == 0 {
			continue
		}
		segments := RestoreClaudeThinking(toolUseIDs, provider, model, connectionID)
		if segments == nil {
			continue
		}
		cursor := 0
		for _, seg := range segments {
			owner := -1
			for i := cursor; i < len(content); i++ {
				block, ok := content[i].(map[string]any)
				if !ok {
					continue
				}
				if bt, _ := block["type"].(string); bt == "tool_use" {
					if id, _ := block["id"].(string); id == seg.ToolUseID {
						owner = i
						break
					}
				}
			}
			if owner < 0 || len(seg.Blocks) == 0 {
				continue
			}
			spliced := make([]any, 0, len(content)+len(seg.Blocks))
			spliced = append(spliced, content[:owner]...)
			for _, b := range seg.Blocks {
				spliced = append(spliced, b)
			}
			spliced = append(spliced, content[owner:]...)
			content = spliced
			cursor = owner + len(seg.Blocks) + 1
			changed = true
		}
		if changed {
			msg["content"] = content
		}
	}
	if !changed {
		return body
	}
	req["messages"] = messages
	if out, err := json.Marshal(req); err == nil {
		return out
	}
	return body
}

// AssembleClaudeStreamContent rebuilds the assistant content (thinking +
// tool_use only) from Anthropic SSE events (upstream assembleFromSse).
func AssembleClaudeStreamContent(sseText []byte) (model string, content []any) {
	blocks := map[int]map[string]any{}
	order := []int{}
	for _, line := range strings.Split(string(sseText), "\n") {
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(line[5:]), &ev); err != nil {
			continue
		}
		evType, _ := ev["type"].(string)
		switch evType {
		case "message_start":
			if msg, ok := ev["message"].(map[string]any); ok {
				model, _ = msg["model"].(string)
			}
		case "content_block_start":
			idx, _ := ev["index"].(float64)
			if cb, ok := ev["content_block"].(map[string]any); ok {
				blocks[int(idx)] = cb
				order = append(order, int(idx))
			}
		case "content_block_delta":
			idx, _ := ev["index"].(float64)
			block, ok := blocks[int(idx)]
			if !ok {
				continue
			}
			delta, _ := ev["delta"].(map[string]any)
			dType, _ := delta["type"].(string)
			switch dType {
			case "thinking_delta":
				d, _ := delta["thinking"].(string)
				cur, _ := block["thinking"].(string)
				block["thinking"] = cur + d
			case "signature_delta":
				d, _ := delta["signature"].(string)
				cur, _ := block["signature"].(string)
				block["signature"] = cur + d
			}
		}
	}
	for _, idx := range order {
		if b := blocks[idx]; b != nil {
			content = append(content, b)
		}
	}
	return model, content
}
