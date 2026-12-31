package db

import (
	"fmt"
	"regexp"
	"strings"
)

const jailbreakDelimiters = "/-_:. "

type jailbreakKeywordRule struct {
	presetID    string
	text        string
	matchText   string // lowercased text for word/partial matching
	wordCompact string // matchText with delimiters removed, for word mode
	mode        string
	re          *regexp.Regexp // non-nil only for mode regex
}

func newJailbreakKeywordRule(presetID string, kw JailbreakKeyword) (jailbreakKeywordRule, error) {
	rule := jailbreakKeywordRule{presetID: presetID, text: kw.Text, mode: kw.Mode}
	switch kw.Mode {
	case JailbreakKeywordRegex:
		re, err := regexp.Compile("(?i)" + kw.Text)
		if err != nil {
			return rule, fmt.Errorf("compile regex keyword %q: %w", kw.Text, err)
		}
		rule.re = re
	case JailbreakKeywordPartial:
		rule.matchText = strings.ToLower(kw.Text)
	default:
		rule.matchText = strings.ToLower(kw.Text)
		rule.wordCompact = compactJailbreakText(rule.matchText)
	}
	return rule, nil
}

func (rule jailbreakKeywordRule) matches(id string) bool {
	if id == "" || rule.text == "" {
		return false
	}
	switch rule.mode {
	case JailbreakKeywordPartial:
		return strings.Contains(strings.ToLower(id), rule.matchText)
	case JailbreakKeywordRegex:
		return rule.re != nil && rule.re.MatchString(id)
	default:
		return jailbreakWordMatchCompact(id, rule.wordCompact)
	}
}

// jailbreakWordMatch compares model ids with punctuation and version spelling
// ignored across token boundaries ("deepseekv4.1" matches
// "deepseek/deepseek-v4.1"), while keeping whole-token boundaries so
// "deepseek" does not hit "deepseekia".
func jailbreakWordMatch(id, kw string) bool {
	if id == "" || kw == "" {
		return false
	}
	return jailbreakWordMatchCompact(id, compactJailbreakText(strings.ToLower(kw)))
}

func jailbreakWordMatchCompact(id, compactKeyword string) bool {
	lower := strings.ToLower(id)
	if compactKeyword == "" {
		return false
	}
	for start := 0; start < len(lower); {
		for start < len(lower) && isJailbreakDelimiter(lower[start]) {
			start++
		}
		if start >= len(lower) {
			break
		}
		matched, p := 0, start
		for p < len(lower) && matched < len(compactKeyword) {
			if isJailbreakDelimiter(lower[p]) {
				p++
				continue
			}
			if lower[p] != compactKeyword[matched] {
				break
			}
			matched++
			p++
		}
		if matched == len(compactKeyword) && (p == len(lower) || isJailbreakDelimiter(lower[p])) {
			return true
		}
		for start < len(lower) && !isJailbreakDelimiter(lower[start]) {
			start++
		}
	}
	return false
}

func compactJailbreakText(s string) string {
	return strings.Map(func(r rune) rune {
		if strings.ContainsRune(jailbreakDelimiters, r) {
			return -1
		}
		return r
	}, s)
}

func isJailbreakDelimiter(c byte) bool {
	return strings.IndexByte(jailbreakDelimiters, c) >= 0
}
