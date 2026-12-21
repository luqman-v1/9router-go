package translator

import (
	json "encoding/json/v2"
	"fmt"
	"regexp"
	"strings"

	"9router/proxy/internal/log"
)

// toolHasSanitizerBranch reports whether sanitizeToolArgs has a sanitizer
// switch case for this tool name (after the proxy_ prefix strip). Keep the
// cases in sync with the switch in sanitizeToolArgs.
func toolHasSanitizerBranch(name, nameLower string) bool {
	switch {
	case name == "Read" || nameLower == "view_file" || nameLower == "read_file",
		name == "Write" || nameLower == "write_to_file" || nameLower == "write_file",
		name == "Edit" || nameLower == "replace_file_content" || nameLower == "edit_file",
		nameLower == "grep" || nameLower == "glob",
		strings.Contains(nameLower, "search") || nameLower == "websearch",
		strings.Contains(nameLower, "fetch") || nameLower == "web_fetch" || nameLower == "read_url",
		nameLower == "bash" || nameLower == "run_command" || nameLower == "terminal",
		nameLower == "monitor",
		nameLower == "skill",
		nameLower == "agent" || nameLower == "agent_ide" || nameLower == "subagent" || nameLower == "task":
		return true
	}
	return false
}

func sanitizeToolArgs(toolName, argsJSON string) string {
	// Handle "null", empty, or whitespace-only args — common when LLM sends null for web_search
	if argsJSON == "" || argsJSON == "null" || strings.TrimSpace(argsJSON) == "" {
		argsJSON = "{}"
	}
	name := strings.TrimPrefix(toolName, "proxy_")
	nameLower := strings.ToLower(name)
	if !toolHasSanitizerBranch(name, nameLower) {
		// No sanitizer branch covers this tool: pass the bytes through untouched
		// so large integers and unusual number spellings survive the round trip.
		return argsJSON
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		if repaired := RepairTruncatedJSON(argsJSON); repaired != argsJSON {
			if errRep := json.Unmarshal([]byte(repaired), &args); errRep == nil {
				argsJSON = repaired
			}
		}
	}
	if args == nil {
		if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
			// If args is a JSON string (e.g. "\"cats\""), try to unwrap — the
			// fallback exists for the search/fetch families only; other tools
			// keep their original bytes instead of gaining a "query" key.
			var s string
			isSearchFetch := strings.Contains(nameLower, "search") || strings.Contains(nameLower, "fetch") || strings.Contains(nameLower, "read_url")
			if isSearchFetch && json.Unmarshal([]byte(argsJSON), &s) == nil && s != "" {
				args = map[string]any{"query": s}
			} else {
				return argsJSON
			}
		}
	}
	if args == nil {
		args = make(map[string]any)
	}
	origArgsJSON := argsJSON

	switch {
	case name == "Read" || nameLower == "view_file" || nameLower == "read_file":
		sanitizeReadArgs(args)
	case name == "Write" || nameLower == "write_to_file" || nameLower == "write_file":
		sanitizeWriteArgs(args)
	case name == "Edit" || nameLower == "replace_file_content" || nameLower == "edit_file":
		sanitizeEditArgs(args)
	case nameLower == "grep" || nameLower == "glob":
		sanitizePatternArgs(args)
	case strings.Contains(nameLower, "search") || nameLower == "websearch":
		sanitizeSearchArgs(args)
		// Fallback for web_search when query is still missing/null after normal sanitization
		// Keep strict: only set `query` (Claude's web_search schema only allows query)
		if _, ok := args["query"]; !ok {
			for _, v := range args {
				if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
					args["query"] = strings.TrimSpace(s)
					log.Warn("sanitize", "web_search query fallback from args value", "tool", toolName, "query", s)
					break
				}
			}
			if _, ok := args["query"]; !ok && origArgsJSON != "" && origArgsJSON != "{}" && origArgsJSON != "null" {
				trimmed := strings.Trim(origArgsJSON, "\" \t\n\r")
				if trimmed != "" && trimmed != "{}" && trimmed != "null" {
					if !strings.HasPrefix(trimmed, "{") && !strings.HasPrefix(trimmed, "[") {
						args["query"] = trimmed
						log.Warn("sanitize", "web_search query fallback from raw string", "tool", toolName, "query", trimmed)
					}
				}
			}
			if _, ok := args["query"]; !ok {
				if _, exists := args["query"]; exists {
					delete(args, "query")
				}
				args["query"] = "search"
				log.Warn("sanitize", "web_search set fallback generic query for missing query", "tool", toolName, "before", origArgsJSON, "after", "search")
			}
		} else {
			if qStr, ok := args["query"].(string); !ok || strings.TrimSpace(qStr) == "" {
				foundFallback := false
				for _, v := range args {
					if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
						if s != args["query"] {
							args["query"] = strings.TrimSpace(s)
							log.Warn("sanitize", "web_search query fallback for empty query", "tool", toolName, "query", s)
							foundFallback = true
							break
						}
					}
				}
				if !foundFallback {
					if qVal, exists := args["query"]; exists && qVal == nil {
						delete(args, "query")
					}
					if _, ok := args["query"]; !ok {
						args["query"] = "search"
						log.Warn("sanitize", "web_search empty query replaced with generic", "tool", toolName, "before", origArgsJSON)
					}
				}
			}
		}
	case strings.Contains(nameLower, "fetch") || nameLower == "web_fetch" || nameLower == "read_url":
		sanitizeFetchArgs(args, origArgsJSON)
	case nameLower == "bash" || nameLower == "run_command" || nameLower == "terminal":
		sanitizeBashArgs(args)
	case nameLower == "monitor":
		sanitizeMonitorArgs(args)
	case nameLower == "skill":
		sanitizeSkillArgs(args)
	case nameLower == "agent" || nameLower == "agent_ide" || nameLower == "subagent" || nameLower == "task":
		sanitizeAgentArgs(args)
	}

	// Final ensure web_search has a string query if it has any query key that is not a string (e.g. null)
	if strings.Contains(nameLower, "search") {
		if qVal, exists := args["query"]; exists {
			if _, ok := qVal.(string); !ok {
				// query exists but is not a string (null, number, etc.) — try to convert or remove
				if qVal == nil {
					delete(args, "query")
					delete(args, "q")
					delete(args, "queries")
					log.Warn("sanitize", "web_search removed null query", "tool", toolName, "before", origArgsJSON)
				}
			}
		}
	}

	sanitized, err := json.Marshal(args, json.Deterministic(true))
	if err != nil {
		return argsJSON
	}
	out := string(sanitized)
	if nameLower == "web_search" || nameLower == "websearch" || nameLower == "search_web" || nameLower == "web_search_ide" || nameLower == "search_web_ide" || strings.Contains(nameLower, "fetch") || strings.Contains(nameLower, "read_url") {
		if out != origArgsJSON {
			log.Warn("sanitize", "fetch/search args sanitized", "tool", toolName, "before", origArgsJSON, "after", out)
		} else {
			log.Info("sanitize", "fetch/search args", "tool", toolName, "args", out)
		}
	}
	return out
}

func sanitizeFetchArgs(args map[string]any, origJSON string) {
	// Unwrap wrappers
	for _, wrapperKey := range []string{"input", "params", "arguments", "parameters"} {
		if wrapped, ok := args[wrapperKey].(map[string]any); ok {
			for k, v := range wrapped {
				if _, exists := args[k]; !exists {
					args[k] = v
				}
			}
		}
	}
	// Ensure url is present — try common synonyms
	if _, ok := args["url"]; !ok {
		if u, ok := args["uri"].(string); ok && u != "" {
			args["url"] = u
		} else if u, ok := args["link"].(string); ok && u != "" {
			args["url"] = u
		} else if u, ok := args["href"].(string); ok && u != "" {
			args["url"] = u
		} else if u, ok := args["website"].(string); ok && u != "" {
			args["url"] = u
		} else if u, ok := args["target_url"].(string); ok && u != "" {
			args["url"] = u
		} else {
			// Try any string value that looks like a URL
			for _, v := range args {
				if s, ok := v.(string); ok && (strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")) {
					args["url"] = s
					log.Warn("sanitize", "fetch url fallback from args value", "url", s)
					break
				}
			}
			// If still no url and original was a plain URL string
			if _, ok := args["url"]; !ok && origJSON != "" && origJSON != "{}" && origJSON != "null" {
				trimmed := strings.Trim(origJSON, "\" \t\n\r")
				if strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") {
					args["url"] = trimmed
					log.Warn("sanitize", "fetch url fallback from raw string", "url", trimmed)
				}
			}
		}
	}
	// Ensure url is a string (handle null)
	if urlVal, exists := args["url"]; exists {
		if _, ok := urlVal.(string); !ok {
			if urlVal == nil {
				delete(args, "url")
				log.Warn("sanitize", "fetch removed null url", "before", origJSON)
			}
		}
	}
}

func sanitizeSearchArgs(args map[string]any) {
	// Unwrap nested argument wrappers (e.g. {"input": {...}} or {"params": {...}})
	for _, wrapperKey := range []string{"input", "params", "arguments", "parameters"} {
		if wrapped, ok := args[wrapperKey].(map[string]any); ok {
			for k, v := range wrapped {
				if _, exists := args[k]; !exists {
					args[k] = v
				}
			}
		}
	}

	// If "query" is missing, extract from common synonyms
	if _, ok := args["query"]; !ok {
		if q, ok := args["q"].(string); ok && q != "" {
			args["query"] = q
		} else if sq, ok := args["search_query"].(string); ok && sq != "" {
			args["query"] = sq
		} else if st, ok := args["search_terms"].(string); ok && st != "" {
			args["query"] = st
		} else if kw, ok := args["keyword"].(string); ok && kw != "" {
			args["query"] = kw
		} else if prompt, ok := args["prompt"].(string); ok && prompt != "" {
			args["query"] = prompt
		} else if text, ok := args["text"].(string); ok && text != "" {
			args["query"] = text
		} else if queries, ok := args["queries"].([]any); ok && len(queries) > 0 {
			if first, ok := queries[0].(string); ok && first != "" {
				args["query"] = first
			} else if firstMap, ok := queries[0].(map[string]any); ok {
				if q, ok := firstMap["q"].(string); ok && q != "" {
					args["query"] = q
				} else if q, ok := firstMap["query"].(string); ok && q != "" {
					args["query"] = q
				}
			}
		} else if sqArr, ok := args["search_queries"].([]any); ok && len(sqArr) > 0 {
			if first, ok := sqArr[0].(string); ok && first != "" {
				args["query"] = first
			}
		}
	}

	// If query was passed as a slice/array, take the first string
	if qArr, ok := args["query"].([]any); ok && len(qArr) > 0 {
		if first, ok := qArr[0].(string); ok {
			args["query"] = first
		}
	}

	// Ensure query is a clean string (do not auto-populate q/queries — strict schemas like
	// Claude Code's web_search only allow `query` and will 400 on extra fields)
	if qStr, ok := args["query"].(string); ok && qStr != "" {
		args["query"] = strings.TrimSpace(qStr)
	}
}

func sanitizeFilePath(args map[string]any) {
	if _, ok := args["file_path"]; !ok {
		for _, alt := range []string{"path", "filePath", "filename", "file"} {
			if v, ok := args[alt].(string); ok && strings.TrimSpace(v) != "" {
				args["file_path"] = strings.TrimSpace(v)
				delete(args, alt)
				break
			}
		}
	}
}

func sanitizeWriteArgs(args map[string]any) {
	sanitizeFilePath(args)
	if _, ok := args["content"]; !ok {
		for _, alt := range []string{"contents", "text", "body", "data", "code"} {
			if v, ok := args[alt].(string); ok {
				args["content"] = v
				delete(args, alt)
				break
			}
		}
	}
	for _, extra := range []string{"description", "title", "comment", "explanation", "thought"} {
		delete(args, extra)
	}
}

func sanitizeEditArgs(args map[string]any) {
	sanitizeFilePath(args)
	if _, ok := args["old_string"]; !ok {
		for _, alt := range []string{"old_str", "oldStr", "old_text", "oldText", "old", "old_content", "oldString"} {
			if v, ok := args[alt].(string); ok {
				args["old_string"] = v
				delete(args, alt)
				break
			}
		}
	}
	if _, ok := args["new_string"]; !ok {
		for _, alt := range []string{"new_str", "newStr", "new_text", "newText", "new", "new_content", "newString"} {
			if v, ok := args[alt].(string); ok {
				args["new_string"] = v
				delete(args, alt)
				break
			}
		}
	}
	if _, ok := args["replace_all"]; !ok {
		if v, ok := args["replaceAll"].(bool); ok {
			args["replace_all"] = v
			delete(args, "replaceAll")
		}
	}
	for _, extra := range []string{"description", "title", "comment", "explanation", "thought"} {
		delete(args, extra)
	}
}

func sanitizePatternArgs(args map[string]any) {
	if _, ok := args["pattern"]; !ok {
		for _, alt := range []string{"query", "regex", "search", "search_pattern"} {
			if v, ok := args[alt].(string); ok && strings.TrimSpace(v) != "" {
				args["pattern"] = strings.TrimSpace(v)
				delete(args, alt)
				break
			}
		}
	}
	if _, ok := args["path"]; !ok {
		for _, alt := range []string{"dir", "directory", "folder"} {
			if v, ok := args[alt].(string); ok && strings.TrimSpace(v) != "" {
				args["path"] = strings.TrimSpace(v)
				delete(args, alt)
				break
			}
		}
	}
	delete(args, "thought")
	delete(args, "explanation")
	delete(args, "n") // models often hallucinate grep -n flag as argument "n"
}

func sanitizeMonitorArgs(args map[string]any) {
	// Claude Code's Monitor tool requires "exactly one of command or ws".
	// Models (especially Codex/GPT) frequently hallucinate a dummy ws object alongside command.
	if cmd, hasCmd := args["command"].(string); hasCmd && strings.TrimSpace(cmd) != "" {
		delete(args, "ws")
	} else if ws, hasWs := args["ws"]; hasWs && ws != nil {
		delete(args, "command")
	}
	delete(args, "thought")
	delete(args, "explanation")
}

func sanitizeSkillArgs(args map[string]any) {
	if _, ok := args["skill"]; !ok {
		for _, alt := range []string{"name", "skill_name", "skillName"} {
			if v, ok := args[alt].(string); ok && strings.TrimSpace(v) != "" {
				args["skill"] = strings.TrimSpace(v)
				delete(args, alt)
				break
			}
		}
	}
	delete(args, "thought")
	delete(args, "explanation")
}

func sanitizeAgentArgs(args map[string]any) {
	if _, ok := args["prompt"]; !ok {
		for _, alt := range []string{"task", "instruction", "content", "message"} {
			if v, ok := args[alt].(string); ok && strings.TrimSpace(v) != "" {
				args["prompt"] = strings.TrimSpace(v)
				delete(args, alt)
				break
			}
		}
	}
	desc, ok := args["description"].(string)
	if !ok || strings.TrimSpace(desc) == "" {
		found := false
		for _, alt := range []string{"title", "summary", "task_description", "name", "desc"} {
			if v, ok := args[alt].(string); ok && strings.TrimSpace(v) != "" {
				args["description"] = strings.TrimSpace(v)
				delete(args, alt)
				found = true
				break
			}
		}
		if !found {
			if promptStr, ok := args["prompt"].(string); ok && strings.TrimSpace(promptStr) != "" {
				words := strings.Fields(strings.TrimSpace(promptStr))
				if len(words) > 5 {
					words = words[:5]
				}
				args["description"] = strings.Join(words, " ")
			} else {
				args["description"] = "Run subagent task"
			}
		}
	}
	delete(args, "thought")
	delete(args, "explanation")
}

func sanitizeBashArgs(args map[string]any) {
	if _, ok := args["command"]; !ok {
		if cmd, ok := args["cmd"].(string); ok && cmd != "" {
			args["command"] = cmd
		} else if cl, ok := args["CommandLine"].(string); ok && cl != "" {
			args["command"] = cl
		} else if sc, ok := args["script"].(string); ok && sc != "" {
			args["command"] = sc
		}
	}
	delete(args, "cmd")
	delete(args, "CommandLine")
	delete(args, "script")
	delete(args, "thought")
	delete(args, "explanation")
}

// maxReadLimit caps the read tool "limit" arg; larger values are clamped,
// smaller/invalid values drop the arg.
const maxReadLimit = 2000

func sanitizeReadArgs(args map[string]any) {
	sanitizeFilePath(args)
	for _, extra := range []string{"thought", "explanation", "comment"} {
		delete(args, extra)
	}
	if limitVal, ok := args["limit"]; ok {
		switch v := limitVal.(type) {
		case string:
			var n int
			if _, err := fmt.Sscanf(v, "%d", &n); err == nil {
				args["limit"] = n
			}
		}
		if limitNum, ok := args["limit"].(float64); ok {
			n := int(limitNum)
			if n > maxReadLimit {
				args["limit"] = maxReadLimit
			} else if n < 1 {
				delete(args, "limit")
			} else {
				args["limit"] = n
			}
		} else if limitNum, ok := args["limit"].(int); ok {
			if limitNum > maxReadLimit {
				args["limit"] = maxReadLimit
			} else if limitNum < 1 {
				delete(args, "limit")
			}
		}
	}

	if offsetVal, ok := args["offset"]; ok {
		switch v := offsetVal.(type) {
		case string:
			var n int
			if _, err := fmt.Sscanf(v, "%d", &n); err == nil {
				args["offset"] = n
			}
		}
		if offsetNum, ok := args["offset"].(float64); ok {
			n := int(offsetNum)
			if n < 0 {
				args["offset"] = 0
			} else {
				args["offset"] = n
			}
		} else if offsetNum, ok := args["offset"].(int); ok {
			if offsetNum < 0 {
				args["offset"] = 0
			}
		}
	}

	if pagesVal, ok := args["pages"]; ok {
		filePath, _ := args["file_path"].(string)
		pages, ok := pagesVal.(string)
		if !ok {
			pages = ""
		}
		if !isValidPdfPagesArg(filePath, pages) {
			delete(args, "pages")
		}
	}
}

// pdfPagesPattern is hoisted to package level: compiling a fresh regexp per
// Read tool call dominated isValidPdfPagesArg (issue #2957).
var pdfPagesPattern = regexp.MustCompile(`^\d+(-\d+)?$`)

func isValidPdfPagesArg(filePath, pages string) bool {
	if filePath == "" || pages == "" {
		return false
	}
	filePathLower := strings.ToLower(filePath)
	if !strings.HasSuffix(filePathLower, ".pdf") {
		return false
	}
	return pdfPagesPattern.MatchString(pages)
}
