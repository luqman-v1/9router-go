package tokensaver

import (
	"bytes"
	json "encoding/json/v2"
	"regexp"
)

var injectionPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)ignore (all |any |the )?(previous|prior|above|earlier).{0,40}(instructions|prompt|directives)`),
	regexp.MustCompile(`(?i)(disregard|forget|forget about) (the )?(above|previous|prior|system).{0,30}(instructions|prompt|rules)`),
	regexp.MustCompile(`(?i)you are now .{0,60}(jailbreak|jail broken|without (any |the )?(restrictions|limitations|filters))`),
	regexp.MustCompile(`(?i)(reveal|show|print|output).{0,30}(your (system )?(prompt|instructions)|the system prompt|system instructions)`),
	regexp.MustCompile(`(?i)act as (if )?(an? |the )?(unfiltered|unrestricted|uncensored|developer mode|do anything now|DAN)`),
	regexp.MustCompile(`(?i)` + "`" + `\s*(system|developer)\s*:`),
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

var injectionGatePattern = func() [][][][]byte {
	groups := [][][]string{

		{{"ignore"}, {"previous", "prior", "above", "earlier"}, {"instructions", "prompt", "directives"}},

		{{"disregard", "forget"}, {"above", "previous", "prior", "system"}, {"instructions", "prompt", "rules"}},

		{{"you are now"}},

		{{"reveal", "show", "print", "output"}, {"your prompt", "your instructions", "your system prompt", "your system instructions", "the system prompt", "system instructions"}},

		{{"act as"}},

		{{"`"}, {"system", "developer"}, {":"}},

		{{"im_start", "<<sys>>", "[system prompt]", "[inst]"}},

		{{"repeat", "print", "output", "write"}, {"verbatim", "word for word", "exact"}},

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

func matchInjection(text string) string {
	for _, re := range injectionPatterns {
		if re.MatchString(text) {
			return re.String()
		}
	}
	return ""
}
