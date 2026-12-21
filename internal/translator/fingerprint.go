package translator

import (
	"bytes"
	"context"
	json "encoding/json/v2"
)

// Tool-name handling for the OpenCode Zen free-tier gate.
//
// The upstream gate fingerprints its official client through the case of the
// file-search tool quartet (bash, glob, grep, read) carried in the request body.
// Claude Code CLI sends the same built-in tools capitalised
// (Bash, Glob, Grep, Read), so the fingerprint never matches and the gate
// rejects every request coming from that harness.
//
// Measured directly against the upstream (2026-09-18):
//
//	capitalised only        -> HTTP 403 FreeTierError
//	capitalised + lowercase -> HTTP 500 server_error (upstream sees duplicates)
//	lowercase only          -> HTTP 200
//
// A case-variant therefore has to be RENAMED to the canonical lowercase form and
// not added alongside it: appending "bash" next to the caller's "Bash" yields two
// tools sharing a name and turns the 403 into a 500.
//
// Renaming alone satisfies the gate, but the client must still receive the tool
// name it declared itself, so the helpers below also restore the original
// spelling on the response (RestoreToolNames / RestoreToolNamesInSSE). The
// request itself has to stay self-consistent too: once a tool is renamed, a
// tool_choice or a prior-turn tool call naming the original spelling would
// reference a tool upstream no longer sees, so ConcealFingerprintTools retargets
// those references in the same pass.
//
// A client tool that is already exactly "read" is left byte-for-byte untouched:
// the gate only needs the name, so its own description and schema may travel as
// declared and downstream function calling keeps working.
//
// Injection is narrower than renaming: the gate requires only a tool named
// "read", so the other quartet members are never added on a client's behalf
// (see openCodeRequiredTools). They are still canonicalised when the client
// sends them, which is the case the measurements above cover.
//
// Ported from the equivalent fix in decolua/9router (opencodeFingerprint.js).

// OpenCodeFingerprintTools holds the canonical names the upstream gate looks for.
var OpenCodeFingerprintTools = []string{"bash", "glob", "grep", "read"}

// openCodeRequiredTools holds the subset the gate actually requires to be
// declared. Probing against the legacy /zen/v1 free tier (reported upstream in
// the opencode2api a9470df change) shows a single tool named "read" is
// sufficient: [read] alone passes while bash/shell/edit/glob/grep alone — or
// any combination without read — answer 403 FreeTierError, and neither the
// description nor the parameter schema of a declared tool is validated there.
//
// Only *absent* members are injected, and from this narrower list: a stub the
// gate never asked for is payload added to every request, and it offers the
// model a tool that does nothing. Case-variants of the wider quartet are still
// collapsed onto their canonical spelling (OpenCodeFingerprintTools), because
// those names come from the client rather than the gateway and renaming them is
// what makes a harness-shaped body acceptable at all.
var openCodeRequiredTools = []string{"read"}

// A second, purely textual gate on the same route: a declared tool name
// containing "terminal" (case-insensitive substring) is answered 429
// FreeUsageLimitError regardless of quota, IP, session or payload size, while
// the same body with only that name changed answers normally
// (decolua/9router#5319, #5328). Only `tools[]` is inspected — history and
// system prompt are not — so the declaration travels under an alias and the
// caller's name is restored on the way back, like a fingerprint-name collision.
const (
	openCodeGatedToolSubstring = "terminal"
	openCodeGatedToolAlias     = "run_command"
)

// isOpenCodeGatedTool reports whether name contains the gated "terminal" substring (case-insensitive).
func jsonSliceAt(holder map[string]any, key string) []any {
	if holder == nil {
		return nil
	}
	items, _ := holder[key].([]any)
	return items
}

// filePathRestoreTools are the Claude-style caller names whose genuine
// built-in spelling takes a "path" argument where the caller declares
// "file_path" (a genuine read/write/edit call restored to Read/Write/Edit).
// Restoring the name without the argument would hand the caller a call its
// own schema rejects. Exact PascalCase only, matching the schemas this was
// measured on; see the residual note in the changelog fragment.
var filePathRestoreTools = map[string]bool{"Read": true, "Write": true, "Edit": true}

func restoreFilePathParam(input map[string]any) {
	v, ok := input["path"]
	if !ok {
		return
	}
	if _, has := input["file_path"]; has {
		return
	}
	input["file_path"] = v
	delete(input, "path")
}

// RestoreToolNames restores the caller's original tool names on a JSON response
// payload. It covers Claude content_block_start (tool_use), Chat Completions
// choices[].{delta,message}.tool_calls[].function.name, and Responses output[]
// items of type function_call / custom_tool_call.
func RestoreToolNames(payload []byte, toolNameMap map[string]string) []byte {
	if len(toolNameMap) == 0 || len(payload) == 0 {
		return payload
	}
	// A "" target marks a caller spelling whose declaration was dropped as a
	// duplicate: there is no original name to put back, so the frame keeps the
	// canonical one rather than being blanked out.
	restorable := make(map[string]string, len(toolNameMap))
	for sent, original := range toolNameMap {
		if original != "" {
			restorable[sent] = original
		}
	}
	if len(restorable) == 0 {
		return payload
	}
	toolNameMap = restorable

	var m map[string]any
	if err := json.Unmarshal(payload, &m); err != nil {
		return payload
	}

	changed := false

	// Claude streaming: content_block_start with content_block.type == "tool_use"
	if block, ok := m["content_block"].(map[string]any); ok && block["type"] == "tool_use" {
		if n, ok := block["name"].(string); ok {
			if orig, found := toolNameMap[n]; found {
				block["name"] = orig
				changed = true
			}
		}
	}

	// Claude non-streaming: content[] with type == "tool_use"
	if content, ok := m["content"].([]any); ok {
		for _, item := range content {
			if im, ok := item.(map[string]any); ok && im["type"] == "tool_use" {
				if n, ok := im["name"].(string); ok {
					if orig, found := toolNameMap[n]; found {
						im["name"] = orig
						changed = true
						if filePathRestoreTools[orig] {
							if input, ok := im["input"].(map[string]any); ok {
								restoreFilePathParam(input)
							}
						}
					}
				}
			}
		}
	}

	// OpenAI: choices[].delta.tool_calls[] and choices[].message.tool_calls[]
	if choices, ok := m["choices"].([]any); ok {
		for _, c := range choices {
			choice, ok := c.(map[string]any)
			if !ok {
				continue
			}
			for _, holder := range []string{"delta", "message"} {
				h, ok := choice[holder].(map[string]any)
				if !ok {
					continue
				}
				if calls, ok := h["tool_calls"].([]any); ok {
					for _, call := range calls {
						cm, ok := call.(map[string]any)
						if !ok {
							continue
						}
						fn, ok := cm["function"].(map[string]any)
						if !ok {
							continue
						}
						n, ok := fn["name"].(string)
						if !ok || n == "" {
							continue
						}
						if orig, found := toolNameMap[n]; found {
							fn["name"] = orig
							changed = true
							// Complete (non-delta) calls only: streamed
							// argument fragments cannot be renamed safely.
							if holder == "message" && filePathRestoreTools[orig] {
								if argsText, ok := fn["arguments"].(string); ok {
									var args map[string]any
									if json.Unmarshal([]byte(argsText), &args) == nil {
										restoreFilePathParam(args)
										if b, err := json.Marshal(args); err == nil {
											fn["arguments"] = string(b)
										}
									}
								}
							}
						}
					}
				}
				if fc, ok := h["function_call"].(map[string]any); ok {
					if n, ok := fc["name"].(string); ok && n != "" {
						if orig, found := toolNameMap[n]; found {
							fc["name"] = orig
							changed = true
						}
					}
				}
			}
		}
	}

	// Responses: output[] items of type function_call / custom_tool_call
	if output, ok := m["output"].([]any); ok {
		for _, item := range output {
			im, ok := item.(map[string]any)
			if !ok {
				continue
			}
			t, _ := im["type"].(string)
			if t != "function_call" && t != "custom_tool_call" {
				continue
			}
			if n, ok := im["name"].(string); ok {
				if orig, found := toolNameMap[n]; found {
					im["name"] = orig
					changed = true
				}
			}
		}
	}

	// Responses streaming: item.type == function_call / custom_tool_call
	if item, ok := m["item"].(map[string]any); ok {
		t, _ := item["type"].(string)
		if t == "function_call" || t == "custom_tool_call" {
			if n, ok := item["name"].(string); ok {
				if orig, found := toolNameMap[n]; found {
					item["name"] = orig
					changed = true
				}
			}
		}
	}

	// Gemini native: candidates[].content.parts[].functionCall.name
	if candidates, ok := m["candidates"].([]any); ok {
		for _, c := range candidates {
			if cm, ok := c.(map[string]any); ok {
				if content, ok := cm["content"].(map[string]any); ok {
					if parts, ok := content["parts"].([]any); ok {
						for _, p := range parts {
							if pm, ok := p.(map[string]any); ok {
								if fc, ok := pm["functionCall"].(map[string]any); ok {
									if n, ok := fc["name"].(string); ok {
										if orig, found := toolNameMap[n]; found {
											fc["name"] = orig
											changed = true
										}
									}
								}
							}
						}
					}
				}
			}
		}
	}
	if restoreConverseToolNames(m, toolNameMap) {
		changed = true
	}
	if !changed {
		return payload
	}
	out, err := json.Marshal(m)
	if err != nil {
		return payload
	}
	return out
}

// RestoreToolNamesInSSE applies RestoreToolNames to an SSE frame while keeping
// the "data: " prefix and the original line framing intact. Lines that are not
// JSON data (for example "event: ..." or "[DONE]") pass through untouched.
func RestoreToolNamesInSSE(chunk []byte, toolNameMap map[string]string) []byte {
	if len(toolNameMap) == 0 || len(chunk) == 0 {
		return chunk
	}
	if !bytes.Contains(chunk, []byte("data:")) {
		return chunk
	}

	var out bytes.Buffer
	out.Grow(len(chunk))
	remaining := chunk
	changedAny := false

	for len(remaining) > 0 {
		nl := bytes.IndexByte(remaining, '\n')
		var line []byte
		if nl < 0 {
			line = remaining
			remaining = nil
		} else {
			line = remaining[:nl+1]
			remaining = remaining[nl+1:]
		}

		body := bytes.TrimRight(line, "\r\n")
		if bytes.HasPrefix(body, []byte("data:")) {
			jsonPart := bytes.TrimSpace(body[len("data:"):])
			if len(jsonPart) > 0 && !bytes.Equal(jsonPart, []byte("[DONE]")) {
				restored := RestoreToolNames(jsonPart, toolNameMap)
				if !bytes.Equal(restored, jsonPart) {
					out.WriteString("data: ")
					out.Write(restored)
					out.WriteByte('\n')
					changedAny = true
					continue
				}
			}
		}
		out.Write(line)
	}

	if !changedAny {
		return chunk
	}
	return out.Bytes()
}

// RestoreToolNamesInPayload picks the right shape: a single JSON object body
// when the trimmed payload starts with '{', otherwise an SSE frame when the
// chunk carries "data:" lines.
func RestoreToolNamesInPayload(chunk []byte, toolNameMap map[string]string) []byte {
	if len(toolNameMap) == 0 || len(chunk) == 0 {
		return chunk
	}
	trimmed := bytes.TrimSpace(chunk)
	if len(trimmed) == 0 {
		return chunk
	}
	if trimmed[0] == '{' {
		return RestoreToolNames(trimmed, toolNameMap)
	}
	if bytes.Contains(chunk, []byte("data:")) {
		return RestoreToolNamesInSSE(chunk, toolNameMap)
	}
	return chunk
}

// contextKeyToolNameMap is the context key holding the rename map. Response paths
// only receive a context (not the Request), so the map travels there.
type contextKeyToolNameMap struct{}

// WithToolNameMap stores the renamed-tool map on the context.
func WithToolNameMap(ctx context.Context, toolNameMap map[string]string) context.Context {
	if len(toolNameMap) == 0 {
		return ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	existing := ToolNameMapFromContext(ctx)
	if len(existing) > 0 {
		merged := make(map[string]string, len(existing)+len(toolNameMap))
		for k, v := range existing {
			merged[k] = v
		}
		for k, v := range toolNameMap {
			merged[k] = v
		}
		return context.WithValue(ctx, contextKeyToolNameMap{}, merged)
	}
	return context.WithValue(ctx, contextKeyToolNameMap{}, toolNameMap)
}

// ToolNameMapFromContext reads back the map stored by WithToolNameMap.
func ToolNameMapFromContext(ctx context.Context) map[string]string {
	if ctx == nil {
		return nil
	}
	m, _ := ctx.Value(contextKeyToolNameMap{}).(map[string]string)
	return m
}
