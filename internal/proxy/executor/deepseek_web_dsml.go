package executor

import (
	json "encoding/json/v2"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var (
	// deepSeekDSMLMarker recognises the namespace in any spelling, and is what
	// decides whether an answer is worth examining at all.
	deepSeekDSMLMarker = regexp.MustCompile(`[｜|]{1,2}\s*DSML\s*[｜|]{1,2}`)

	// An opening tag is `<` followed by the namespace. It cannot match a closing
	// tag, whose `<` is followed by `/` — so a scan for openers never trips over
	// a terminator.
	deepSeekDSMLBlockOpen     = regexp.MustCompile(`<[｜|]{1,2}\s*DSML\s*[｜|]{1,2}`)
	deepSeekDSMLCallsOpen     = regexp.MustCompile(`<[｜|]{1,2}\s*DSML\s*[｜|]{1,2}\s*calls\b`)
	deepSeekDSMLInvokeOpen    = regexp.MustCompile(`<[｜|]{1,2}\s*DSML\s*[｜|]{1,2}\s*invoke\b`)
	deepSeekDSMLParameterOpen = regexp.MustCompile(`<[｜|]{1,2}\s*DSML\s*[｜|]{1,2}\s*parameter\b`)

	// A closing tag may or may not carry the slash, so `/?` is deliberate.
	deepSeekDSMLCallsClose     = regexp.MustCompile(`</?[｜|]{1,2}\s*DSML\s*[｜|]{1,2}\s*calls\s*>`)
	deepSeekDSMLInvokeClose    = regexp.MustCompile(`</?[｜|]{1,2}\s*DSML\s*[｜|]{1,2}\s*invoke\s*>`)
	deepSeekDSMLParameterClose = regexp.MustCompile(`</?[｜|]{1,2}\s*DSML\s*[｜|]{1,2}\s*parameter\s*>`)
	// Any opening or closing DSML tag, whatever element it names. The scrubber
	// uses these to walk an answer and drop every piece of markup, whether the
	// element formed a complete block or not.
	deepSeekDSMLAnyOpen  = regexp.MustCompile(`<[｜|]{1,2}\s*DSML\s*[｜|]{1,2}`)
	deepSeekDSMLAnyClose = regexp.MustCompile(`</[｜|]{1,2}\s*DSML\s*[｜|]{1,2}`)
)

func deepSeekHasDSML(text string) bool {
	return deepSeekDSMLMarker.MatchString(text)
}

func deepSeekExtractDSML(text string, tools []deepSeekToolSpec, nonce ...string) []deepSeekToolRequest {
	binding := ""
	if len(nonce) > 0 {
		binding = nonce[0]
	}
	invokes := deepSeekDSMLInvokes(text)
	if len(invokes) == 0 {
		return nil
	}

	calls := make([]deepSeekToolRequest, 0, len(invokes))
	for _, invoke := range invokes {
		call, ok := deepSeekParseDSMLInvoke(invoke, tools, binding)
		if !ok {
			continue
		}
		// A model that repeats the same invoke in one answer would otherwise
		// have the client execute it twice.
		if slices.ContainsFunc(calls, func(existing deepSeekToolRequest) bool {
			return existing.Name == call.Name && existing.Arguments == call.Arguments
		}) {
			continue
		}
		calls = append(calls, call)
	}
	if len(calls) == 0 {
		return nil
	}
	return calls
}

func deepSeekDSMLInvokes(text string) []string {
	var invokes []string
	rest := text
	for {
		openAt := deepSeekDSMLInvokeOpen.FindStringIndex(rest)
		if openAt == nil {
			return invokes
		}
		rest = rest[openAt[0]:]

		// The opening tag ends at its first `>`; the attributes sit between the
		// matched name and that bracket.
		openEnd := strings.Index(rest, ">")
		if openEnd < 0 {
			return invokes
		}
		head := rest[:openEnd+1]
		rest = rest[openEnd+1:]

		closeAt := deepSeekDSMLInvokeClose.FindStringIndex(rest)
		if closeAt == nil {
			return invokes
		}
		invokes = append(invokes, head+rest[:closeAt[1]])
		rest = rest[closeAt[1]:]
	}
}

// deepSeekParseDSMLInvoke turns one invoke element into a call.
//
// A DSML invoke is the one dialect that reaches for a tool without being asked
// in the prompt, so it is held to the full contract: when it carries a `_nonce`
// parameter the value must match this request's, and its arguments must
// validate against the declared schema. Upstream does the same in
// parseFullWidthDsmlCalls.
func deepSeekParseDSMLInvoke(invoke string, tools []deepSeekToolSpec, nonce string) (deepSeekToolRequest, bool) {
	attributes, body, found := strings.Cut(invoke, ">")
	if !found {
		return deepSeekToolRequest{}, false
	}

	name := deepSeekDSMLAttribute(attributes, "name")
	if name == "" || !deepSeekToolDeclared(name, tools) {
		return deepSeekToolRequest{}, false
	}

	params := deepSeekDSMLParameters(body)
	args, ok := deepSeekDSMLBoundArguments(params, name, tools, nonce)
	if !ok {
		return deepSeekToolRequest{}, false
	}
	return deepSeekToolRequest{
		Name:      name,
		Arguments: args,
		Raw:       invoke,
	}, true
}

// deepSeekDSMLBoundArguments builds the argument object from the parameter
// elements and holds it to the binding contract.
//
// `_nonce` is a binding parameter rather than an argument: when the model emits
// one it must match the request's, and it never reaches the client. A missing
// binding is tolerated, matching upstream's backward-compatibility rule.
func deepSeekDSMLBoundArguments(params map[string]string, name string, tools []deepSeekToolSpec, nonce string) (string, bool) {
	bound := params["_nonce"]
	if bound != "" {
		if nonce == "" || bound != nonce {
			return "", false
		}
	}
	trimmed := make(map[string]string, len(params))
	for key, value := range params {
		if key == "_nonce" {
			continue
		}
		trimmed[key] = value
	}
	args := deepSeekDSMLArgumentsFrom(trimmed)
	var object map[string]any
	if err := json.Unmarshal([]byte(args), &object); err != nil {
		return "", false
	}
	if !deepSeekValidateToolArguments(tools, name, object) {
		return "", false
	}
	return args, true
}

func deepSeekDSMLArgumentsFrom(params map[string]string) string {
	names := make([]string, 0, len(params))
	for name := range params {
		names = append(names, name)
	}
	slices.Sort(names)

	var b strings.Builder
	b.WriteString("{")
	for i, name := range names {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, "%q:%s", name, deepSeekDSMLValue(params[name]))
	}
	b.WriteString("}")
	return b.String()
}

func deepSeekDSMLAttribute(attributes, key string) string {
	marker := key + "="
	rest := attributes
	for {
		at := strings.Index(rest, marker)
		if at < 0 {
			return ""
		}
		// The preceding character decides whether this is an attribute of its own
		// or the tail of a longer one, so it is read before the slice moves.
		wholeAttribute := at == 0 || isDSMLAttrBreak(rest[at-1])
		rest = rest[at+len(marker):]
		if !wholeAttribute {
			continue
		}
		if rest == "" {
			return ""
		}
		quote := rest[0]
		if quote != '"' && quote != '\'' {
			return ""
		}
		value, _, ok := strings.Cut(rest[1:], string(quote))
		if !ok {
			return ""
		}
		return value
	}
}

func isDSMLAttrBreak(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

func deepSeekDSMLArguments(body string) string {
	return deepSeekDSMLArgumentsFrom(deepSeekDSMLParameters(body))
}

func deepSeekDSMLParameters(body string) map[string]string {
	params := make(map[string]string)
	rest := body
	for {
		openAt := deepSeekDSMLParameterOpen.FindStringIndex(rest)
		if openAt == nil {
			return params
		}
		rest = rest[openAt[1]:]

		openEnd := strings.Index(rest, ">")
		if openEnd < 0 {
			return params
		}
		attributes := rest[:openEnd]
		rest = rest[openEnd+1:]

		closeAt := deepSeekDSMLParameterClose.FindStringIndex(rest)
		if closeAt == nil {
			return params
		}
		if name := deepSeekDSMLAttribute(attributes, "name"); name != "" {
			params[name] = rest[:closeAt[0]]
		}
		rest = rest[closeAt[1]:]
	}
}

func deepSeekDSMLValue(body string) string {
	encoded, err := json.Marshal(strings.TrimSpace(body))
	if err != nil {
		return `""`
	}
	return string(encoded)
}

type deepSeekDSMLScrubber struct {
	// depth counts unclosed DSML elements while standing inside a block.
	// Positive means the current position is markup being dropped.
	depth int
}

func (s *deepSeekDSMLScrubber) scrub(tail string) (string, int) {
	var out strings.Builder
	off := 0
	for off < len(tail) {
		if s.depth > 0 {
			tag, ok := deepSeekNextDSMLTag(tail[off:])
			if !ok {
				return out.String(), off
			}
			off += tag.end
			s.depth += tag.openDelta
			if s.depth < 0 {
				s.depth = 0
			}
			continue
		}

		openAt := deepSeekDSMLAnyOpen.FindStringIndex(tail[off:])
		closeAt := deepSeekDSMLAnyClose.FindStringIndex(tail[off:])
		var at []int
		switch {
		case openAt != nil && closeAt != nil:
			if openAt[0] < closeAt[0] {
				at = openAt
			} else {
				at = closeAt
			}
		case openAt != nil:
			at = openAt
		case closeAt != nil:
			at = closeAt
		default:
			// A tail that ends in the middle of a possible tag — a lone `<`,
			// `<｜` — must be held back, not emitted, or the first bytes of
			// the markup leak through as text while the rest is skipped. The
			// next fragment decides whether it was markup or prose.
			if cut := dsmlTagPrefixCut(tail[off:]); cut >= 0 {
				return out.String(), off + cut
			}
			out.WriteString(tail[off:])
			return out.String(), len(tail)
		}

		out.WriteString(tail[off : off+at[0]])
		off += at[0]
		tag, ok := deepSeekNextDSMLTag(tail[off:])
		if !ok {
			// The tag is not complete yet; hold from its start.
			return out.String(), off
		}
		if tag.openDelta > 0 {
			s.depth = 1
		}
		off += tag.end
	}
	return out.String(), off
}

func deepSeekDSMLTagPrefix(s string) bool {
	if !strings.HasPrefix(s, "<") {
		return false
	}
	rest := s[1:]
	bars := 0
	for bars < 2 && len(rest) > 0 && (rest[0] == '|' || strings.HasPrefix(rest, "\uFF5C")) {
		if rest[0] == '|' {
			rest = rest[1:]
		} else {
			rest = rest[len("\uFF5C"):]
		}
		bars++
	}
	if bars == 0 && len(rest) > 0 {
		return false
	}
	rest = trimDSMLSpace(rest, 4)
	const dsml = "DSML"
	n := len(rest)
	if n > len(dsml) {
		n = len(dsml)
	}
	if n > 0 && rest[:n] != dsml[:n] {
		return false
	}
	rest = rest[n:]
	if n < len(dsml) {
		return true
	}
	rest = trimDSMLSpace(rest, 4)
	bars = 0
	for bars < 2 && len(rest) > 0 && (rest[0] == '|' || strings.HasPrefix(rest, "\uFF5C")) {
		if rest[0] == '|' {
			rest = rest[1:]
		} else {
			rest = rest[len("\uFF5C"):]
		}
		bars++
	}
	return len(rest) == 0
}

func trimDSMLSpace(s string, max int) string {
	n := 0
	for n < max && len(s) > 0 && (s[0] == ' ' || s[0] == '\t' || s[0] == '\n' || s[0] == '\r') {
		s = s[1:]
		n++
	}
	return s
}

func dsmlTagPrefixCut(s string) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == '<' && deepSeekDSMLTagPrefix(s[i:]) {
			return i
		}
	}
	return -1
}

type deepSeekDSMLTag struct {
	openDelta int // +1 opening, -1 closing
	end       int // offset just past the tag's `>`
}

func deepSeekNextDSMLTag(text string) (deepSeekDSMLTag, bool) {
	open := deepSeekDSMLAnyOpen.FindStringIndex(text)
	close := deepSeekDSMLAnyClose.FindStringIndex(text)
	var start int
	switch {
	case open != nil && close != nil:
		if open[0] < close[0] {
			start = open[0]
		} else {
			start = close[0]
		}
	case open != nil:
		start = open[0]
	case close != nil:
		start = close[0]
	default:
		return deepSeekDSMLTag{}, false
	}
	tagEnd := strings.Index(text[start:], ">")
	if tagEnd < 0 {
		return deepSeekDSMLTag{}, false
	}
	openDelta := 1
	if len(text) > start+1 && text[start+1] == '/' {
		openDelta = -1
	}
	return deepSeekDSMLTag{openDelta: openDelta, end: start + tagEnd + 1}, true
}

func deepSeekStripDSML(text string) string {
	if !deepSeekHasDSML(text) {
		return text
	}
	var scrubber deepSeekDSMLScrubber
	clean, _ := scrubber.scrub(text)
	// The element is gone, and with it the whitespace that hugged it.
	return strings.TrimSpace(clean)
}

func deepSeekDSMLInvokeCount(text string) int {
	return len(deepSeekDSMLInvokeOpen.FindAllStringIndex(text, -1))
}
