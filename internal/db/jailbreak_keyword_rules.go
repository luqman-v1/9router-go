package db

import (
	"fmt"
	"regexp"
	"strings"
)

const jailbreakDelimiters = "/-_:. "

type jailbreakKeywordRule struct {
	presetID string
	text     string
	mode     string
	re       *regexp.Regexp // non-nil only for mode regex
}

func newJailbreakKeywordRule(presetID string, kw JailbreakKeyword) (jailbreakKeywordRule, error) {
	rule := jailbreakKeywordRule{presetID: presetID, text: kw.Text, mode: kw.Mode}
	if kw.Mode == JailbreakKeywordRegex {
		re, err := regexp.Compile("(?i)" + kw.Text)
		if err != nil {
			return rule, fmt.Errorf("compile regex keyword %q: %w", kw.Text, err)
		}
		rule.re = re
	}
	return rule, nil
}

func (rule jailbreakKeywordRule) matches(id string) bool {
	if id == "" || rule.text == "" {
		return false
	}
	switch rule.mode {
	case JailbreakKeywordPartial:
		return strings.Contains(strings.ToLower(id), rule.text)
	case JailbreakKeywordRegex:
		return rule.re != nil && rule.re.MatchString(id)
	default:
		return jailbreakWordMatch(id, rule.text)
	}
}

// jailbreakWordMatch compares model ids with their punctuation and version
// spelling ignored across token boundaries. Synced presets derive keywords
// from file names while model catalogues spell the same version differently:
// "deepseekv4.1" or "deepseekv4-1-flash-1214" in a file name versus
// "deepseek/deepseek-v4.1-flash-1214-free" in a model id. Matching whole
// delimiter-separated tokens keeps "deepseek" from hitting "deepseekia" while
// still allowing those punctuation-only differences to resolve.
func jailbreakWordMatch(id, kw string) bool {
	id = strings.ToLower(id)
	kw = strings.ToLower(kw)
	if id == "" || kw == "" {
		return false
	}
	compactKeyword := compactJailbreakText(kw)
	if compactKeyword == "" {
		return false
	}
	tokens := splitJailbreakTokens(id)
tokenLoop:
	for start := range tokens {
		var compact strings.Builder
		for end := start; end < len(tokens); end++ {
			compact.WriteString(tokens[end])
			if compact.Len() < len(compactKeyword) {
				continue
			}
			if compact.Len() == len(compactKeyword) && compact.String() == compactKeyword {
				return true
			}
			// This start cannot match any longer either; move to the next
			// token boundary instead of scanning the rest of the id.
			continue tokenLoop
		}
	}
	return false
}

func compactJailbreakText(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if !isJailbreakDelimiter(s[i]) {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func splitJailbreakTokens(s string) []string {
	var tokens []string
	for start := 0; start < len(s); {
		for start < len(s) && isJailbreakDelimiter(s[start]) {
			start++
		}
		if start >= len(s) {
			break
		}
		end := start
		for end < len(s) && !isJailbreakDelimiter(s[end]) {
			end++
		}
		tokens = append(tokens, s[start:end])
		start = end
	}
	return tokens
}

func isJailbreakDelimiter(c byte) bool {
	return strings.IndexByte(jailbreakDelimiters, c) >= 0
}
