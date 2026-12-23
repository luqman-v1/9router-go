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

func jailbreakWordMatch(id, kw string) bool {
	lower := strings.ToLower(id)
	kw = strings.ToLower(kw)
	from := 0
	for from <= len(lower)-len(kw) {
		i := strings.Index(lower[from:], kw)
		if i < 0 {
			return false
		}
		start := from + i
		end := start + len(kw)
		if jailbreakAtBoundary(lower, start, end) {
			return true
		}
		from = start + 1
	}
	return false
}

func jailbreakAtBoundary(s string, start, end int) bool {
	if start > 0 && !isJailbreakDelimiter(s[start-1]) {
		return false
	}
	if end < len(s) && !isJailbreakDelimiter(s[end]) {
		return false
	}
	return true
}

func isJailbreakDelimiter(c byte) bool {
	return strings.IndexByte(jailbreakDelimiters, c) >= 0
}
