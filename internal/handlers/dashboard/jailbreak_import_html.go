package dashboard

import (
	"strings"
)

// htmlToText reduces a page to its readable text: script, style and the whole
// head are dropped, block boundaries become newlines, entities are decoded,
// and runs of blank lines collapse. It is deliberately not a parser — it is
// enough to turn a documentation URL into something usable as a prompt.
func htmlToText(s string) string {
	var b strings.Builder
	skip := 0 // depth inside script/style
	for i := 0; i < len(s); {
		if s[i] != '<' {
			if skip == 0 {
				b.WriteByte(s[i])
			}
			i++
			continue
		}
		end := strings.IndexByte(s[i:], '>')
		if end < 0 {
			break
		}
		name, closing, selfClosing := parseHTMLTag(s[i+1 : i+end])
		i += end + 1
		if !closing && !selfClosing && (name == "script" || name == "style" || name == "head") {
			skip++
			continue
		}
		if closing && (name == "script" || name == "style" || name == "head") {
			if skip > 0 {
				skip--
			}
			continue
		}
		if skip > 0 {
			continue
		}
		if name == "br" || (closing && isBlockBreakTag(name)) {
			b.WriteByte('\n')
		}
	}
	out := htmlUnescape(b.String())
	// Collapse the blank runs the tag stripping leaves behind.
	lines := strings.Split(out, "\n")
	kept := make([]string, 0, len(lines))
	blank := false
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "" {
			if blank {
				continue
			}
			blank = true
			kept = append(kept, "")
			continue
		}
		blank = false
		kept = append(kept, t)
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

// parseHTMLTag extracts the lowercase tag name and closing/self-closing flags
// from the inner text between '<' and '>'.
func parseHTMLTag(raw string) (name string, closing, selfClosing bool) {
	t := strings.TrimSpace(raw)
	if t == "" || t[0] == '!' || t[0] == '?' {
		return "", false, false
	}
	if t[0] == '/' {
		closing = true
		t = strings.TrimSpace(t[1:])
	} else if strings.HasSuffix(t, "/") {
		selfClosing = true
		t = strings.TrimSpace(strings.TrimSuffix(t, "/"))
	}
	for idx := 0; idx < len(t); idx++ {
		c := t[idx]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '/' {
			return strings.ToLower(t[:idx]), closing, selfClosing
		}
	}
	return strings.ToLower(t), closing, selfClosing
}

func isBlockBreakTag(name string) bool {
	switch name {
	case "p", "div", "li", "tr", "header", "section", "article":
		return true
	default:
		return len(name) == 2 && name[0] == 'h' && name[1] >= '1' && name[1] <= '6'
	}
}

// htmlUnescape decodes the entities a page is likely to carry. It is a small
// table rather than a dependency, because the input is a prompt and not a
// document that needs the full set.
func htmlUnescape(s string) string {
	repl := strings.NewReplacer(
		"&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", `"`, "&#39;", "'",
		"&apos;", "'", "&nbsp;", " ", "&#x2F;", "/", "&#47;", "/",
	)
	return repl.Replace(s)
}
