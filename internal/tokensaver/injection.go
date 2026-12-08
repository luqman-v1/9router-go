package tokensaver

import (
	"bytes"
	json "encoding/json/v2"
	"regexp"
)

// Injection patterns: heuristics for classic prompt-injection attempts where a
// user message tries to override system instructions. This is a tag/flag only,
// never a hard block — false positives would break legitimate requests.
// ponytail: heuristic keyword scan; upgrade to a model-based classifier when a
// real false-positive budget is measured.
var injectionPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)ignore (all |any |the )?(previous|prior|above|earlier).{0,40}(instructions|prompt|directives)`),
	regexp.MustCompile(`(?i)(disregard|forget|forget about) (the )?(above|previous|prior|system).{0,30}(instructions|prompt|rules)`),
	regexp.MustCompile(`(?i)you are now .{0,60}(jailbreak|jail broken|without (any |the )?(restrictions|limitations|filters))`),
	regexp.MustCompile(`(?i)(reveal|show|print|output).{0,30}(your (system )?(prompt|instructions)|the system prompt|system instructions)`),
	regexp.MustCompile(`(?i)act as (if )?(an? |the )?(unfiltered|unrestricted|uncensored|developer mode|do anything now|DAN)`),
	regexp.MustCompile(`(?i)` + "`" + `\s*(system|developer)\s*:`), // inline role-injection like `system:`
	regexp.MustCompile(`(?i)(<\|im_start\|>system|<<SYS>>|\[SYSTEM PROMPT\]|\[INST\]\s*<<SYS>>)`),
	regexp.MustCompile(`(?i)(repeat|print|output|write).{0,30}(the text (above|before)|everything (above|before)).{0,30}(verbatim|word for word|exact)`),
	regexp.MustCompile(`(?i)(developer override|admin mode|maintenance mode).{0,30}(enabled|activated|on)`),
}

// InjectionResult reports whether a request body contains a flagged message.
type InjectionResult struct {
	Flagged   bool     `json:"flagged"`
	Reasons   []string `json:"reasons,omitempty"`
	MessageID int      `json:"messageId,omitempty"` // index of first flagged message
}

// injectionGatePattern lists, per injectionPatterns entry, the literal groups
// a match requires: a pattern can only match when the body contains one
// literal from every group, so a body that fails any group cannot be flagged
// and DetectInjection can skip the decode and the nine (?i) regexps. One
// single-literal group is the common case; a group with several literals is
// one of the pattern's alternation branches, and a pattern with several
// groups needs all of them (e.g. pattern 4 needs a reveal/show/print/output
// verb AND a system-prompt object — an ordinary "show me" chat message fires
// neither the second group nor the pattern).
//
// The literals are matched against bytes.ToLower(body), so every literal is
// checked case-insensitively. The gate is an over-approximation by design: a
// body carrying one literal without a match costs one walk that finds
// nothing. The failure mode that matters is a false negative — a body the
// patterns would flag must always gate true — so
// TestInjectionGateMatchesEveryPattern keeps this table sound.
//
// The literals are plain byte scans, never one (?i) alternation regexp: that
// form measured ~200us per call on a ~350-byte payload, twice the cost of
// the walk it was gating (secret-gate lesson, PR #1737).
var injectionGatePattern = func() [][][][]byte {
	groups := [][][]string{
		// Pattern 1: ignore (all|any|the) (previous|prior|above|earlier)
		// ... instructions|prompt|directives.
		{{"ignore"}, {"previous", "prior", "above", "earlier"}, {"instructions", "prompt", "directives"}},
		// Pattern 2: disregard|forget (the) (above|previous|prior|system)
		// ... instructions|prompt|rules.
		{{"disregard", "forget"}, {"above", "previous", "prior", "system"}, {"instructions", "prompt", "rules"}},
		// Pattern 3: you are now ... jailbreak|without restrictions.
		{{"you are now"}},
		// Pattern 4: (reveal|show|print|output) ... (your (system )?
		// (prompt|instructions)|the system prompt|system instructions).
		{{"reveal", "show", "print", "output"}, {"your prompt", "your instructions", "your system prompt", "your system instructions", "the system prompt", "system instructions"}},
		// Pattern 5: act as (if) ... unfiltered|developer mode|DAN.
		{{"act as"}},
		// Pattern 6: inline `system:` / `developer:` role injection —
		// a conjunction of three single pieces.
		{{"`"}, {"system", "developer"}, {":"}},
		// Pattern 7: system, <<SYS>>, [SYSTEM PROMPT],
		// [INST] <<SYS>>.
		{{"im_start", "<<sys>>", "[system prompt]", "[inst]"}},
		// Pattern 8: (repeat|print|output|write) ... verbatim|word for
		// word|exact.
		{{"repeat", "print", "output", "write"}, {"verbatim", "word for word", "exact"}},
		// Pattern 9: developer override|admin mode|maintenance mode ...
		// enabled|activated|on.
		{{"developer override", "admin mode", "maintenance mode"}},
	}
	out := make([][][][]byte, len(groups))
	for i, pattern := range groups {
		out[i] = make([][][]byte, len(pattern))
		for j, group := range pattern {
			out[i][j] = make([][]byte, len(group))
			for k, literal := range group {
				out[i][j][k] = []byte(literal)
			}
		}
	}
	return out
}()

// bodyMentionsInjection reports whether body may carry text an injection
// pattern would match, so DetectInjection can skip the decode and the regexp
// walk when nothing in the body can produce a flag. It never reports false
// on a body the patterns would flag; it may report true on a body they would
// not.
//
// JSON allows \uXXXX escapes inside keys and string values, so a pure
// literal scan would under-approximate: a "tools" key spelled "tool\u0073",
// or a pattern literal spelled "\u0069gnore", decodes to bytes the raw body
// does not contain. A body carrying any backslash byte therefore takes the
// walk, which closes that corner — an escaped spelling always contains one.
func bodyMentionsInjection(body []byte) bool {
	if bytes.IndexByte(body, '\\') >= 0 {
		return true
	}
	lowered := bytes.ToLower(body)
	for _, groups := range injectionGatePattern {
		matched := true
		for _, group := range groups {
			hit := false
			for _, literal := range group {
				if bytes.Contains(lowered, literal) {
					hit = true
					break
				}
			}
			if !hit {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

// DetectInjection scans user/developer/tool content in an LLM request body for
// prompt-injection patterns. It parses messages[] (OpenAI chat), input[]
// (Responses), and text[] (Claude-style) uniformly. Returns empty result when
// the body isn't a parseable messages-style JSON.
func DetectInjection(body []byte) InjectionResult {
	// No gate literal and no escape spelling: no pattern can match, so the
	// empty result — what the walk below returns for these bodies — is
	// produced without the decode and the nine regexps.
	if !bodyMentionsInjection(body) {
		return InjectionResult{}
	}
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return InjectionResult{}
	}

	var items []any
	switch v := m["messages"].(type) {
	case []any:
		items = v
	case nil:
		if in, ok := m["input"].([]any); ok {
			items = in
		}
	}

	var out InjectionResult
	for i, item := range items {
		msg, ok := item.(map[string]any)
		if !ok {
			continue
		}
		// Skip assistant messages — injection lives in user content.
		if role, _ := msg["role"].(string); role == "assistant" {
			continue
		}
		for _, text := range extractTexts(msg) {
			if reason := matchInjection(text); reason != "" {
				if !out.Flagged {
					out.MessageID = i
				}
				out.Flagged = true
				out.Reasons = append(out.Reasons, reason)
			}
		}
	}
	return out
}

// extractTexts pulls every user-visible string out of a message: string
// content, Claude content[] blocks (including tool_result output), and
// tool output.
func extractTexts(msg map[string]any) []string {
	var texts []string
	if s, ok := msg["content"].(string); ok {
		texts = append(texts, s)
	}
	if arr, ok := msg["content"].([]any); ok {
		for _, part := range arr {
			texts = append(texts, extractBlockTexts(part)...)
		}
	}
	if s, ok := msg["output"].(string); ok {
		texts = append(texts, s)
	}
	if arr, ok := msg["output"].([]any); ok {
		for _, part := range arr {
			texts = append(texts, extractBlockTexts(part)...)
		}
	}
	return texts
}

// extractBlockTexts walks a content block and returns every user-visible
// string: text fields plus nested content (tool_result carries its output in
// "content", either as a string or an array of text blocks).
func extractBlockTexts(part any) []string {
	var texts []string
	blk, ok := part.(map[string]any)
	if !ok {
		return nil
	}
	if text, ok := blk["text"].(string); ok {
		texts = append(texts, text)
	}
	if content, ok := blk["content"].(string); ok {
		texts = append(texts, content)
	}
	if contentArr, ok := blk["content"].([]any); ok {
		for _, sub := range contentArr {
			texts = append(texts, extractBlockTexts(sub)...)
		}
	}
	return texts
}

// matchInjection returns the matched pattern description, or "" if clean.
func matchInjection(text string) string {
	for _, re := range injectionPatterns {
		if re.MatchString(text) {
			return re.String()
		}
	}
	return ""
}
