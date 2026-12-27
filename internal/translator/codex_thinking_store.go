package translator

// Minimal port of upstream open-sse/services/codexThinkingStore.js
// (decolua/9router 2156c9898): Codex reasoning capture + owner records + the
// canKeep gate. NOT ported (residual gap, see PR): the turn-anchor chain and
// prepareReasoningInput replay into native-cold histories, rejectReasoningInput,
// and the SSE stream observer — the executor wiring is not attached yet, so
// capture is callable but dormant until the response path calls it.

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
)

const (
	codexEnvelopePrefix = "gAAAA"
	codexMaxNativeChars = 32 * 1024 * 1024
	codexFormat         = "codex"
)

// codexGrokItemRe matches item ids whose reasoning never replays (upstream
// GROK_ITEM): grok tool-call ids and uuid-shaped rs_ ids.
var codexGrokItemRe = regexp.MustCompile(`^(?:tco_|rs_[\da-f]{8}-(?:[\da-f]{4}-){3}[\da-f]{12}$)`)

// CodexReasoningScope identifies the owner of a Codex reasoning turn (upstream
// reasoningScope, minus the request-body session extraction).
type CodexReasoningScope struct {
	Provider       string
	ConnectionID   string
	Model          string
	Session        string
	Workspace      string
	APIKey         string
	Native         bool // the request carried a native Responses `input` array
	AccountChanged bool
}

// codexOwnerRecord is the persisted owner entry for one encrypted_content.
type codexOwnerRecord struct {
	Owner    string `json:"owner"`
	Provider string `json:"provider"`
	Rejected bool   `json:"rejected,omitempty"`
}

// CodexReasoningOwner scopes stored reasoning to provider + connection + model
// + session, falling back to the account identity when no session is known
// (upstream: digest of [provider, connection, model, sessionKey || account]).
func CodexReasoningOwner(scope CodexReasoningScope) string {
	if scope.Provider == "" || scope.ConnectionID == "" || scope.Model == "" {
		return ""
	}
	parts := []string{scope.Provider, scope.ConnectionID, scope.Model}
	if scope.Session != "" {
		parts = append(parts, scope.Session)
	} else {
		parts = append(parts, scope.Workspace, scope.APIKey)
	}
	// Opaque owner token: only ever compared for equality and stored inside
	// the sealed payload, never used as a row key, so it needs no digest.
	return strings.Join(parts, "\x00")
}

// Owner records key on the raw encrypted_content value; the repo HMACs it
// into the row key (thinkingCacheKey), so no bare hash touches client data.

// codexNativeEnvelope checks the OpenAI gAAAA transport shape (upstream
// nativeEnvelope): base64url charset, padding only at the very end, and the
// AES block-size arithmetic. This checks transport shape only, not
// authenticity.
func codexNativeEnvelope(value string) bool {
	if !strings.HasPrefix(value, codexEnvelopePrefix) || len(value) > codexMaxNativeChars {
		return false
	}
	body := value[len(codexEnvelopePrefix):]
	pad := 0
	for pad < len(body) && body[len(body)-1-pad] == '=' {
		pad++
	}
	if pad > 2 || (pad > 0 && len(value)%4 != 0) {
		return false
	}
	chars := len(body) - pad
	if chars%4 == 1 {
		return false
	}
	isEnvelopeChar := func(c byte) bool {
		return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-'
	}
	for i := 0; i < chars; i++ {
		if !isEnvelopeChar(body[i]) {
			return false
		}
	}
	size := chars*3/4 - (1 + 8 + 16 + 32)
	return size > 0 && size%16 == 0
}

// canKeepCodex decides whether one reasoning item may be stored or replayed
// (upstream canKeep): known values must belong to this owner (and never a
// rejected one); unknown values must carry the native envelope and not be a
// grok item.
func canKeepCodex(p thinkingPersister, value, itemID string, scope CodexReasoningScope, owner string) bool {
	if value == "" || len(value) > codexMaxNativeChars {
		return false
	}
	if raw, ok, err := p.LoadThinking(context.Background(), thinkingKindCodexOwner, value); err == nil && ok {
		var rec codexOwnerRecord
		if json.Unmarshal([]byte(raw), &rec) != nil {
			return false
		}
		if scope.Provider != codexFormat {
			return rec.Provider != codexFormat
		}
		return !scope.AccountChanged && !rec.Rejected && rec.Owner == owner
	}
	if scope.Provider != codexFormat {
		return !strings.HasPrefix(value, codexEnvelopePrefix)
	}
	return scope.Native && !scope.AccountChanged && !codexGrokItemRe.MatchString(itemID) && codexNativeEnvelope(value)
}

// CaptureCodexReasoning stores one owner record per reasoning item in a
// completed Codex response output array, so later turns can verify a replayed
// encrypted_content came through this gateway. Best-effort: failures never
// affect the client response.
func CaptureCodexReasoning(output []any, scope CodexReasoningScope) bool {
	owner := CodexReasoningOwner(scope)
	if owner == "" || len(output) == 0 {
		return false
	}
	p := currentThinkingPersister()
	if p == nil {
		return false
	}
	saved := 0
	for _, itemRaw := range output {
		item, ok := itemRaw.(map[string]any)
		if !ok {
			continue
		}
		if t, _ := item["type"].(string); t != "reasoning" {
			continue
		}
		value, _ := item["encrypted_content"].(string)
		id, _ := item["id"].(string)
		if !canKeepCodex(p, value, id, scope, owner) {
			continue
		}
		raw, err := json.Marshal(codexOwnerRecord{Owner: owner, Provider: scope.Provider})
		if err != nil {
			continue
		}
		if err := p.SaveThinking(context.Background(), thinkingKindCodexOwner, value, string(raw)); err != nil {
			continue
		}
		saved++
	}
	return saved > 0
}
