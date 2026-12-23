package clientconfig

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	toml "github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

type tomlKeyValue struct {
	tablePath []string // enclosing [table], empty at the root
	fullPath  []string // tablePath + dotted key parts
	key       string
	valStart  int
	valEnd    int
	valKind   unstable.Kind
	multiLine bool
}

type tomlSection struct {
	path        []string
	arrayTable  bool
	headerStart int
	headerEnd   int
}

type tomlDoc struct {
	kvs      []tomlKeyValue
	sections []tomlSection
}

const bomLen = 3

func hasBOM(src []byte) bool {
	return len(src) >= bomLen && src[0] == 0xef && src[1] == 0xbb && src[2] == 0xbf
}

func parseableTOML(src []byte) []byte {
	if !hasBOM(src) {
		return src
	}
	out := append([]byte(nil), src...)
	copy(out, "   ")
	return out
}

func collectTOML(src []byte) (*tomlDoc, error) {
	buf := parseableTOML(src)
	var scratch any
	if err := toml.Unmarshal(buf, &scratch); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrParseFailure, err)
	}
	return scanTOML(buf, src)
}

func scanTOML(buf, src []byte) (*tomlDoc, error) {
	p := &unstable.Parser{KeepComments: true}
	p.Reset(buf)
	doc := &tomlDoc{}
	var cur []string
	for p.NextExpression() {
		n := p.Expression()
		switch n.Kind {
		case unstable.Table, unstable.ArrayTable:
			path, first, last := tomlKeyParts(n)
			if len(path) == 0 {
				return nil, fmt.Errorf("%w: table without a name", ErrParseFailure)
			}
			cur = path
			s := tomlSection{path: path, arrayTable: n.Kind == unstable.ArrayTable}
			if !s.arrayTable {
				s.headerStart, s.headerEnd = tomlHeaderRange(src, first, last)
			}
			doc.sections = append(doc.sections, s)
		case unstable.KeyValue:
			parts, _, _ := tomlKeyParts(n)
			if len(parts) == 0 {
				return nil, fmt.Errorf("%w: key without a name", ErrParseFailure)
			}
			v := n.Value()
			kv := tomlKeyValue{
				tablePath: append([]string(nil), cur...),
				fullPath:  append(append([]string(nil), cur...), parts...),
				key:       parts[len(parts)-1],
				valStart:  int(v.Raw.Offset),
				valEnd:    int(v.Raw.Offset + v.Raw.Length),
				valKind:   v.Kind,
			}
			if v.Kind == unstable.String {
				kv.multiLine = isTOMLMultiLine(src, kv.valStart)
			}
			doc.kvs = append(doc.kvs, kv)
		}
	}
	if err := p.Error(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrParseFailure, err)
	}
	return doc, nil
}

func tomlKeyParts(n *unstable.Node) (parts []string, first, last int) {
	first = -1
	it := n.Key()
	for it.Next() {
		k := it.Node()
		parts = append(parts, string(k.Data))
		if first < 0 {
			first = int(k.Raw.Offset)
		}
		last = int(k.Raw.Offset + k.Raw.Length)
	}
	return parts, first, last
}

func tomlHeaderRange(src []byte, first, last int) (int, int) {
	start := first
	for start > 0 && src[start-1] != '[' {
		start--
	}
	if start == 0 {
		return first, last
	}
	end := last
	for end < len(src) && src[end] != ']' {
		end++
	}
	if end < len(src) {
		end++
	}
	return start - 1, end
}

func isTOMLMultiLine(src []byte, off int) bool {
	if off < 0 || off+3 > len(src) {
		return false
	}
	t := string(src[off : off+3])
	return t == `"""` || t == `'''`
}

func tomlKey(s string) string {
	if s == "" {
		return tomlQuote(s)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		bare := c == '-' || c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !bare {
			return tomlQuote(s)
		}
	}
	return s
}

func tomlJoinKey(path []string) string {
	out := make([]string, len(path))
	for i, p := range path {
		out[i] = tomlKey(p)
	}
	return strings.Join(out, ".")
}

func patchTOML(src []byte, e Edit) ([]byte, error) {
	doc, err := collectTOML(src)
	if err != nil {
		return nil, err
	}
	key := e.KeyPath[len(e.KeyPath)-1]
	sectionPath := e.KeyPath[:len(e.KeyPath)-1]

	for _, kv := range doc.kvs {
		if !samePath(kv.fullPath, e.KeyPath) {
			continue
		}
		if e.Delete {
			return verifyTOMLRemoved(removeTOMLLine(src, kv, kv.tablePath), e)
		}
		if e.ValueJSON != "" {
			// A scalar ValueJSON (an integer, for codex's model_context_window
			// and friends) is written raw. TOML has no container form this
			// package will write: inline tables are refused as unstable above,
			// so a caller that set ValueJSON to a collection for TOML asked
			// for something the format path cannot honour.
			if tomlScalarLiteral(e.ValueJSON) != nil {
				return nil, fmt.Errorf("%w: TOML writes no container value", ErrUnsupportedStructure)
			}
			return verifyTOML(splice(src, kv.valStart, kv.valEnd, []byte(strings.TrimSpace(e.ValueJSON))), e)
		}
		switch {
		case kv.valKind == unstable.Array || kv.valKind == unstable.InlineTable:
			return nil, fmt.Errorf("%w: value of %q is a %s", ErrUnsupportedStructure, key, kv.valKind)
		case kv.multiLine:
			return nil, fmt.Errorf("%w: value of %q is a multi-line string", ErrUnsupportedStructure, key)
		}
		return verifyTOML(splice(src, kv.valStart, kv.valEnd, []byte(tomlQuote(e.Value))), e)
	}
	if e.Delete {
		return nil, fmt.Errorf("%w: %q", ErrKeyNotFound, strings.Join(e.KeyPath, "."))
	}

	for _, s := range doc.sections {
		if samePath(s.path, e.KeyPath) {
			return nil, fmt.Errorf("%w: %q is a table", ErrUnsupportedStructure, key)
		}
		if s.arrayTable && samePath(s.path, sectionPath) {
			return nil, fmt.Errorf("%w: %q is an array of tables", ErrUnsupportedStructure, key)
		}
	}
	if !e.CreateIfMissing {
		return nil, fmt.Errorf("%w: %q", ErrKeyNotFound, strings.Join(e.KeyPath, "."))
	}
	// A container ValueJSON spliced raw reads back as a valid TOML inline
	// table, so unlike the replace path the read-back cannot catch it here.
	if e.ValueJSON != "" && tomlScalarLiteral(e.ValueJSON) != nil {
		return nil, fmt.Errorf("%w: TOML writes no container value", ErrUnsupportedStructure)
	}
	// Every remaining path inserts a key. A key whose name an existing dotted
	// key already uses as a table — "a.b = 1" and then "a = ..." — parses as
	// the document it is, not as the one the caller asked for, and appending
	// it produces a file TOML itself rejects. The strict parser used to say so
	// on the output; it no longer runs there, so the refusal is here.
	if err := tomlCreateConflict(doc, e.KeyPath); err != nil {
		return nil, err
	}
	if len(sectionPath) == 0 {
		return verifyTOML(insertTOMLRootKey(src, doc, key, tomlEditLiteral(e)), e)
	}
	if idx := tomlFindSection(doc, sectionPath); idx >= 0 {
		return verifyTOML(insertTOMLKey(src, doc, idx, sectionPath, key, tomlEditLiteral(e)), e)
	}
	for _, kv := range doc.kvs {
		if len(kv.fullPath) > len(sectionPath) && samePath(kv.fullPath[:len(sectionPath)], sectionPath) {
			return nil, fmt.Errorf("%w: %q exists only as a dotted key",
				ErrUnsupportedStructure, strings.Join(sectionPath, "."))
		}
	}
	return verifyTOML(appendTOMLSection(src, sectionPath, key, tomlEditLiteral(e)), e)
}

func tomlEditLiteral(e Edit) string {
	if e.ValueJSON != "" {
		return strings.TrimSpace(e.ValueJSON)
	}
	return tomlQuote(e.Value)
}

func tomlScalarLiteral(s string) error {
	t := strings.TrimSpace(s)
	if t == "" {
		return errors.New("empty literal")
	}
	if strings.ContainsAny(t, "[]{}\"'\n") {
		return errors.New("not a bare scalar")
	}
	if _, err := strconv.ParseInt(t, 10, 64); err == nil {
		return nil
	}
	if t == "true" || t == "false" {
		return nil
	}
	return errors.New("unsupported literal")
}

func tomlCreateConflict(doc *tomlDoc, fullPath []string) error {
	for _, kv := range doc.kvs {
		// Either side may be the shorter one. "a.b = 1" then "a": the new key
		// takes a name a table already owns. "a = 1" then "a.b": the new key
		// would live inside a scalar. Both produce a file TOML rejects.
		if len(kv.fullPath) < len(fullPath) && samePath(kv.fullPath, fullPath[:len(kv.fullPath)]) {
			return fmt.Errorf("%w: %q exists only as a dotted key",
				ErrUnsupportedStructure, strings.Join(fullPath, "."))
		}
		if len(fullPath) < len(kv.fullPath) && samePath(fullPath, kv.fullPath[:len(fullPath)]) {
			return fmt.Errorf("%w: %q is already a value, not a table",
				ErrUnsupportedStructure, strings.Join(fullPath, "."))
		}
	}
	return nil
}

func removeTOMLLine(src []byte, kv tomlKeyValue, tablePath []string) []byte {
	start := lineStartOf(src, kv.valStart)
	end := lineEnd(src, kv.valEnd)
	if end < len(src) && src[end] == '\r' {
		end++
	}
	if end < len(src) && src[end] == '\n' {
		end++
	}
	out := splice(src, start, end, nil)
	return dropEmptyTOMLTables(out, tablePath)
}

func dropEmptyTOMLTables(src []byte, tablePath []string) []byte {
	for len(tablePath) > 0 {
		doc, err := scanTOML(parseableTOML(src), src)
		if err != nil {
			return src
		}
		// Anything still inside this table — a key or a child table — means the
		// header has to stay.
		occupied := false
		for _, kv := range doc.kvs {
			if len(kv.fullPath) > len(tablePath) && samePath(kv.fullPath[:len(tablePath)], tablePath) {
				occupied = true
				break
			}
		}
		for _, s := range doc.sections {
			if len(s.path) > len(tablePath) && samePath(s.path[:len(tablePath)], tablePath) {
				occupied = true
				break
			}
		}
		if occupied {
			return src
		}
		idx := tomlFindSection(doc, tablePath)
		if idx < 0 {
			return src
		}
		start := doc.sections[idx].headerStart
		end := doc.sections[idx].headerEnd
		if end < len(src) && src[end] == '\r' {
			end++
		}
		if end < len(src) && src[end] == '\n' {
			end++
		}
		src = splice(src, start, end, nil)
		tablePath = tablePath[:len(tablePath)-1]
	}
	return src
}

func verifyTOMLRemoved(out []byte, e Edit) ([]byte, error) {
	doc, err := scanTOML(parseableTOML(out), out)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInternalInconsistency, err)
	}
	for _, kv := range doc.kvs {
		if samePath(kv.fullPath, e.KeyPath) {
			return nil, fmt.Errorf("%w: %q is still present after delete",
				ErrInternalInconsistency, strings.Join(e.KeyPath, "."))
		}
	}
	return out, nil
}

func tomlFindSection(doc *tomlDoc, path []string) int {
	for i, s := range doc.sections {
		if !s.arrayTable && samePath(s.path, path) {
			return i
		}
	}
	return -1
}

func insertTOMLKey(src []byte, doc *tomlDoc, idx int, sectionPath []string, key, val string) []byte {
	at := lineEnd(src, doc.sections[idx].headerEnd)
	for _, kv := range doc.kvs {
		if !samePath(kv.tablePath, sectionPath) {
			continue
		}
		if le := lineEnd(src, kv.valEnd); le > at {
			at = le
		}
	}
	line := tomlKey(key) + " = " + val + newlineFor(src)
	return splice(src, at, at, []byte(line))
}

func insertTOMLRootKey(src []byte, doc *tomlDoc, key, val string) []byte {
	at := 0
	if len(doc.sections) > 0 {
		at = lineStartOf(src, doc.sections[0].headerStart)
	}
	line := tomlKey(key) + " = " + val + newlineFor(src)
	return splice(src, at, at, []byte(line))
}

func appendTOMLSection(src []byte, sectionPath []string, key, val string) []byte {
	nl := newlineFor(src)
	out := append([]byte(nil), src...)
	if len(out) > 0 {
		if out[len(out)-1] != '\n' {
			out = append(out, nl...)
		}
		if !endsWithBlankLine(out) {
			out = append(out, nl...)
		}
	}
	out = append(out, "["+tomlJoinKey(sectionPath)+"]"+nl...)
	out = append(out, tomlKey(key)+" = "+val+nl...)
	return out
}

func verifyTOML(out []byte, e Edit) ([]byte, error) {
	buf := parseableTOML(out)
	doc, err := scanTOML(buf, out)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInternalInconsistency, err)
	}
	for _, kv := range doc.kvs {
		if !samePath(kv.fullPath, e.KeyPath) {
			continue
		}
		if kv.valStart < 0 || kv.valEnd > len(out) || kv.valStart >= kv.valEnd {
			return nil, fmt.Errorf("%w: %q has no byte range", ErrInternalInconsistency, strings.Join(e.KeyPath, "."))
		}
		want := tomlQuote(e.Value)
		if e.ValueJSON != "" {
			want = strings.TrimSpace(e.ValueJSON)
		}
		if got := string(out[kv.valStart:kv.valEnd]); got != want {
			return nil, fmt.Errorf("%w: %q reads back as %s", ErrInternalInconsistency, strings.Join(e.KeyPath, "."), got)
		}
		return out, nil
	}
	return nil, fmt.Errorf("%w: %q is absent after the patch", ErrInternalInconsistency, strings.Join(e.KeyPath, "."))
}
