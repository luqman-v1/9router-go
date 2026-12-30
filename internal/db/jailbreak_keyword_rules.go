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
		return containsJailbreakPartial(id, rule.matchText)
	case JailbreakKeywordRegex:
		return rule.re != nil && rule.re.MatchString(id)
	default:
		return jailbreakWordMatchCompact(id, rule.wordCompact)
	}
}

func containsJailbreakPartial(id, lowerNeedle string) bool {
	if lowerNeedle == "" || len(id) < len(lowerNeedle) {
		return false
	}
	if isJailbreakASCII(id) && isJailbreakASCII(lowerNeedle) {
		for i := 0; i <= len(id)-len(lowerNeedle); i++ {
			ok := true
			for j := 0; j < len(lowerNeedle); j++ {
				if jailbreakLowerASCII(id[i+j]) != lowerNeedle[j] {
					ok = false
					break
				}
			}
			if ok {
				return true
			}
		}
		return false
	}
	return strings.Contains(strings.ToLower(id), lowerNeedle)
}

// jailbreakWordMatch compares model ids with their punctuation and version
// spelling ignored across token boundaries. Synced presets derive keywords
// from file names while model catalogues spell the same version differently:
// "deepseekv4.1" or "deepseekv4-1-flash-1214" in a file name versus
// "deepseek/deepseek-v4.1-flash-1214-free" in a model id. Matching whole
// delimiter-separated tokens keeps "deepseek" from hitting "deepseekia" while
// still allowing those punctuation-only differences to resolve.
func jailbreakWordMatch(id, kw string) bool {
	if id == "" || kw == "" {
		return false
	}
	compact := compactJailbreakText(strings.ToLower(kw))
	return jailbreakWordMatchCompact(id, compact)
}

func jailbreakWordMatchCompact(id, compactKeyword string) bool {
	if id == "" || compactKeyword == "" || len(id) < len(compactKeyword) {
		return false
	}
	if !isJailbreakASCII(id) || !isJailbreakASCII(compactKeyword) {
		return jailbreakWordMatchSlow(id, compactKeyword)
	}
	for start := 0; start < len(id); start++ {
		if isJailbreakDelimiter(id[start]) {
			continue
		}
		if start > 0 && !isJailbreakDelimiter(id[start-1]) {
			continue // only token boundaries can begin a match
		}
		matched := 0
		p := start
		for p < len(id) && matched < len(compactKeyword) {
			if isJailbreakDelimiter(id[p]) {
				p++
				continue
			}
			if jailbreakLowerASCII(id[p]) != compactKeyword[matched] {
				matched = -1
				break
			}
			matched++
			p++
		}
		if matched == len(compactKeyword) && (p == len(id) || isJailbreakDelimiter(id[p])) {
			return true
		}
	}
	return false
}

func jailbreakWordMatchSlow(id, compactKeyword string) bool {
	lower := strings.ToLower(id)
	for start := 0; start < len(lower); start++ {
		if isJailbreakDelimiter(lower[start]) {
			continue
		}
		if start > 0 && !isJailbreakDelimiter(lower[start-1]) {
			continue
		}
		matched := 0
		p := start
		for p < len(lower) && matched < len(compactKeyword) {
			if isJailbreakDelimiter(lower[p]) {
				p++
				continue
			}
			if lower[p] != compactKeyword[matched] {
				matched = -1
				break
			}
			matched++
			p++
		}
		if matched == len(compactKeyword) && (p == len(lower) || isJailbreakDelimiter(lower[p])) {
			return true
		}
	}
	return false
}

func compactJailbreakText(s string) string {
	if !strings.ContainsAny(s, jailbreakDelimiters) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if !isJailbreakDelimiter(s[i]) {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func isJailbreakASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func jailbreakLowerASCII(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

func isJailbreakDelimiter(c byte) bool {
	return strings.IndexByte(jailbreakDelimiters, c) >= 0
}
