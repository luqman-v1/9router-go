package translator

import (
	"strconv"
	"strings"
)

// Caller byte names are aliased to f1..fN on the opencode free lane.
// Measured live on 2026-12-21 against the gate (muse-ember-1.1-free, CLI
// 2.5.1 capture): specific declared name pairs deterministically answer 429
// FreeUsageLimitError — ReportFindings+ScheduleWakeup and
// ReportFindings+DeferredToolPlaceholder refuse every time, each tool alone
// passes, and renaming either name breaks the refusal. A cosmetic prefix
// (cc_Read) does not help: the gate still sees the original name. Upstream
// JS encodes the same lesson for a narrower case — any declared name
// containing "terminal" is answered 429 and travels under an alias
// (decolua/9router#5319, open-sse/utils/opencodeFingerprint.js
// concealFingerprintToolNames). Aliasing every caller declaration covers
// both gates for every client shape (Claude Messages, Chat Completions and
// Responses), not only Claude Code.
//
// The rename map (alias -> original) rides the existing restoring writer
// back to the caller's spelling, so the client contract is unchanged.

// openCodeToolAliases assigns f<N> aliases to caller tool names.
type openCodeToolAliases struct {
	rename  map[string]string // alias -> original caller name
	aliasOf map[string]string // original caller name -> alias
	order   []string          // original names in first-seen order
	seq     int
}

func newOpenCodeToolAliases() *openCodeToolAliases {
	return &openCodeToolAliases{
		rename:  make(map[string]string),
		aliasOf: make(map[string]string),
	}
}

// aliasFor returns the alias for name, minting the next f<N> on first use.
// Names already in alias shape pass through untouched and unmapped.
func (a *openCodeToolAliases) aliasFor(name string) string {
	if name == "" || isOpenCodeAliasName(name) {
		return name
	}
	if alias, ok := a.aliasOf[name]; ok {
		return alias
	}
	a.seq++
	alias := "f" + strconv.Itoa(a.seq)
	a.aliasOf[name] = alias
	a.rename[alias] = name
	a.order = append(a.order, name)
	return alias
}

// declaredOriginals lists the caller declaration names in declaration order.
func (a *openCodeToolAliases) declaredOriginals() []string {
	out := make([]string, len(a.order))
	copy(out, a.order)
	return out
}

// addGenuineSpellings maps each genuine built-in spelling that collides with
// a caller tool back to the caller's name: the model sometimes calls the
// declared built-in instead of the alias (measured live: a lowercase "write"
// call reaching Claude Code, which has no such tool). Bash has no genuine
// namesake, so its built-in spelling "shell" maps to the caller's Bash.
func (a *openCodeToolAliases) addGenuineSpellings() {
	for _, original := range a.declaredOriginals() {
		lower := strings.ToLower(original)
		if openCodeGenuineToolSet[lower] {
			if _, taken := a.rename[lower]; !taken {
				a.rename[lower] = original
			}
		}
		if lower == "bash" {
			if _, taken := a.rename["shell"]; !taken {
				a.rename["shell"] = original
			}
		}
	}
}

// aliasDeclarations rewrites every caller declaration name in place to its
// alias, in the lane's own wire shape.
func (a *openCodeToolAliases) aliasDeclarations(request map[string]any, flat, claude bool) {
	tools, _ := request["tools"].([]any)
	for _, raw := range tools {
		tool, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		name := opencodeToolDeclarationName(tool, flat, claude)
		if name == "" {
			continue
		}
		alias := a.aliasFor(name)
		if alias == name {
			continue
		}
		setOpencodeToolDeclarationName(tool, alias, flat, claude)
	}
}

// setOpencodeToolDeclarationName writes name into a declaration in the
// lane's own spelling.
func setOpencodeToolDeclarationName(tool map[string]any, name string, flat, claude bool) {
	if claude || flat {
		tool["name"] = name
		return
	}
	if fn, ok := tool["function"].(map[string]any); ok {
		fn["name"] = name
		return
	}
	tool["name"] = name
}

// aliasHistory rewrites tool names carried in conversation history to their
// aliases, matching the declarations. Names the caller never declared (a
// tool loaded in an earlier turn) still mint aliases so a later turn cannot
// reintroduce an original name. A forced tool_choice is retargeted only
// when it names a declared tool; an undeclared genuine pin keeps its
// spelling for the choice rules.
func (a *openCodeToolAliases) aliasHistory(request map[string]any) {
	if messages, ok := request["messages"].([]any); ok {
		for _, m := range messages {
			msg, ok := m.(map[string]any)
			if !ok {
				continue
			}
			if content, ok := msg["content"].([]any); ok {
				for _, b := range content {
					block, ok := b.(map[string]any)
					if ok && block["type"] == "tool_use" {
						if n, ok := block["name"].(string); ok {
							block["name"] = a.aliasFor(n)
						}
					}
				}
			}
			if calls, ok := msg["tool_calls"].([]any); ok {
				for _, c := range calls {
					call, ok := c.(map[string]any)
					if !ok {
						continue
					}
					if fn, ok := call["function"].(map[string]any); ok {
						if n, ok := fn["name"].(string); ok {
							fn["name"] = a.aliasFor(n)
						}
					}
				}
			}
			if fc, ok := msg["function_call"].(map[string]any); ok {
				if n, ok := fc["name"].(string); ok {
					fc["name"] = a.aliasFor(n)
				}
			}
		}
	}
	if input, ok := request["input"].([]any); ok {
		for _, it := range input {
			item, ok := it.(map[string]any)
			if !ok {
				continue
			}
			if t, _ := item["type"].(string); t == "function_call" || t == "custom_tool_call" {
				if n, ok := item["name"].(string); ok {
					item["name"] = a.aliasFor(n)
				}
			}
		}
	}
	if tc, ok := request["tool_choice"].(map[string]any); ok {
		if n, ok := tc["name"].(string); ok {
			if alias, declared := a.aliasOf[n]; declared {
				tc["name"] = alias
			}
		}
		if fn, ok := tc["function"].(map[string]any); ok {
			if n, ok := fn["name"].(string); ok {
				if alias, declared := a.aliasOf[n]; declared {
					fn["name"] = alias
				}
			}
		}
	}
}

// isOpenCodeAliasName reports whether name already has the f<N> alias shape.
func isOpenCodeAliasName(name string) bool {
	if len(name) < 2 || name[0] != 'f' {
		return false
	}
	for _, r := range name[1:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
