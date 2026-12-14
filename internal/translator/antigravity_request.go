package translator

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	json "encoding/json/v2"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// stripParenthesisedSuffix removes a trailing "(level)" from an id, if any.
func stripParenthesisedSuffix(id string) string {
	if idx := strings.Index(id, "("); idx != -1 && strings.HasSuffix(id, ")") {
		return strings.TrimSpace(id[:idx])
	}
	return id
}

// antigravityUUIDFromSeed derives a deterministic RFC-4122-style UUID (v5-like)
// from a seed string, matching the Next.js uuidFromSeed helper so trajectory and
// conversation IDs are stable per session.
func antigravityUUIDFromSeed(seed string) string {
	h := sha256.Sum256([]byte(seed))
	b := h[:16]
	b[6] = (b[6] & 0x0f) | 0x50
	b[8] = (b[8] & 0x3f) | 0x80
	hex := fmt.Sprintf("%x", b)
	return fmt.Sprintf("%s-%s-%s-%s-%s", hex[0:8], hex[8:12], hex[12:16], hex[16:20], hex[20:32])
}

// antigravityNumericSessionID matches an id that is already an integer literal.
var antigravityNumericSessionID = regexp.MustCompile(`^-?\d+$`)

// AntigravityNumericSessionID ports upstream toNumericSessionId
// (open-sse/utils/sessionManager.js): an id that is already integral passes
// through unchanged, anything else becomes "-<decimal>" of the first 63 bits of
// its SHA-256. The agent lane sends it as a JSON string, exactly as the official
// agy CLI does ("sessionId": "-3750763034362895579", captured live from 1.5.9).
//
// An empty id returns "", so the caller omits the field rather than collapsing
// every caller onto one shared session — a single bucket for the whole gateway
// is a fingerprint the official client never produces.
func AntigravityNumericSessionID(sessionID string) string {
	s := strings.TrimSpace(sessionID)
	// Upstream normalizeSessionId rejects blank and >256-char ids before
	// hashing; keep the same bound so a hostile header cannot force an
	// unbounded sha256 over client input.
	if s == "" || len(s) > 256 {
		return ""
	}
	if antigravityNumericSessionID.MatchString(s) {
		return s
	}
	sum := sha256.Sum256([]byte(s))
	n := binary.BigEndian.Uint64(sum[:8]) & 0x7fffffffffffffff
	return "-" + strconv.FormatUint(n, 10)
}

// antigravitySamplingParams are the generationConfig members Gemini 4 models
// reject; the native client never sends them (upstream stripGemini4SamplingParams).
var antigravitySamplingParams = [...]string{"temperature", "topP", "topK"}

// antigravityBuildRequestID builds the IDE request ID in the same shape as the
// Next.js reference: agent/<conversationId>/<ts>/<trajectoryId>/<step>.
func antigravityBuildRequestID(sessionID, model, requestType string, contentCount int) string {
	if sessionID == "" {
		sessionID = "anonymous"
	}
	conversationID := antigravityUUIDFromSeed("antigravity:conversation:" + sessionID)
	trajectoryID := antigravityUUIDFromSeed(fmt.Sprintf("antigravity:trajectory:%s:%s:%s", sessionID, model, requestType))
	step := max(contentCount*2-1, 1)
	return fmt.Sprintf("agent/%s/%d/%s/%d", conversationID, time.Now().UnixMilli(), trajectoryID, step)
}

// antigravityIdentityLabels mirrors buildIdentityLabels: the native trajectory
// labels the IDE client sends beside its requestId (upstream 2ed59a16). They
// describe the same trajectory and step as the id, so both are built together.
func antigravityIdentityLabels(trajectoryID string, step int, isClaude bool) map[string]string {
	usedClaude := "false"
	if isClaude {
		usedClaude = "true"
	}
	return map[string]string{
		"last_step_index":          strconv.Itoa(max(step-1, 0)),
		"trajectory_id":            trajectoryID,
		"used_claude":              usedClaude,
		"used_claude_conservative": usedClaude,
	}
}

// antigravityIdentityForID derives the native identity for a requestId that is
// already in the IDE shape: the client's own trajectory and step, so the labels
// cannot contradict the id (upstream buildIdeIdentity).
func antigravityIdentityForID(requestID, model string) (map[string]string, bool) {
	parts := strings.Split(requestID, "/")
	if len(parts) != 5 {
		return nil, false
	}
	step, err := strconv.Atoi(parts[4])
	if err != nil {
		step = 1
	}
	return antigravityIdentityLabels(parts[3], step, strings.Contains(strings.ToLower(model), "claude")), true
}

// isHydrogenModel reports whether modelName identifies a Gemini 4 Hydrogen
// model. Hydrogen models have a 1M unified context window and can produce
// completions well beyond the Antigravity cap, so they get a lifted
// output-token ceiling and long-decode continuation hops.
func isHydrogenModel(modelName string) bool {
	return strings.Contains(strings.ToLower(modelName), "hydrogen")
}

// antigravityCanonicalThinkingLevel spells thinkingLevel with the enum casing
// the official agy CLI uses ("HIGH", not "high"). It is a scoped byte-level
// substitution on the JSON value only: re-marshalling the whole body here would
// re-encode thought signatures on functionCall/thought parts and corrupt them.
func antigravityCanonicalThinkingLevel(body []byte) []byte {
	for _, level := range [...]string{"minimal", "low", "medium", "high", "xhigh"} {
		old := []byte(`"thinkingLevel":"` + level + `"`)
		if bytes.Contains(body, old) {
			newValue := []byte(`"thinkingLevel":"` + strings.ToUpper(level) + `"`)
			body = bytes.ReplaceAll(body, old, newValue)
		}
	}
	return body
}

// hardenAntigravityRequest strips blacklisted thinking/reasoning fields Google
// rejects and caps maxOutputTokens at the model-specific limit. For Hydrogen
// (Gemini 4) models the cap is lifted to maxHydrogenOutputTokens to prevent
// truncation of long decode responses. For all other
// models it caps at maxAntigravityOutputTokens. It leaves the request
// byte-for-byte intact when nothing needs changing so thought signatures
// on functionCall/thought parts are never re-encoded (which would corrupt them).
func hardenAntigravityRequest(geminiBody []byte, modelName string) []byte {
	var m map[string]any
	if err := json.Unmarshal(geminiBody, &m); err != nil {
		return geminiBody
	}

	// Hydrogen (Gemini 4) supports output tokens well beyond 64k; lifting
	// the Antigravity cap for Hydrogen models prevents truncation of long
	// decode responses.
	maxCap := maxAntigravityOutputTokens
	if isHydrogenModel(modelName) {
		maxCap = maxHydrogenOutputTokens
	}

	changed := false
	for _, k := range antigravityRequestBlacklist {
		if _, ok := m[k]; ok {
			delete(m, k)
			changed = true
		}
	}

	gc, _ := m["generationConfig"].(map[string]any)
	if gc != nil {
		if v, ok := gc["maxOutputTokens"].(float64); ok && v > float64(maxCap) {
			gc["maxOutputTokens"] = float64(maxCap)
			changed = true
		}
		// Ensure maxOutputTokens strictly exceeds thinkingBudget to prevent 400 INVALID_ARGUMENT (PR #3981)
		var thinkingBudget float64
		if tc, ok := gc["thinkingConfig"].(map[string]any); ok {
			if tb, ok := tc["thinkingBudget"].(float64); ok {
				thinkingBudget = tb
			}
		}
		if thinkingBudget > 0 {
			curMax, hasMax := gc["maxOutputTokens"].(float64)
			if !hasMax || curMax <= thinkingBudget {
				newMax := thinkingBudget + thinkingHeadroomTokens
				if newMax > float64(maxCap) {
					newMax = float64(maxCap)
				}
				gc["maxOutputTokens"] = newMax
				changed = true
			}
		}
	}

	if !changed {
		return geminiBody
	}
	out, err := json.Marshal(m, json.Deterministic(true))
	if err != nil {
		return geminiBody
	}
	return out
}

// StripThoughtSignatures removes all thoughtSignature / thought_signature keys
// from a JSON body (Antigravity wrapper or plain Gemini). Used as a fallback
// when the backend rejects a history signature as corrupted — stripping lets
// the model treat the turn as a fresh thought.
func StripThoughtSignatures(body []byte) []byte {
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return body
	}
	stripThoughtSignaturesRecursive(v)
	out, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return body
	}
	return out
}

func stripThoughtSignaturesRecursive(v any) {
	switch x := v.(type) {
	case map[string]any:
		delete(x, "thoughtSignature")
		delete(x, "thought_signature")
		for _, val := range x {
			stripThoughtSignaturesRecursive(val)
		}
	case []any:
		for _, elem := range x {
			stripThoughtSignaturesRecursive(elem)
		}
	}
}

// ReplaceThoughtSignatures replaces every thoughtSignature / thought_signature
// value with the given replacement (typically DefaultThinkingSignature). Used
// when the backend rejects a history signature as corrupted/invalid — the
// default is a known-valid signature for the Antigravity backend.
func ReplaceThoughtSignatures(body []byte, replacement string) []byte {
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return body
	}
	replaceThoughtSignaturesRecursive(v, replacement)
	out, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return body
	}
	return out
}

func replaceThoughtSignaturesRecursive(v any, replacement string) {
	switch x := v.(type) {
	case map[string]any:
		if _, ok := x["thoughtSignature"]; ok {
			x["thoughtSignature"] = replacement
		}
		if _, ok := x["thought_signature"]; ok {
			x["thought_signature"] = replacement
		}
		for _, val := range x {
			replaceThoughtSignaturesRecursive(val, replacement)
		}
	case []any:
		for _, elem := range x {
			replaceThoughtSignaturesRecursive(elem, replacement)
		}
	}
}

// fixAntigravityContents mirrors the Next.js Antigravity executor's content
// fixup: role correction for functionResponse, stripping of thought-only parts
// that Gemini 3 rejects, and backfilling of thoughtSignature on functionCall
// parts (parity with open-sse/executors/antigravity.js).
// antigravityTotalTokensBlock matches Claude Code's rolling token-budget
// notice, a whole user text block shaped <total_tokens>...</total_tokens>.
// Vertex rejects it when the same turn is a tool result.
var antigravityTotalTokensBlock = regexp.MustCompile(`(?s)^<total_tokens>[\s\S]*</total_tokens>$`)

// normalizeAntigravityToolResultTurns ports normalizeClaudeToolResultTurns: in a
// pure functionResponse turn the responses go first, and the rolling
// <total_tokens> budget block is dropped because Vertex rejects it inside a
// tool result (upstream 2ed59a16).
func normalizeAntigravityToolResultTurns(contents []GeminiContent) {
	for i := range contents {
		content := &contents[i]
		if content.Role != "user" || len(content.Parts) == 0 {
			continue
		}
		hasResponse, hasCall := false, false
		for _, part := range content.Parts {
			if part.FunctionResponse != nil {
				hasResponse = true
			}
			if part.FunctionCall != nil {
				hasCall = true
			}
		}
		if !hasResponse || hasCall {
			continue
		}
		kept := content.Parts[:0]
		for _, part := range content.Parts {
			if part.FunctionResponse == nil && part.Text != "" && antigravityTotalTokensBlock.MatchString(strings.TrimSpace(part.Text)) {
				continue
			}
			kept = append(kept, part)
		}
		responses := make([]GeminiPart, 0, len(kept))
		others := make([]GeminiPart, 0, len(kept))
		for _, part := range kept {
			if part.FunctionResponse != nil {
				responses = append(responses, part)
			} else {
				others = append(others, part)
			}
		}
		content.Parts = append(responses, others...)
	}
}

func fixAntigravityContents(req *GeminiRequest, model string) bool {
	if req == nil || len(req.Contents) == 0 {
		return false
	}
	changed := false
	fixed := make([]GeminiContent, len(req.Contents))
	for i, c := range req.Contents {
		role := c.Role
		hasFunctionResponse := false
		for _, p := range c.Parts {
			if p.FunctionResponse != nil {
				hasFunctionResponse = true
				break
			}
		}
		if hasFunctionResponse {
			role = "user"
		}

		filtered := make([]GeminiPart, 0, len(c.Parts))
		for _, p := range c.Parts {
			if p.Thought != nil && *p.Thought && p.FunctionCall == nil {
				continue
			}
			if p.ThoughtSignature != "" && p.FunctionCall == nil && p.Text == "" {
				continue
			}
			filtered = append(filtered, p)
		}

		needsBackfill := false
		for _, p := range filtered {
			if p.FunctionCall != nil && p.ThoughtSignature == "" {
				needsBackfill = true
				break
			}
		}

		if needsBackfill {
			firstFunctionCallSeen := false
			for idx, p := range filtered {
				if p.FunctionCall != nil {
					sig := p.ThoughtSignature
					if sig == "" && !firstFunctionCallSeen {
						sig = DefaultThinkingSignature
					}
					firstFunctionCallSeen = true
					filtered[idx].ThoughtSignature = sig
				}
			}
		}

		if role != c.Role || len(filtered) != len(c.Parts) || needsBackfill {
			changed = true
		}
		fixed[i] = GeminiContent{Role: role, Parts: filtered}
	}
	normalized := NormalizeGeminiContentsForModel(fixed, model)
	if changed || len(normalized) != len(req.Contents) {
		req.Contents = normalized
		return true
	}
	return false
}

// ensureAntigravityIdentity prepends the official Antigravity 2.33.0 identity to
// systemInstruction.parts unless it is already present.
func ensureAntigravityIdentity(req *GeminiRequest) {
	if req == nil {
		return
	}
	hasAgIdentity := false
	if req.SystemInstruction != nil {
		for _, part := range req.SystemInstruction.Parts {
			if strings.Contains(part.Text, "You are Antigravity") {
				hasAgIdentity = true
				break
			}
		}
	}
	if !hasAgIdentity {
		if req.SystemInstruction == nil {
			req.SystemInstruction = &GeminiContent{
				Role: "user",
			}
		}
		identityPart := GeminiPart{Text: AntigravityDefaultSystem}
		req.SystemInstruction.Parts = append([]GeminiPart{identityPart}, req.SystemInstruction.Parts...)
	}
}

// WrapForAntigravity wraps a standard Gemini request in Antigravity API envelope.
// sessionID scopes conversation and trajectory UUIDs per connection or client session.
func WrapForAntigravity(geminiBody []byte, projectID, modelName string, sessionID ...string) ([]byte, error) {
	// The wire id is the registry's upstreamModelId with 9router's own effort
	// notation stripped, not the bare synonym the lock and quota paths share.
	// proxy.ForwardGemini normalises the model before calling this, so the
	// synonym lookup inside AntigravityUpstreamModel is idempotent and the two
	// layers cannot disagree on the id that reaches Google.
	modelName = AntigravityUpstreamModel(modelName)

	rawSession := ""
	if len(sessionID) > 0 {
		rawSession = strings.TrimSpace(sessionID[0])
	}

	sess := projectID
	if rawSession != "" {
		sess = rawSession
	}

	contentCount := 1
	var cleanedReq *GeminiRequest
	var geminiReq GeminiRequest
	if err := json.Unmarshal(geminiBody, &geminiReq); err == nil {
		contentCount = len(geminiReq.Contents)
		// The official CLI scopes every cascade with a numeric sessionId. Set
		// it before the copy/marshal chain below: StripCompetitivePrompts and
		// CloakAntigravityRequest both copy the struct, so the field survives
		// into the inner body without a second pass.
		if numeric := AntigravityNumericSessionID(rawSession); numeric != "" {
			geminiReq.SessionID = numeric
		}
		fixAntigravityContents(&geminiReq, modelName)
		normalizeAntigravityToolResultTurns(geminiReq.Contents)
		ensureAntigravityIdentity(&geminiReq)
		stripped := StripCompetitivePrompts(&geminiReq)
		if len(stripped.Tools) > 0 {
			cloaked, _ := CloakAntigravityRequest(stripped, "")
			stripped = cloaked
		}
		// Gemini 4 models reject the sampling parameters; the native client
		// never sends them (upstream stripGemini4SamplingParams).
		if isHydrogenModel(modelName) && len(stripped.GenerationConfig) > 0 {
			var genConfig map[string]any
			if json.Unmarshal(stripped.GenerationConfig, &genConfig) == nil {
				for _, k := range antigravitySamplingParams {
					delete(genConfig, k)
				}
				if reduced, err := json.Marshal(genConfig, json.Deterministic(true)); err == nil {
					stripped.GenerationConfig = reduced
				}
			}
		}
		cleanedReq = stripped
	}

	// One identity per call: the wrapper's requestId and the labels riding
	// inside the request beside sessionId are derived from the same
	// trajectory and step, so the two can never contradict each other
	// (upstream 2ed59a16).
	requestID := antigravityBuildRequestID(sess, modelName, "agent", contentCount)
	var identityLabels map[string]string
	if labels, ok := antigravityIdentityForID(requestID, modelName); ok {
		identityLabels = labels
	}
	if cleanedReq != nil {
		if cleanedReq.Labels == nil {
			cleanedReq.Labels = make(map[string]string, len(identityLabels))
		}
		for k, v := range identityLabels {
			// The identity wins on collision: caller labels are metadata
			// the IDE sends; the identity labels describe the wire id.
			cleanedReq.Labels[k] = v
		}
		if cleanedBytes, err := json.Marshal(cleanedReq, json.Deterministic(true)); err == nil {
			geminiBody = cleanedBytes
		}
	}
	geminiBody = hardenAntigravityRequest(geminiBody, modelName)
	geminiBody = antigravityCanonicalThinkingLevel(geminiBody)

	wrapper := AntigravityRequest{
		Project:   projectID,
		Model:     modelName,
		UserAgent: "antigravity",
		// Omit RequestType (was "agent"): parity with decolua/9router#3986.
		// Google rejects agent-bucketed requests with false 429s; requestId
		// keeps its existing agent/<...>/<...>/<...>/<step> shape.
		RequestID: requestID,
		Request:   geminiBody,
	}
	// Native trajectory labels beside the id: the same labels the inner
	// request carries.
	if identityLabels != nil {
		wrapper.Labels = identityLabels
	}
	out, err := json.Marshal(wrapper, json.Deterministic(true))
	if err != nil {
		return nil, fmt.Errorf("marshal antigravity wrapper: %w", err)
	}
	return out, nil
}
