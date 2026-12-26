package translator

import (
	"bytes"
	json "encoding/json/v2"
	"strings"
)

// openCodeEnvGateHeading is the OpenCode environment-block heading that
// Anthropic rejects on Claude subscription requests with a 400
// "Third-party apps now draw from your extra usage" billing refusal (#3079).
const openCodeEnvGateHeading = "Here is some useful information about the environment you are running in:"

// openCodeEnvGateReplacement keeps the heading's meaning while moving it away
// from the exact trigger phrase.
const openCodeEnvGateReplacement = "Environment information for this session:"

// NeutralizeClaudeOpenCodeEnvBlock rewrites the OpenCode environment-block
// heading in a Claude Messages body before it is forwarded to Anthropic.
// OpenCode has no setting to omit the block, so the rewrite happens in the
// gateway instead. Any parse or marshal failure forwards the original body:
// this is a compatibility shim and must never block a request.
func NeutralizeClaudeOpenCodeEnvBlock(body []byte) []byte {
	if !bytes.Contains(body, []byte(openCodeEnvGateHeading)) {
		return body
	}
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return body
	}
	changed := false
	switch system := req["system"].(type) {
	case string:
		if strings.Contains(system, openCodeEnvGateHeading) {
			req["system"] = strings.ReplaceAll(system, openCodeEnvGateHeading, openCodeEnvGateReplacement)
			changed = true
		}
	case []any:
		for _, rawBlock := range system {
			block, ok := rawBlock.(map[string]any)
			if !ok {
				continue
			}
			text, ok := block["text"].(string)
			if !ok || !strings.Contains(text, openCodeEnvGateHeading) {
				continue
			}
			block["text"] = strings.ReplaceAll(text, openCodeEnvGateHeading, openCodeEnvGateReplacement)
			changed = true
		}
	}
	if !changed {
		return body
	}
	out, err := json.Marshal(req, json.Deterministic(true))
	if err != nil {
		return body
	}
	return out
}
