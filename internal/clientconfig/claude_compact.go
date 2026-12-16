package clientconfig

import (
	"strconv"
	"strings"
)

// The compact-model preference Claude Code carries per client
// (upstream decolua/9router@ad5ba898): the CLI sends its conversation-
// compaction turns to a model the operator names, and the only header it lets
// an operator add is ANTHROPIC_CUSTOM_HEADERS — so the preference is written
// as one line of that value. The gateway reads the same line back
// (internal/handlers/chat claudeCompactModel) and serves only the turns Claude
// Code marked as compaction.

const (
	// claudeCompactHeader mirrors the wire header name of the same value.
	claudeCompactHeader = "x-9router-compact-model"
	// claudeCustomHeadersEnv is the only env key Claude Code forwards
	// verbatim, which is what makes it the carrier for the preference.
	claudeCustomHeadersEnv = "ANTHROPIC_CUSTOM_HEADERS"
	// claudeGatewayHintsEnv is what makes Claude Code send the headers the
	// compact preference needs; the CLI only forwards them with it on.
	claudeGatewayHintsEnv = "CLAUDE_CODE_GATEWAY_HINT_HEADERS"
	// claudePrecomputeKey is the CLI's background precomputation of the next
	// compaction, which a separate compact model cannot use.
	claudePrecomputeKey = "precomputeCompactionEnabled"
	// claudeCompactRestoreKey records what the compact settings displaced, so
	// removing the override restores the file instead of leaving ours behind.
	claudeCompactRestoreKey = "_9routerCompactRestore"
)

// claudeCompactState is what the settings file holds today.
type claudeCompactState struct {
	customHeaders string
	hints         string
	hintsSet      bool
	precompute    bool
	precomputeSet bool

	compactModel string
	compactSet   bool

	restoreHints         string
	restoreHintsSet      bool
	restorePrecompute    bool
	restorePrecomputeSet bool
	hasRestore           bool
}

// claudeReadState reads the compact-relevant members of the settings file. A
// missing, unreadable or unparseable file answers the zero state, which every
// caller below reads as "nothing to preserve and nothing to undo".
func claudeReadState(file TargetFile) claudeCompactState {
	var st claudeCompactState
	p, root, b, err := claudeParse(file)
	if err != nil {
		return st
	}
	if env := findJSONMember(root, "env"); env != nil && env.val != nil && env.val.kind == jLBrace {
		if v, ok := claudeStringMember(p, b, env.val, claudeCustomHeadersEnv); ok {
			st.customHeaders = v
			st.compactModel, _ = claudeSplitCustomHeaders(v)
			st.compactSet = st.compactModel != ""
		}
		if v, ok := claudeStringMember(p, b, env.val, claudeGatewayHintsEnv); ok {
			st.hints, st.hintsSet = v, true
		}
	}
	if v, ok := claudeBoolMember(p, b, root, claudePrecomputeKey); ok {
		st.precompute, st.precomputeSet = v, true
	}
	if rec := findJSONMember(root, claudeCompactRestoreKey); rec != nil && rec.val != nil && rec.val.kind == jLBrace {
		st.hasRestore = true
		if v, ok := claudeStringMember(p, b, rec.val, "hints"); ok {
			st.restoreHints, st.restoreHintsSet = v, true
		}
		if v, ok := claudeBoolMember(p, b, rec.val, "precompute"); ok {
			st.restorePrecompute, st.restorePrecomputeSet = v, true
		}
	}
	return st
}

// claudeParse parses the settings file through the same guard the write path
// uses.
func claudeParse(file TargetFile) (*jsonParser, *jsonNode, []byte, error) {
	g, err := resolveGuard(file.Dir, relFromDir(file.Dir, file.Path))
	if err != nil {
		return nil, nil, nil, err
	}
	b, err := readThroughGuard(g)
	if err != nil || len(b) == 0 {
		return nil, nil, nil, err
	}
	p, root, err := parseJSONC(b)
	if err != nil {
		return nil, nil, nil, err
	}
	return p, root, b, nil
}

// claudeStringMember reads one string member of an object node.
func claudeStringMember(p *jsonParser, b []byte, obj *jsonNode, key string) (string, bool) {
	m := findJSONMember(obj, key)
	if m == nil || m.val == nil || m.val.kind != jString || m.val.tok >= len(p.toks) {
		return "", false
	}
	tok := p.toks[m.val.tok]
	if tok.off+tok.len > len(b) {
		return "", false
	}
	str, err := decodeJSONString(b[tok.off : tok.off+tok.len])
	if err != nil {
		return "", false
	}
	return str, true
}

// claudeBoolMember reads one boolean member of an object node.
func claudeBoolMember(p *jsonParser, b []byte, obj *jsonNode, key string) (bool, bool) {
	m := findJSONMember(obj, key)
	if m == nil || m.val == nil || m.val.kind != jScalar || m.val.tok >= len(p.toks) {
		return false, false
	}
	tok := p.toks[m.val.tok]
	if tok.off+tok.len > len(b) {
		return false, false
	}
	switch raw := string(b[tok.off:tok.end()]); raw {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	return false, false
}

// claudeSplitCustomHeaders pulls the compact-model line out of an
// ANTHROPIC_CUSTOM_HEADERS value, returning the model it names and every other
// line, so a header the user wrote by hand survives the write. Upstream
// readCompactHeaders.
func claudeSplitCustomHeaders(raw string) (model, other string) {
	kept := make([]string, 0, 4)
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		name, value, ok := strings.Cut(line, ":")
		if !ok || !strings.EqualFold(strings.TrimSpace(name), claudeCompactHeader) {
			if strings.TrimSpace(line) != "" {
				kept = append(kept, line)
			}
			continue
		}
		model = strings.TrimSpace(value)
	}
	return model, strings.Join(kept, "\n")
}

// claudeCompactApplyEdits writes the compact-model preference: the header line
// Claude Code forwards, the hints flag that makes it forward anything, and the
// precomputation switch a separate compact model cannot use. Upstream
// claudeCompactConfig.
func claudeCompactApplyEdits(file TargetFile, model string) []Edit {
	st := claudeReadState(file)
	_, other := claudeSplitCustomHeaders(st.customHeaders)
	line := claudeCompactHeader + ": " + model
	headers := line
	if other != "" {
		headers = other + "\n" + line
	}
	edits := []Edit{
		{KeyPath: []string{"env", claudeCustomHeadersEnv}, Value: headers, CreateIfMissing: true},
		{KeyPath: []string{"env", claudeGatewayHintsEnv}, Value: "1", CreateIfMissing: true},
		{KeyPath: []string{claudePrecomputeKey}, ValueJSON: "false", CreateIfMissing: true},
	}
	// An existing record wins: it names what the FIRST compact apply
	// displaced, which is what the user had before any of ours.
	if !st.hasRestore {
		if rec := claudeCompactRestoreJSON(st); rec != "" {
			edits = append(edits, Edit{KeyPath: []string{claudeCompactRestoreKey}, ValueJSON: rec, CreateIfMissing: true})
		}
	}
	return edits
}

// claudeCompactRestoreJSON renders the restore record for the values this
// apply displaces, omitting the ones the file does not hold — an absent value
// is recorded as "delete on restore", not as the empty string.
func claudeCompactRestoreJSON(st claudeCompactState) string {
	parts := make([]string, 0, 2)
	if st.hintsSet {
		parts = append(parts, `"hints":`+jsoncQuote(st.hints))
	}
	if st.precomputeSet {
		parts = append(parts, `"precompute":`+strconv.FormatBool(st.precompute))
	}
	if len(parts) == 0 {
		return ""
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// claudeCompactClearEdits removes the compact-model preference and restores
// what it displaced. A value the user changed since the apply is theirs: the
// restore only lands on what is still exactly what we wrote. Upstream
// setCompactModel's removal branch.
func claudeCompactClearEdits(file TargetFile) []Edit {
	st := claudeReadState(file)
	if !st.compactSet && !st.hasRestore {
		return nil
	}
	_, other := claudeSplitCustomHeaders(st.customHeaders)
	var edits []Edit
	if other != "" {
		edits = append(edits, Edit{KeyPath: []string{"env", claudeCustomHeadersEnv}, Value: other})
	} else {
		edits = append(edits, Edit{KeyPath: []string{"env", claudeCustomHeadersEnv}, Delete: true})
	}
	if !st.hasRestore {
		return edits
	}
	if st.hints == "1" {
		if st.restoreHintsSet {
			edits = append(edits, Edit{KeyPath: []string{"env", claudeGatewayHintsEnv}, Value: st.restoreHints})
		} else {
			edits = append(edits, Edit{KeyPath: []string{"env", claudeGatewayHintsEnv}, Delete: true})
		}
	}
	if st.precomputeSet && !st.precompute {
		if st.restorePrecomputeSet {
			edits = append(edits, Edit{KeyPath: []string{claudePrecomputeKey}, ValueJSON: strconv.FormatBool(st.restorePrecompute)})
		} else {
			edits = append(edits, Edit{KeyPath: []string{claudePrecomputeKey}, Delete: true})
		}
	}
	edits = append(edits, Edit{KeyPath: []string{claudeCompactRestoreKey}, Delete: true})
	return edits
}
