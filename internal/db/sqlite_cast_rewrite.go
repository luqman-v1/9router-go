package db

import "strings"

func rewriteSQLiteCastQuery(query string) string {
	if !containsFold(query, "CAST(") {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + 32)
	i := 0
	for i < len(query) {
		c := query[i]
		if c == '\'' {
			end := sqliteLiteralEnd(query, i)
			b.WriteString(query[i:end])
			i = end
			continue
		}
		if (c == 'C' || c == 'c') && hasPrefixFold(query[i:], "CAST(") && (i == 0 || !isIdentByte(query[i-1])) {
			if rewritten, end, ok := sqliteCastAt(query, i); ok {
				b.WriteString(rewritten)
				i = end
				continue
			}
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

func sqliteCastAt(query string, start int) (rewritten string, end int, ok bool) {
	const cast = "CAST("
	open := start + len(cast)
	closing := matchParen(query, open)
	if closing < 0 {
		return "", start, false
	}
	// The casted expression must be exactly one json_extract(...) call, then
	// the AS <type> target, then nothing else before the CAST's close.
	const jx = "json_extract("
	if open+len(jx) > len(query) || !strings.EqualFold(query[open:open+len(jx)], jx) {
		return "", start, false
	}
	jxClose := matchParen(query, open+len(jx))
	if jxClose < 0 {
		return "", start, false
	}
	pos := skipSpaces(query, jxClose+1)
	if !hasWordFold(query, pos, "AS") {
		return "", start, false
	}
	pos = skipSpaces(query, pos+len("AS"))
	for _, target := range []struct{ name, shim string }{
		{"INTEGER", "sqlite_int"},
		{"REAL", "sqlite_real"},
	} {
		if !hasWordFold(query, pos, target.name) {
			continue
		}
		if strings.TrimSpace(query[pos+len(target.name):closing]) != "" {
			return "", start, false
		}
		return target.shim + "(" + query[open:jxClose+1] + ")", closing + 1, true
	}
	return "", start, false
}

func rewriteLikeQuery(query string) string {
	const like = "LIKE"
	if !strings.Contains(query, like) && !strings.Contains(query, "like") {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + 8)
	i := 0
	for i < len(query) {
		c := query[i]
		if c == '\'' {
			end := sqliteLiteralEnd(query, i)
			b.WriteString(query[i:end])
			i = end
			continue
		}
		if (c == 'L' || c == 'l') && (i == 0 || !isIdentByte(query[i-1])) {
			// Already-insensitive ILIKE is copied verbatim, never doubled.
			if hasWordFold(query, i, "ILIKE") {
				b.WriteString(query[i : i+len("ILIKE")])
				i += len("ILIKE")
				continue
			}
			if hasWordFold(query, i, like) {
				b.WriteString("ILIKE")
				i += len(like)
				continue
			}
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

func matchParen(query string, open int) int {
	depth := 0
	for i := open; i < len(query); i++ {
		switch query[i] {
		case '\'':
			i = sqliteLiteralEnd(query, i) - 1
		case '(':
			depth++
		case ')':
			if depth == 0 {
				return i
			}
			depth--
		}
	}
	return -1
}

func sqliteLiteralEnd(query string, start int) int {
	for i := start + 1; i < len(query); i++ {
		if query[i] != '\'' {
			continue
		}
		if i+1 < len(query) && query[i+1] == '\'' {
			i++
			continue
		}
		return i + 1
	}
	return len(query)
}

func skipSpaces(query string, pos int) int {
	for pos < len(query) && (query[pos] == ' ' || query[pos] == '\t' || query[pos] == '\n' || query[pos] == '\r') {
		pos++
	}
	return pos
}

func hasWordFold(query string, pos int, word string) bool {
	if pos+len(word) > len(query) {
		return false
	}
	if !strings.EqualFold(query[pos:pos+len(word)], word) {
		return false
	}
	return pos+len(word) == len(query) || !isIdentByte(query[pos+len(word)])
}

func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

func containsFold(s, sub string) bool {
	return len(s) >= len(sub) && indexFold(s, sub) >= 0
}

func indexFold(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if strings.EqualFold(s[i:i+len(sub)], sub) {
			return i
		}
	}
	return -1
}
