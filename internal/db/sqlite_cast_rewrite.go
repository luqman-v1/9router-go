package db

import "strings"

// rewriteSQLiteCastQuery rewrites SQLite's CAST(json_extract(...) AS INTEGER|REAL)
// into a call to the PostgreSQL shims sqlite_int / sqlite_real.
//
// The rewrite exists because SQLite's CAST coerces where PostgreSQL's rejects:
// a JSON boolean, a real written as text, or a string with a leading number
// ('38abc') all cast on SQLite and all raise SQLSTATE 22P02 on PG. Those
// values reach the cached-token and latency aggregations from rows the gateway
// itself wrote, so the class had to be closed at the shared layer rather than
// at each of the ~40 call sites across six files — the same reason json_set is
// bridged here (rewriteJSONSetQuery) instead of at its callers. Only casts over
// a json_extract call are rewritten; a CAST over a column is unchanged.
//
// The rewrite runs on the PostgreSQL connector only (rebindQuery is called
// from the wrapped pgx connection), so every SQLite statement this repository
// issues stays byte-for-byte what it was.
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

// sqliteCastAt renders the CAST(json_extract(...) AS INTEGER|REAL) call that
// opens at start as its shim call, returning the end index of the consumed
// span. ok is false for any CAST that is not over json_extract with an
// INTEGER or REAL target, which the caller leaves untouched.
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

// rewriteLikeQuery rewrites SQLite's LIKE into PostgreSQL's ILIKE. SQLite's
// LIKE is case-insensitive for ASCII and PostgreSQL's is case-sensitive, so a
// query written against the default engine changes its answer when it reaches
// PG — the audit trail's substring search is the reachable case. ILIKE keeps
// the two engines answering the same rows; ESCAPE clauses carry over
// unchanged. Runs on the PostgreSQL connector only.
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

// matchParen returns the index of the ')' that closes the '('-delimited group
// opening at open, or -1 when the group is unterminated. String literals are
// skipped so a ')' inside one does not close the group.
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

// sqliteLiteralEnd returns the index just past the single-quoted literal that
// opens at start (query[start] == '\”), honouring the ” escape.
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

// skipSpaces returns the first index at or after pos that is not SQL
// whitespace.
func skipSpaces(query string, pos int) int {
	for pos < len(query) && (query[pos] == ' ' || query[pos] == '\t' || query[pos] == '\n' || query[pos] == '\r') {
		pos++
	}
	return pos
}

// hasWordFold reports whether the case-insensitive word word starts at pos and
// is not part of a longer identifier.
func hasWordFold(query string, pos int, word string) bool {
	if pos+len(word) > len(query) {
		return false
	}
	if !strings.EqualFold(query[pos:pos+len(word)], word) {
		return false
	}
	return pos+len(word) == len(query) || !isIdentByte(query[pos+len(word)])
}

// hasPrefixFold reports whether s starts with prefix, ignoring ASCII case.
func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

// containsFold reports whether s contains sub, ignoring ASCII case.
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
